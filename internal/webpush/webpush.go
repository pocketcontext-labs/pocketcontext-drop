// Package webpush implements RFC 8030 (Generic Event Delivery Using HTTP Push),
// RFC 8291 (Message Encryption for Web Push, aes128gcm / RFC 8188), and
// RFC 8292 (Voluntary Application Server Identification / VAPID) in pure Go
// using only the standard library.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// Environment variables configuring server-side VAPID credentials.
const (
	EnvPublicKey  = "DROP_VAPID_PUBLIC_KEY"
	EnvPrivateKey = "DROP_VAPID_PRIVATE_KEY"
	EnvSubject    = "DROP_VAPID_SUBJECT"

	DefaultSubject   = "mailto:drop@pocketcontext.com"
	MaxPayloadBytes  = 3072 // Conservative bound under Apple/FCM 4 KiB encrypted limit.
	MaxEndpointBytes = 2048
	DefaultRecordRS  = 4096
)

var (
	ErrInvalidConfig    = errors.New("webpush: invalid VAPID configuration")
	ErrInvalidEndpoint  = errors.New("webpush: invalid push endpoint")
	ErrDisallowedHost   = errors.New("webpush: push endpoint host is not allowed")
	ErrNonPublicAddress = errors.New("webpush: push endpoint does not resolve to a public address")
	ErrInvalidKey       = errors.New("webpush: invalid subscriber key")
	ErrPayloadTooLarge  = errors.New("webpush: payload exceeds maximum size")
)

// Config holds validated VAPID server keys and subject.
type Config struct {
	PublicKey  string
	PrivateKey string
	Subject    string
	ecdsaKey   *ecdsa.PrivateKey
}

// Subscription holds one browser PushSubscription's target and keys.
type Subscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

// Message is the JSON notification payload encrypted and delivered to /sw.js.
type Message struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag,omitempty"`
	URL   string `json:"url,omitempty"`
}

// SendOptions tunes one Web Push HTTP POST request.
type SendOptions struct {
	TTL     int    // seconds; defaults to 86400
	Urgency string // very-low, low, normal, high; defaults to high
	Topic   string // optional RFC 8030 Topic (<=32 URL-safe chars)
}

// SendResult captures the push service's HTTP response without leaking endpoint URLs.
type SendResult struct {
	StatusCode int
	Gone       bool // true on HTTP 404 or 410 (subscription permanently expired)
}

// Client delivers encrypted VAPID-authenticated Web Push messages.
type Client struct {
	Config *Config
	// HTTPClient overrides the default SSRF-hardened HTTP client (tests only).
	HTTPClient *http.Client
	// AllowUnsafeEndpoints bypasses the HTTPS/host-allowlist/public-IP checks
	// (tests only; never set from runtime configuration).
	AllowUnsafeEndpoints bool
	// Now overrides time.Now (tests only).
	Now func() time.Time
}

// GenerateVAPIDKeys creates a fresh P-256 VAPID keypair encoded as unpadded
// URL-safe base64 (65-byte uncompressed public point, 32-byte raw scalar).
func GenerateVAPIDKeys() (publicKey, privateKey string, err error) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	pubBytes := priv.PublicKey().Bytes()
	privBytes := priv.Bytes()
	return base64.RawURLEncoding.EncodeToString(pubBytes),
		base64.RawURLEncoding.EncodeToString(privBytes),
		nil
}

// ParseConfig validates a VAPID public/private keypair and subject.
func ParseConfig(publicKey, privateKey, subject string) (*Config, error) {
	pubStr := strings.TrimRight(strings.TrimSpace(publicKey), "=")
	privStr := strings.TrimRight(strings.TrimSpace(privateKey), "=")
	subj := strings.TrimSpace(subject)
	if subj == "" {
		subj = DefaultSubject
	}
	if err := validateSubject(subj); err != nil {
		return nil, err
	}
	privBytes, err := decodeBase64URL(privStr)
	if err != nil || len(privBytes) != 32 {
		return nil, fmt.Errorf("%w: private key must be 32 raw bytes encoded in base64url", ErrInvalidConfig)
	}
	pubBytes, err := decodeBase64URL(pubStr)
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		return nil, fmt.Errorf("%w: public key must be a 65-byte uncompressed P-256 point in base64url", ErrInvalidConfig)
	}
	ecdhPriv, err := ecdh.P256().NewPrivateKey(privBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid P-256 private scalar", ErrInvalidConfig)
	}
	if !bytes.Equal(ecdhPriv.PublicKey().Bytes(), pubBytes) {
		return nil, fmt.Errorf("%w: public key does not match private key", ErrInvalidConfig)
	}
	curve := elliptic.P256()
	x := new(big.Int).SetBytes(pubBytes[1:33])
	y := new(big.Int).SetBytes(pubBytes[33:65])
	if !curve.IsOnCurve(x, y) {
		return nil, fmt.Errorf("%w: public key is not on P-256", ErrInvalidConfig)
	}
	ecdsaPriv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y},
		D:         new(big.Int).SetBytes(privBytes),
	}
	return &Config{
		PublicKey:  base64.RawURLEncoding.EncodeToString(pubBytes),
		PrivateKey: base64.RawURLEncoding.EncodeToString(privBytes),
		Subject:    subj,
		ecdsaKey:   ecdsaPriv,
	}, nil
}

// ConfigFromEnv reads VAPID configuration from DROP_VAPID_* environment variables.
// Returns (nil, nil) when none of the variables are set.
func ConfigFromEnv(getenv func(string) string) (*Config, error) {
	pub := strings.TrimSpace(getenv(EnvPublicKey))
	priv := strings.TrimSpace(getenv(EnvPrivateKey))
	subj := strings.TrimSpace(getenv(EnvSubject))
	if pub == "" && priv == "" && subj == "" {
		return nil, nil
	}
	if pub == "" || priv == "" {
		return nil, fmt.Errorf("%s and %s must both be set when configuring Web Push", EnvPublicKey, EnvPrivateKey)
	}
	return ParseConfig(pub, priv, subj)
}

func validateSubject(subj string) error {
	if len(subj) < 8 || len(subj) > 256 {
		return fmt.Errorf("%w: subject must be 8-256 characters", ErrInvalidConfig)
	}
	for i := 0; i < len(subj); i++ {
		if subj[i] <= 0x20 || subj[i] >= 0x7f {
			return fmt.Errorf("%w: subject must be printable ASCII without spaces", ErrInvalidConfig)
		}
	}
	if strings.HasPrefix(subj, "mailto:") {
		addr := strings.TrimPrefix(subj, "mailto:")
		if !strings.Contains(addr, "@") || strings.HasPrefix(addr, "@") || strings.HasSuffix(addr, "@") {
			return fmt.Errorf("%w: mailto subject must contain a valid email address", ErrInvalidConfig)
		}
		return nil
	}
	if strings.HasPrefix(subj, "https://") {
		u, err := url.Parse(subj)
		if err != nil || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("%w: https subject must be a valid URL", ErrInvalidConfig)
		}
		return nil
	}
	return fmt.Errorf("%w: subject must start with mailto: or https://", ErrInvalidConfig)
}

func decodeBase64URL(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty")
	}
	s = strings.TrimRight(s, "=")
	return base64.RawURLEncoding.DecodeString(s)
}

// ValidateSubscriberKeys checks p256dh (65-byte uncompressed P-256 point) and
// auth (16-byte authentication secret), returning canonical RawURLEncoding values.
func ValidateSubscriberKeys(p256dh, auth string) (cleanP256dh, cleanAuth string, err error) {
	pubBytes, err := decodeBase64URL(p256dh)
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		return "", "", fmt.Errorf("%w: p256dh must be a 65-byte uncompressed P-256 public key", ErrInvalidKey)
	}
	if _, err := ecdh.P256().NewPublicKey(pubBytes); err != nil {
		return "", "", fmt.Errorf("%w: p256dh is not a valid P-256 public key", ErrInvalidKey)
	}
	authBytes, err := decodeBase64URL(auth)
	if err != nil || len(authBytes) != 16 {
		return "", "", fmt.Errorf("%w: auth secret must be 16 bytes", ErrInvalidKey)
	}
	return base64.RawURLEncoding.EncodeToString(pubBytes),
		base64.RawURLEncoding.EncodeToString(authBytes),
		nil
}

// AllowedPushHost reports whether host belongs to a well-known browser Web Push
// service (Apple, Google FCM, Mozilla Autopush, Windows WNS).
func AllowedPushHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || net.ParseIP(h) != nil {
		return false
	}
	// Basic DNS label sanity.
	for _, label := range strings.Split(h, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	switch {
	case h == "web.push.apple.com",
		strings.HasSuffix(h, ".push.apple.com"),
		h == "fcm.googleapis.com",
		strings.HasSuffix(h, ".fcm.googleapis.com"),
		h == "updates.push.services.mozilla.com",
		strings.HasSuffix(h, ".push.services.mozilla.com"),
		strings.HasSuffix(h, ".notify.windows.com"):
		return true
	default:
		return false
	}
}

// ValidateEndpoint validates a Web Push endpoint URL and returns its parsed URL
// and normalized hostname. When allowUnsafe is false, requires https://, port
// 443 (or empty), no userinfo, and a host in AllowedPushHost.
func ValidateEndpoint(raw string, allowUnsafe bool) (*url.URL, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > MaxEndpointBytes {
		return nil, "", ErrInvalidEndpoint
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return nil, "", ErrInvalidEndpoint
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, "", ErrInvalidEndpoint
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if allowUnsafe {
		if u.Scheme != "http" && u.Scheme != "https" {
			return nil, "", ErrInvalidEndpoint
		}
		return u, host, nil
	}
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
		return nil, "", ErrInvalidEndpoint
	}
	if u.Path == "" || u.Path == "/" {
		return nil, "", ErrInvalidEndpoint
	}
	if !AllowedPushHost(host) {
		return nil, "", ErrDisallowedHost
	}
	return u, host, nil
}

// Special-use IP ranges rejected even if DNS returns them.
var specialUseIPs = []netip.Prefix{
	// IPv4 special-use
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6 special-use
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// IsPublicIP reports whether ip is a routable public unicast IPv4 or IPv6 address.
func IsPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, block := range specialUseIPs {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

func dialPublicPush(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, ErrInvalidEndpoint
	}
	if !AllowedPushHost(host) {
		return nil, ErrDisallowedHost
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, ErrNonPublicAddress
	}
	for _, ip := range ips {
		if !IsPublicIP(ip) {
			return nil, ErrNonPublicAddress
		}
	}
	dialer := &net.Dialer{Timeout: 6 * time.Second}
	var lastErr error
	for _, ip := range ips {
		addr := net.JoinHostPort(ip.Unmap().String(), port)
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrNonPublicAddress
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext:           dialPublicPush,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 8 * time.Second,
			MaxIdleConns:          16,
			IdleConnTimeout:       30 * time.Second,
		},
		// Never follow redirects from a push service (SSRF protection).
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// SignVAPID constructs an RFC 8292 ES256 JWT for the given audience origin
// (e.g. "https://web.push.apple.com") expiring at exp.
func (c *Config) SignVAPID(audience string, exp time.Time) (string, error) {
	if c == nil || c.ecdsaKey == nil {
		return "", ErrInvalidConfig
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claimsBytes, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{
		Aud: audience,
		Exp: exp.Unix(),
		Sub: c.Subject,
	})
	if err != nil {
		return "", err
	}
	claims := base64.RawURLEncoding.EncodeToString(claimsBytes)
	signingInput := header + "." + claims
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, c.ecdsaKey, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyVAPID verifies a VAPID ES256 JWT signed by pubKeyB64 and returns its
// parsed aud, exp, and sub claims.
func VerifyVAPID(token, pubKeyB64 string) (aud string, exp int64, sub string, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", 0, "", errors.New("malformed jwt")
	}
	pubBytes, err := decodeBase64URL(pubKeyB64)
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		return "", 0, "", ErrInvalidKey
	}
	sig, err := decodeBase64URL(parts[2])
	if err != nil || len(sig) != 64 {
		return "", 0, "", errors.New("invalid signature length")
	}
	pub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(pubBytes[1:33]),
		Y:     new(big.Int).SetBytes(pubBytes[33:65]),
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return "", 0, "", errors.New("invalid jwt signature")
	}
	var hdr struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}
	hdrBytes, err := decodeBase64URL(parts[0])
	if err != nil || json.Unmarshal(hdrBytes, &hdr) != nil || hdr.Alg != "ES256" {
		return "", 0, "", errors.New("invalid jwt header")
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	claimsBytes, err := decodeBase64URL(parts[1])
	if err != nil || json.Unmarshal(claimsBytes, &claims) != nil {
		return "", 0, "", errors.New("invalid jwt claims")
	}
	return claims.Aud, claims.Exp, claims.Sub, nil
}

func hkdfExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}

func hkdfExpandSingle(prk, info []byte, length int) []byte {
	mac := hmac.New(sha256.New, prk)
	mac.Write(info)
	mac.Write([]byte{0x01})
	return mac.Sum(nil)[:length]
}

// Encrypt encrypts plaintext for a subscriber's (p256dh, auth) using RFC 8291
// / RFC 8188 aes128gcm content coding.
func Encrypt(plaintext []byte, uaPublicB64, authSecretB64 string) ([]byte, error) {
	if len(plaintext) > MaxPayloadBytes {
		return nil, ErrPayloadTooLarge
	}
	uaPubBytes, err := decodeBase64URL(uaPublicB64)
	if err != nil || len(uaPubBytes) != 65 || uaPubBytes[0] != 0x04 {
		return nil, ErrInvalidKey
	}
	authSecret, err := decodeBase64URL(authSecretB64)
	if err != nil || len(authSecret) != 16 {
		return nil, ErrInvalidKey
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	return encryptDeterministic(plaintext, uaPubBytes, authSecret, asPriv, salt, DefaultRecordRS)
}

func encryptDeterministic(plaintext, uaPubBytes, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte, rs uint32) ([]byte, error) {
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, ErrInvalidKey
	}
	ecdhSecret, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPubBytes := asPriv.PublicKey().Bytes()

	// RFC 8291 §3.3:
	// PRK_key = HMAC-SHA-256(auth_secret, ecdh_secret)
	// key_info = "WebPush: info" || 0x00 || ua_public || as_public
	// IKM = HMAC-SHA-256(PRK_key, key_info || 0x01)
	prkKey := hkdfExtract(authSecret, ecdhSecret)
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm := hkdfExpandSingle(prkKey, keyInfo, 32)

	// RFC 8188 §2.2 & §2.3:
	// PRK = HMAC-SHA-256(salt, IKM)
	// CEK = HMAC-SHA-256(PRK, "Content-Encoding: aes128gcm" || 0x00 || 0x01)[0..15]
	// NONCE = HMAC-SHA-256(PRK, "Content-Encoding: nonce" || 0x00 || 0x01)[0..11]
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpandSingle(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpandSingle(prk, []byte("Content-Encoding: nonce\x00"), 12)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Single final record: plaintext || 0x02 (final record delimiter).
	record := make([]byte, len(plaintext)+1)
	copy(record, plaintext)
	record[len(plaintext)] = 0x02
	ciphertext := aead.Seal(nil, nonce, record, nil)

	// RFC 8188 §2.1 header: salt(16) || rs(4) || idlen(1) || keyid(65)
	header := make([]byte, 16+4+1+len(asPubBytes))
	copy(header[:16], salt)
	binary.BigEndian.PutUint32(header[16:20], rs)
	header[20] = byte(len(asPubBytes))
	copy(header[21:], asPubBytes)

	out := make([]byte, 0, len(header)+len(ciphertext))
	out = append(out, header...)
	out = append(out, ciphertext...)
	return out, nil
}

// Decrypt decrypts an RFC 8291 / RFC 8188 aes128gcm payload given the
// subscriber's private scalar (raw 32 bytes base64url) and auth secret (16 bytes base64url).
func Decrypt(body []byte, uaPrivateB64, authSecretB64 string) ([]byte, error) {
	if len(body) < 16+4+1+65+17 {
		return nil, errors.New("webpush: encrypted payload too short")
	}
	uaPrivBytes, err := decodeBase64URL(uaPrivateB64)
	if err != nil || len(uaPrivBytes) != 32 {
		return nil, ErrInvalidKey
	}
	authSecret, err := decodeBase64URL(authSecretB64)
	if err != nil || len(authSecret) != 16 {
		return nil, ErrInvalidKey
	}
	uaPriv, err := ecdh.P256().NewPrivateKey(uaPrivBytes)
	if err != nil {
		return nil, ErrInvalidKey
	}
	salt := body[:16]
	idLen := int(body[20])
	if idLen != 65 || len(body) < 21+idLen+17 {
		return nil, errors.New("webpush: invalid aes128gcm header")
	}
	asPubBytes := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]

	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		return nil, err
	}
	ecdhSecret, err := uaPriv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	uaPubBytes := uaPriv.PublicKey().Bytes()

	prkKey := hkdfExtract(authSecret, ecdhSecret)
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm := hkdfExpandSingle(prkKey, keyInfo, 32)

	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpandSingle(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpandSingle(prk, []byte("Content-Encoding: nonce\x00"), 12)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}
	// Strip trailing zero padding and the final 0x02 record delimiter.
	end := len(plain)
	for end > 0 && plain[end-1] == 0x00 {
		end--
	}
	if end == 0 || plain[end-1] != 0x02 {
		return nil, errors.New("webpush: missing aes128gcm final record delimiter")
	}
	return plain[:end-1], nil
}

func audienceForURL(u *url.URL) string {
	host := u.Host
	if u.Scheme == "https" && u.Port() == "443" {
		host = u.Hostname()
	} else if u.Scheme == "http" && u.Port() == "80" {
		host = u.Hostname()
	}
	return u.Scheme + "://" + host
}

func sanitizeTopicHeader(topic string) string {
	var b strings.Builder
	for i := 0; i < len(topic) && b.Len() < 32; i++ {
		c := topic[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// Send encrypts msg, signs a VAPID JWT, and POSTs it to sub.Endpoint.
func (c *Client) Send(ctx context.Context, sub Subscription, msg Message, opts SendOptions) (SendResult, error) {
	if c == nil || c.Config == nil || c.Config.ecdsaKey == nil {
		return SendResult{}, ErrInvalidConfig
	}
	u, _, err := ValidateEndpoint(sub.Endpoint, c.AllowUnsafeEndpoints)
	if err != nil {
		return SendResult{}, err
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return SendResult{}, err
	}
	encrypted, err := Encrypt(payload, sub.P256dh, sub.Auth)
	if err != nil {
		return SendResult{}, err
	}
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	jwt, err := c.Config.SignVAPID(audienceForURL(u), now.Add(12*time.Hour))
	if err != nil {
		return SendResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(encrypted))
	if err != nil {
		return SendResult{}, ErrInvalidEndpoint
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 86400
	}
	urgency := opts.Urgency
	switch urgency {
	case "very-low", "low", "normal", "high":
	default:
		urgency = "high"
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", fmt.Sprintf("%d", ttl))
	req.Header.Set("Urgency", urgency)
	if topic := sanitizeTopicHeader(opts.Topic); topic != "" {
		req.Header.Set("Topic", topic)
	}
	req.Header.Set("Authorization", fmt.Sprintf("vapid t=%s, k=%s", jwt, c.Config.PublicKey))

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return SendResult{}, errors.New("push service unreachable")
	}
	defer resp.Body.Close()
	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))

	res := SendResult{StatusCode: resp.StatusCode}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return res, nil
	}
	reason := safePushErrorReason(errBody)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		res.Gone = true
		return res, fmt.Errorf("push subscription expired (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return res, fmt.Errorf("push service redirect refused (HTTP %d)", resp.StatusCode)
	}
	if reason != "" {
		return res, fmt.Errorf("push service returned HTTP %d (%s)", resp.StatusCode, reason)
	}
	return res, fmt.Errorf("push service returned HTTP %d", resp.StatusCode)
}

// safePushErrorReason extracts a short, non-sensitive error code/reason (such as
// Apple APNs {"reason":"BadJwtToken"}) without echoing URLs or tokens.
func safePushErrorReason(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var obj struct {
		Reason  string `json:"reason"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	candidate := ""
	if json.Unmarshal(trimmed, &obj) == nil {
		switch {
		case obj.Reason != "":
			candidate = obj.Reason
		case obj.Error != "":
			candidate = obj.Error
		case obj.Message != "":
			candidate = obj.Message
		}
	} else {
		candidate = string(trimmed)
	}
	// Strip anything containing scheme/path markers and keep short printable ASCII.
	if strings.Contains(candidate, "://") || strings.Contains(candidate, "http") {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(candidate) && b.Len() < 64; i++ {
		c := candidate[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ' ' || c == '_' || c == '-' || c == '.' || c == ':' {
			b.WriteByte(c)
		}
	}
	return strings.TrimSpace(b.String())
}
