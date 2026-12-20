package hostservices

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/smtp"
	"net/textproto"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
)

type smtpCredential struct {
	Host     string
	Port     uint16
	Username string
	Password string
	Sender   string
	CAFile   string `toml:"ca_file"`
}

// SignInEmail handles one code per guest connection. Recipient and sender are
// supplied exclusively by the applied deployment and the service credential.
type SignInEmail struct {
	credential      smtpCredential
	tlsConfig       *tls.Config
	desiredPath     string
	lookupRecipient func(app, dep string) string
	Logf            func(string, ...any)
	OnResult        func(outcome, phase string)
	submissions     chan struct{}
	mu              sync.Mutex
	apps, recipients mailWindow
	cacheStamp      fileStamp
	cacheRecipients map[appKey]string
}

func NewSignInEmail(credentialPath, desiredPath string) (*SignInEmail, error) {
	return newSignInEmail(credentialPath, desiredPath, nil)
}

// NewSignInEmailWithLookup reads recipient addresses from lookup (backed by
// host-services.json) so the host-services process never needs access to desired.json.
func NewSignInEmailWithLookup(credentialPath string, lookup func(app, dep string) string) (*SignInEmail, error) {
	return newSignInEmail(credentialPath, "", lookup)
}

func newSignInEmail(credentialPath, desiredPath string, lookup func(app, dep string) string) (*SignInEmail, error) {
	file, err := os.Open(credentialPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 16385))
	invalid := errors.New("invalid sign-in email credential")
	if err != nil || len(data) > 16384 {
		return nil, invalid
	}
	cred := smtpCredential{Port: 465}
	meta, err := toml.Decode(string(data), &cred)
	if err != nil || len(meta.Undecoded()) != 0 || cred.Host == "" || cred.Port == 0 || cred.Username == "" || cred.Password == "" || !appspec.ValidSignInMailbox(cred.Sender) {
		return nil, invalid
	}
	cfg := &tls.Config{ServerName: cred.Host, MinVersion: tls.VersionTLS12}
	if cred.CAFile != "" {
		certs, err := os.ReadFile(cred.CAFile)
		if err != nil {
			return nil, errors.New("cannot read sign-in email TLS CA")
		}
		roots, err := x509.SystemCertPool()
		if err != nil || !roots.AppendCertsFromPEM(certs) {
			return nil, errors.New("invalid sign-in email TLS CA")
		}
		cfg.RootCAs = roots
	}
	return &SignInEmail{credential: cred, tlsConfig: cfg, desiredPath: desiredPath, lookupRecipient: lookup, submissions: make(chan struct{}, 16), apps: make(mailWindow), recipients: make(mailWindow)}, nil
}

func (s *SignInEmail) recipient(app, dep string) string {
	if s.lookupRecipient != nil {
		if r := s.lookupRecipient(app, dep); appspec.ValidSignInMailbox(r) {
			return r
		}
		return ""
	}
	stamp := stampOf(s.desiredPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	if stamp != s.cacheStamp || s.cacheRecipients == nil {
		s.cacheRecipients = loadDesiredRecipients(s.desiredPath)
		s.cacheStamp = stamp
	}
	return s.cacheRecipients[appKey{appID: app, deploymentID: dep}]
}

func loadDesiredRecipients(path string) map[appKey]string {
	out := map[appKey]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var desired struct {
		Instances []struct {
			AppID        string                     `json:"appId"`
			DeploymentID string                     `json:"deploymentId"`
			DesiredState string                     `json:"desiredState"`
			SignInEmail  struct{ Recipient string } `json:"signInEmail"`
		}
	}
	if json.Unmarshal(raw, &desired) != nil {
		return out
	}
	for _, i := range desired.Instances {
		if (i.DesiredState == "on-request" || i.DesiredState == "running") && appspec.ValidSignInMailbox(i.SignInEmail.Recipient) {
			out[appKey{appID: i.AppID, deploymentID: i.DeploymentID}] = i.SignInEmail.Recipient
		}
	}
	return out
}

type mailWindow map[string][]time.Time

const (
	mailPerMinute = 5
	mailPerHour   = 20
	mailPerDay    = 50
)

func (window mailWindow) hasRoom(key string, now time.Time) bool {
	for principal, times := range window {
		for len(times) > 0 && now.Sub(times[0]) >= 24*time.Hour {
			times = times[1:]
		}
		if len(times) == 0 {
			delete(window, principal)
		} else {
			window[principal] = times
		}
	}
	times, exists := window[key]
	if !exists && len(window) >= 4096 {
		return false
	}
	if len(times) >= mailPerDay {
		return false
	}
	var perMin, perHour int
	for _, ts := range times {
		age := now.Sub(ts)
		if age < time.Minute {
			perMin++
		}
		if age < time.Hour {
			perHour++
		}
	}
	return perMin < mailPerMinute && perHour < mailPerHour
}

func (s *SignInEmail) admit(app, recipient string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	recipient = strings.ToLower(recipient)
	if !s.apps.hasRoom(app, now) || !s.recipients.hasRoom(recipient, now) {
		return false
	}
	s.apps[app] = append(s.apps[app], now)
	s.recipients[recipient] = append(s.recipients[recipient], now)
	return true
}

var signInCode = regexp.MustCompile(`^[0-9]{6}$`)

// The guest sends exactly one code field on a newline-terminated JSON line.
// Decode tokens to reject duplicate fields as well as unknown fields.
func readMailCode(reader io.Reader) string {
	line, err := bufio.NewReader(io.LimitReader(reader, 128)).ReadBytes('\n')
	if err != nil {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	open, _ := dec.Token()
	key, _ := dec.Token()
	code, _ := dec.Token()
	closeBracket, _ := dec.Token()
	_, end := dec.Token()
	digits, ok := code.(string)
	if open != json.Delim('{') || key != "code" || !ok || !signInCode.MatchString(digits) || closeBracket != json.Delim('}') || end != io.EOF {
		return ""
	}
	return digits
}

func mailReply(c net.Conn, status string) {
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(c, "{\"status\":%q}\n", status)
}

func (s *SignInEmail) recordResult(app, outcome, phase string) {
	if s.OnResult != nil {
		s.OnResult(outcome, phase)
	}
	if outcome == "temporarily_unavailable" && s.Logf != nil {
		s.Logf("host services: %s: sign-in email failed (%s)", app, phase)
	}
}

func (s *SignInEmail) serve(c *guestConn) {
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	code := readMailCode(c.r)
	if code == "" {
		mailReply(c, "invalid_request")
		return
	}
	select {
	case s.submissions <- struct{}{}:
		defer func() { <-s.submissions }()
	default:
		s.recordResult(c.appID, "throttled", "concurrency")
		mailReply(c, "throttled")
		return
	}
	recipient := s.recipient(c.appID, c.deploymentID)
	if recipient == "" {
		mailReply(c, "disabled")
		return
	}
	if !s.admit(c.appID, recipient, time.Now()) {
		s.recordResult(c.appID, "throttled", "rate_limit")
		mailReply(c, "throttled")
		return
	}
	outcome, phase := s.submit(c.appID, c.deploymentID, recipient, code)
	s.recordResult(c.appID, outcome, phase)
	mailReply(c, outcome)
}

// Some existing implicit-TLS relays advertise LOGIN only.
type loginAuth struct{ host, user, password string }

func (a loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS || server.Name != a.host {
		return "", nil, errors.New("invalid SMTP peer")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.TrimRight(strings.ToLower(string(prompt)), ":\x00") {
	case "user name", "username":
		return []byte(a.user), nil
	case "password":
		return []byte(a.password), nil
	}
	return nil, errors.New("unknown SMTP login challenge")
}

func (c smtpCredential) authenticate(client *smtp.Client) error {
	ok, offers := client.Extension("AUTH")
	methods := strings.Fields(strings.ToUpper(offers))
	switch {
	case ok && slices.Contains(methods, "PLAIN"):
		return client.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host))
	case ok && slices.Contains(methods, "LOGIN"):
		return client.Auth(loginAuth{c.Host, c.Username, c.Password})
	default:
		return errors.New("relay requires unsupported authentication")
	}
}

func (s *SignInEmail) submit(app, dep, recipient, code string) (string, string) {
	const failure = "temporarily_unavailable"
	cred := s.credential
	deadline := time.Now().Add(8 * time.Second)
	conn, err := tls.DialWithDialer(&net.Dialer{Deadline: deadline}, "tcp", net.JoinHostPort(cred.Host, strconv.Itoa(int(cred.Port))), s.tlsConfig)
	if err != nil {
		return failure, "dial"
	}
	defer conn.Close()
	if conn.SetDeadline(deadline) != nil {
		return failure, "deadline"
	}
	client, err := smtp.NewClient(conn, cred.Host)
	if err != nil {
		return failure, "client"
	}
	defer client.Close()
	if cred.authenticate(client) != nil {
		return failure, "auth"
	}
	if s.recipient(app, dep) != recipient {
		return "disabled", ""
	}
	if client.Mail(cred.Sender) != nil {
		return failure, "mail"
	}
	if client.Rcpt(recipient) != nil {
		return failure, "rcpt"
	}
	data, err := client.Data()
	if err != nil {
		return failure, "data"
	}
	raw, err := formatAppSignInMIME(cred.Sender, recipient, code, time.Now())
	if err != nil {
		return failure, "mime"
	}
	_, err = data.Write(raw)
	if err != nil || data.Close() != nil {
		return failure, "write"
	}
	return "accepted", ""
}

func formatAppSignInMIME(sender, recipient, code string, now time.Time) ([]byte, error) {
	subject, htmlBody, plainBody := droppolicy.AppSignInCodeEmail(code)
	var body bytes.Buffer
	alt := multipart.NewWriter(&body)
	partText, err := alt.CreatePart(textproto.MIMEHeader{
		"Content-Type": []string{"text/plain; charset=utf-8"},
	})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(partText, strings.ReplaceAll(plainBody, "\n", "\r\n")); err != nil {
		return nil, err
	}
	var relatedBuf bytes.Buffer
	rel := multipart.NewWriter(&relatedBuf)
	partHTML, err := rel.CreatePart(textproto.MIMEHeader{
		"Content-Type": []string{"text/html; charset=utf-8"},
	})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(partHTML, htmlBody); err != nil {
		return nil, err
	}
	partLogo, err := rel.CreatePart(textproto.MIMEHeader{
		"Content-Type":              []string{fmt.Sprintf("image/png; name=%q", droppolicy.EmailLogoCID)},
		"Content-Disposition":       []string{fmt.Sprintf("inline; filename=%q", droppolicy.EmailLogoCID)},
		"Content-ID":                []string{"<" + droppolicy.EmailLogoCID + ">"},
		"Content-Transfer-Encoding": []string{"base64"},
	})
	if err != nil {
		return nil, err
	}
	encoded := base64.StdEncoding.EncodeToString(droppolicy.EmailLogoPNG)
	for i := 0; i < len(encoded); i += 76 {
		end := min(i+76, len(encoded))
		if _, err := io.WriteString(partLogo, encoded[i:end]+"\r\n"); err != nil {
			return nil, err
		}
	}
	if err := rel.Close(); err != nil {
		return nil, err
	}
	partRel, err := alt.CreatePart(textproto.MIMEHeader{
		"Content-Type": []string{fmt.Sprintf("multipart/related; boundary=%q", rel.Boundary())},
	})
	if err != nil {
		return nil, err
	}
	if _, err := partRel.Write(relatedBuf.Bytes()); err != nil {
		return nil, err
	}
	if err := alt.Close(); err != nil {
		return nil, err
	}
	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nDate: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=%q\r\n\r\n",
		sender, recipient, now.Format(time.RFC1123Z), subject, alt.Boundary())
	msg.Write(body.Bytes())
	return msg.Bytes(), nil
}
