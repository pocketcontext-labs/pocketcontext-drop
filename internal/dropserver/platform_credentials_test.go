package dropserver_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/logger"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func randomSentinel(label string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return label + "-" + hex.EncodeToString(b)
}

// zoneTokens records the tokens dns credentials built zones with.
type zoneTokens struct {
	mu     sync.Mutex
	tokens []string
	zone   *dnsx.Fake
}

func (z *zoneTokens) build(zoneID, token string) (dnsx.Provider, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.tokens = append(z.tokens, token)
	return z.zone, nil
}

func platformServices(h *droptest.Hosted, zones *zoneTokens) dropserver.Services {
	return dropserver.Services{AppDomain: droptest.AppDomain, Keys: h.Keys, KMSKeyID: awsx.FakeKeyID, NewDNS: zones.build, Secrets: h.Secrets}
}

func smtpInput(password string) map[string]any {
	return map[string]any{"name": "smtp", "smtp": map[string]any{"host": "smtp.resend.example", "port": 465, "username": "resend", "password": password, "from": "login@drop.example.test"}}
}

func dnsInput(token string) map[string]any {
	return map[string]any{"name": "dns", "dns": map[string]any{"zone_id": strings.Repeat("ab", 16), "token": token}}
}

// TestPlatformCredentialSentinel: platform credential values reach only KMS
// envelopes and memory: never a database column in plaintext, an answer, an
// event, a log line or MCP. Only admins set, list or delete them.
func TestPlatformCredentialSentinel(t *testing.T) {
	var std bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&std)
	defer log.SetOutput(previous)
	h := droptest.NewHosted(t, droptest.Options{})
	handler := h.App.Logger().Handler().(*logger.BatchHandler)
	handler.SetLevel(slog.Level(-99999))
	zones := &zoneTokens{zone: dnsx.NewFake()}
	dropserver.SetServices(h.App, platformServices(h, zones))
	password, token := randomSentinel("SMTP-SENTINEL"), randomSentinel("DNS-SENTINEL")

	owner := h.Token(h.Owner())
	_, admin := h.User("second-admin@example.test", "admin")
	_, user := h.User("user@example.test", "user")
	_, developer := h.User("dev@example.test", "developer")
	var answers []leakscan.Source
	call := func(auth, op string, input any, key ...string) droptest.OpResult {
		r := h.Op(auth, op, input, key...)
		answers = append(answers, leakscan.Text(op, r.Raw))
		return r
	}

	// Before anything is stored: the environment (core's settings) is in use.
	list := call(owner, "platform_credential.list", nil)
	if list.Status != 200 || !strings.Contains(list.Raw, `"in_use":"environment"`) || !strings.Contains(list.Raw, `"key_configured":true`) {
		t.Fatalf("list before: %s", list.Raw)
	}
	// Refusals never echo a value.
	for _, r := range []droptest.OpResult{
		call(user, "platform_credential.set", smtpInput(password)),
		call(developer, "platform_credential.set", smtpInput(password)),
		call("", "platform_credential.set", smtpInput(password)),
		call(owner, "platform_credential.set", map[string]any{"name": "smtp", "dns": dnsInput(token)["dns"]}),
		call(owner, "platform_credential.set", map[string]any{"name": "ssh", "smtp": smtpInput(password)["smtp"]}),
		call(owner, "platform_credential.set", map[string]any{"name": "smtp", "smtp": map[string]any{"host": "h", "port": 465, "username": "u", "password": password + "\n", "from": "a@b.test"}}),
		call(owner, "platform_credential.set", map[string]any{"name": "smtp", "smtp": map[string]any{"host": "h", "port": 465, "username": "u", "password": password, "from": password}}),
		call(owner, "platform_credential.set", map[string]any{"name": "dns", "dns": map[string]any{"zone_id": password, "token": token}}),
		call(owner, "platform_credential.set", map[string]any{"name": "dns", "dns": map[string]any{"zone_id": strings.Repeat("ab", 16), "token": token + " x"}}),
		call(owner, "platform_credential.set", map[string]any{"name": "dns", "dns": dnsInput(token)["dns"], "extra": password}),
		call(user, "platform_credential.list", nil),
		call(developer, "platform_credential.delete", map[string]any{"name": "smtp"}),
	} {
		if r.Status == 200 {
			t.Fatalf("accepted: %s", r.Raw)
		}
	}
	// A failing KMS: a generic answer, a code-only log line, nothing stored.
	h.Keys.SetFail(errors.New("KMS refused " + password))
	if r := call(owner, "platform_credential.set", smtpInput(password)); r.Status != http.StatusBadGateway || r.Error["code"] != dropapi.CodeCredentialStoreFailed {
		t.Fatalf("failing KMS: %s", r.Raw)
	}
	h.Keys.SetFail(nil)

	// Set both; the idempotency key is ignored (nothing hashed or stored).
	set := call(owner, "platform_credential.set", smtpInput(password), "smtp-1")
	if set.Status != 200 || set.Replayed || !strings.Contains(set.Raw, `"in_use":"database"`) || !strings.Contains(set.Raw, `"version":1`) {
		t.Fatalf("set smtp: %s", set.Raw)
	}
	if again := call(owner, "platform_credential.set", smtpInput(password), "smtp-1"); again.Status != 200 || again.Replayed || !strings.Contains(again.Raw, `"version":2`) {
		t.Fatalf("set smtp again: %s", again.Raw)
	}
	if r := call(admin, "platform_credential.set", dnsInput(token)); r.Status != 200 {
		t.Fatalf("set dns: %s", r.Raw)
	}
	var keys int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM op_keys").Row(&keys); err != nil || keys != 0 {
		t.Fatalf("an idempotency key was stored for a credential: %d %v", keys, err)
	}
	// The control: the mailer and the DNS sync use the values.
	if s := h.App.Settings().SMTP; s.Password != password || s.Host != "smtp.resend.example" || !s.TLS || h.App.Settings().Meta.SenderAddress != "login@drop.example.test" {
		t.Fatal("the smtp credential is not in use")
	}
	if !slices.Contains(zones.tokens, token) || dropserver.CurrentDNSForTest(h.App) != dnsx.Provider(zones.zone) {
		t.Fatal("the dns credential is not in use")
	}
	list = call(owner, "platform_credential.list", nil)
	if strings.Count(list.Raw, `"in_use":"database"`) != 2 || !strings.Contains(list.Raw, awsx.FakeKeyARN) {
		t.Fatalf("list after: %s", list.Raw)
	}
	// MCP offers none of them, and the events show metadata only.
	for _, role := range []dropapi.Role{dropapi.RoleAdmin, dropapi.RoleUser, dropapi.RoleDeveloper} {
		for _, name := range dropapi.MCPWriteNames(role) {
			if strings.HasPrefix(name, "platform_credential.") {
				t.Fatalf("MCP offers %s", name)
			}
		}
	}
	events := call(owner, "event.list", map[string]any{"all": true})
	if !strings.Contains(events.Raw, `"platform_credential.set"`) || !strings.Contains(events.Raw, `"fields":["host","port","username","password","from","tls"]`) {
		t.Fatalf("events: %s", events.Raw)
	}
	call(user, "event.list", map[string]any{})
	for _, path := range []string{"/api/collections/events/records?perPage=200", "/api/collections/drop_platform_credentials/records", "/api/context/sql"} {
		for _, auth := range []string{owner, user} {
			w := h.Request("GET", path, auth, "")
			answers = append(answers, leakscan.Text(path, w.Body.String()))
		}
	}
	if w := h.Request("GET", "/api/collections/drop_platform_credentials/records", owner, ""); w.Code != http.StatusNotFound {
		t.Fatalf("the credentials table is reachable through the records API: %d", w.Code)
	}

	// Delete: back to the environment.
	if r := call(owner, "platform_credential.delete", map[string]any{"name": "smtp"}); r.Status != 200 || !strings.Contains(r.Raw, `"in_use":"environment"`) {
		t.Fatalf("delete: %s", r.Raw)
	}
	if h.App.Settings().SMTP.Password != "synthetic" {
		t.Fatal("deleting the smtp credential did not restore the environment settings")
	}
	if r := call(owner, "platform_credential.delete", map[string]any{"name": "smtp"}); r.Status != http.StatusNotFound {
		t.Fatalf("delete twice: %s", r.Raw)
	}

	if err := handler.WriteAll(context.WithValue(context.Background(), logger.BlockKey, true)); err != nil {
		t.Fatal(err)
	}
	if logs := dumpTables(t, h.App.AuxDB()); !strings.Contains(logs, "Drop platform credential store failed") {
		t.Fatalf("the KMS failure was not logged: %s", logs)
	}
	sentinels := []leakscan.Sentinel{{Label: "smtp password", Value: password}, {Label: "dns token", Value: token}}
	sources := append(answers, leakscan.DB("database", h.App.DB()), leakscan.DB("logs", h.App.AuxDB()), leakscan.Text("std", std.String()))
	leakscan.Require(t, sentinels, sources...)
	// The table holds ciphertext, not plaintext.
	var rows int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_platform_credentials WHERE length(ciphertext) > 28 AND length(wrapped_key) > 0 AND key_arn != ''").Row(&rows); err != nil || rows != 1 {
		t.Fatalf("stored rows: %d %v", rows, err)
	}
}

// TestPlatformCredentialsAtStart: stored credentials are decrypted at start
// and take precedence over the environment; a value that does not open (KMS
// outage, another instance's context) leaves the environment in use and is
// retried; a hosted restore keeps them.
func TestPlatformCredentialsAtStart(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	zones := &zoneTokens{zone: dnsx.NewFake()}
	dropserver.SetServices(h.App, platformServices(h, zones))
	owner := h.Token(h.Owner())
	h.MustOp(owner, "platform_credential.set", smtpInput("stored-password"))
	h.MustOp(owner, "platform_credential.set", dnsInput("stored-token"))

	restart := func() {
		dropserver.ForgetPlatformCredentialsForTest(h.App)
		if h.App.Settings().SMTP.Password != "synthetic" {
			t.Fatal("the restart did not restore the environment")
		}
		dropserver.LoadPlatformCredentials(context.Background(), h.App)
	}
	restart()
	if h.App.Settings().SMTP.Password != "stored-password" || dropserver.CurrentDNSForTest(h.App) != dnsx.Provider(zones.zone) {
		t.Fatal("stored credentials were not loaded at start")
	}

	h.Keys.SetFail(errors.New("KMS outage"))
	restart()
	if h.App.Settings().SMTP.Password != "synthetic" || dropserver.CurrentDNSForTest(h.App) != nil {
		t.Fatal("an undecryptable credential replaced the environment")
	}
	if list := h.Op(owner, "platform_credential.list", nil); strings.Count(list.Raw, `"pending":true`) != 2 {
		t.Fatalf("pending not reported: %s", list.Raw)
	}
	h.Keys.SetFail(nil)
	dropserver.LoadPlatformCredentials(context.Background(), h.App) // the retry
	if h.App.Settings().SMTP.Password != "stored-password" {
		t.Fatal("the retry did not load the credential")
	}

	// A value sealed for another instance (domain) never opens here.
	if _, err := h.App.DB().NewQuery(`UPDATE drop_platform_credentials SET encryption_context=json_set(encryption_context,'$."drop:domain"','other.example.test') WHERE name='smtp'`).Execute(); err != nil {
		t.Fatal(err)
	}
	restart()
	if h.App.Settings().SMTP.Password != "synthetic" {
		t.Fatal("another instance's credential was used")
	}
	if _, err := h.App.DB().NewQuery(`UPDATE drop_platform_credentials SET encryption_context=json_set(encryption_context,'$."drop:domain"','drop.example.test'), version=version+1 WHERE name='smtp'`).Execute(); err != nil {
		t.Fatal(err)
	}
	restart()
	if h.App.Settings().SMTP.Password != "synthetic" {
		t.Fatal("a ciphertext opened under another version")
	}
	if _, err := h.App.DB().NewQuery(`UPDATE drop_platform_credentials SET version=version-1 WHERE name='smtp'`).Execute(); err != nil {
		t.Fatal(err)
	}

	// --hosted-restore keeps the envelopes: they open only with KMS.
	if err := dropserver.InvalidateNodeTokens(h.App); err != nil {
		t.Fatal(err)
	}
	restart()
	if h.App.Settings().SMTP.Password != "stored-password" {
		t.Fatal("a restore discarded the platform credentials")
	}

	// Without an app domain a stored dns credential is not used (it would
	// otherwise remove every managed record).
	s := platformServices(h, zones)
	s.AppDomain = ""
	dropserver.SetServices(h.App, s)
	if dropserver.CurrentDNSForTest(h.App) != nil {
		t.Fatal("dns used without an app domain")
	}
	// Without KMS nothing can be stored.
	s.Keys = nil
	dropserver.SetServices(h.App, s)
	if r := h.Op(owner, "platform_credential.set", smtpInput("x")); r.Status != http.StatusServiceUnavailable || r.Error["code"] != dropapi.CodeCredentialsUnavailable {
		t.Fatalf("set without KMS: %s", r.Raw)
	}
}

// TestHostedMailNeverUsesSendmail: without an SMTP account a hosted server
// refuses to send instead of running PocketBase's local sendmail.
func TestHostedMailNeverUsesSendmail(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	h.App.Settings().SMTP = core.SMTPConfig{}
	err := h.App.NewMailClient().Send(&mailer.Message{To: nil, Subject: "x", HTML: "x"})
	if err == nil || !strings.Contains(err.Error(), "no SMTP configuration") {
		t.Fatalf("send without SMTP: %v", err)
	}
}
