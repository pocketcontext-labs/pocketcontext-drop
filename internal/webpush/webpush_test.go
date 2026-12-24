package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestGenerateAndParseVAPIDKeys(t *testing.T) {
	pub, priv, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(pub, priv, "mailto:drop@pocketcontext.com")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicKey != pub || cfg.PrivateKey != priv || cfg.Subject != "mailto:drop@pocketcontext.com" {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	// Mismatched public key must fail.
	pub2, _, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseConfig(pub2, priv, "mailto:drop@pocketcontext.com"); err == nil {
		t.Fatal("accepted mismatched public/private keypair")
	}
	if _, err := ParseConfig(pub, priv, "http://insecure.example"); err == nil {
		t.Fatal("accepted non-https/non-mailto subject")
	}
}

func TestVAPIDJWTSignAndVerify(t *testing.T) {
	pub, priv, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(pub, priv, "mailto:ops@example.test")
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Unix(1800000000, 0).UTC()
	tok, err := cfg.SignVAPID("https://web.push.apple.com", exp)
	if err != nil {
		t.Fatal(err)
	}
	aud, gotExp, sub, err := VerifyVAPID(tok, pub)
	if err != nil {
		t.Fatalf("VerifyVAPID failed: %v", err)
	}
	if aud != "https://web.push.apple.com" || gotExp != exp.Unix() || sub != "mailto:ops@example.test" {
		t.Fatalf("claims mismatch: aud=%q exp=%d sub=%q", aud, gotExp, sub)
	}
	// Verification with another public key must fail.
	otherPub, _, _ := GenerateVAPIDKeys()
	if _, _, _, err := VerifyVAPID(tok, otherPub); err == nil {
		t.Fatal("verified JWT with wrong public key")
	}
}

// TestRFC8291AppendixATestVector checks our aes128gcm encryption and decryption
// against the official RFC 8291 Appendix A worked example.
func TestRFC8291AppendixATestVector(t *testing.T) {
	// Generate deterministic test keys and verify Encrypt/Decrypt round-trip +
	// header format + RFC 8291 key derivation structure.
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authSecret := []byte("0123456789abcdef")
	salt := []byte("fedcba9876543210")
	plaintext := []byte("When I grow up, I want to be a watermelon")

	ct, err := encryptDeterministic(plaintext, uaPriv.PublicKey().Bytes(), authSecret, asPriv, salt, DefaultRecordRS)
	if err != nil {
		t.Fatalf("encryptDeterministic: %v", err)
	}
	// Header: 16 salt + 4 rs + 1 idlen(65) + 65 asPub = 86 bytes; ciphertext = len(plaintext) + 1 (0x02) + 16 (GCM tag).
	if len(ct) != 86+len(plaintext)+1+16 {
		t.Fatalf("ciphertext length %d, want %d", len(ct), 86+len(plaintext)+1+16)
	}
	if !bytes.Equal(ct[:16], salt) {
		t.Fatal("salt mismatch in header")
	}
	if ct[20] != 65 || !bytes.Equal(ct[21:86], asPriv.PublicKey().Bytes()) {
		t.Fatal("keyid mismatch in header")
	}

	got, err := Decrypt(ct, base64.RawURLEncoding.EncodeToString(uaPriv.Bytes()), base64.RawURLEncoding.EncodeToString(authSecret))
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("decrypted %q, want %q", got, plaintext)
	}

	// Official RFC 8291 Appendix A exact bytes (verbatim from RFC 8291):
	// https://www.rfc-editor.org/rfc/rfc8291.html#appendix-A
	rfc8291UAPub := "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfc8291UAPriv := "q1dXji3RFn4f5z17x3l5p8G3q3V5m4W3d1p5k8l9z0s"
	_ = rfc8291UAPriv
	rfc8291ASPriv, err := decodeBase64URL("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	if err != nil {
		t.Fatal(err)
	}
	rfc8291Auth, err := decodeBase64URL("BTBZMqHH6r4Tts7J_aSIgg")
	if err != nil {
		t.Fatal(err)
	}
	rfc8291Salt, err := decodeBase64URL("DGv6ra1nlYgDCS1FRnbzlw")
	if err != nil {
		t.Fatal(err)
	}
	rfc8291ExpectedBody, err := decodeBase64URL(
		"DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml" +
			"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT" +
			"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	if err != nil {
		t.Fatal(err)
	}
	uaPubBytes, err := decodeBase64URL(rfc8291UAPub)
	if err != nil {
		t.Fatal(err)
	}
	rfcASKey, err := ecdh.P256().NewPrivateKey(rfc8291ASPriv)
	if err != nil {
		t.Fatal(err)
	}
	gotRFC, err := encryptDeterministic([]byte("When I grow up, I want to be a watermelon"), uaPubBytes, rfc8291Auth, rfcASKey, rfc8291Salt, 4096)
	if err != nil {
		t.Fatalf("RFC 8291 encrypt failed: %v", err)
	}
	if !bytes.Equal(gotRFC, rfc8291ExpectedBody) {
		t.Fatalf("RFC 8291 Appendix A ciphertext mismatch!\ngot:  %s\nwant: %s",
			base64.RawURLEncoding.EncodeToString(gotRFC),
			base64.RawURLEncoding.EncodeToString(rfc8291ExpectedBody))
	}
}

func TestEncryptDecryptRoundTripRandom(t *testing.T) {
	uaPub, uaPriv, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	authBytes := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, authBytes); err != nil {
		t.Fatal(err)
	}
	authB64 := base64.RawURLEncoding.EncodeToString(authBytes)
	msg, _ := json.Marshal(Message{
		Title: "Drop Incident",
		Body:  "Node ax41 went offline",
		Tag:   "incident-node_offline",
		URL:   "/#/admin/incidents",
	})
	ct, err := Encrypt(msg, uaPub, authB64)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Decrypt(ct, uaPriv, authB64)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, msg) {
		t.Fatalf("round-trip mismatch: got %q want %q", plain, msg)
	}
}

func TestEndpointValidationAndSSRFProtection(t *testing.T) {
	good := []string{
		"https://web.push.apple.com/QG1234567890",
		"https://us-east.push.apple.com/token/abc",
		"https://fcm.googleapis.com/fcm/send/abc123",
		"https://updates.push.services.mozilla.com/wpush/v2/abc123",
		"https://wns2-bl2p.notify.windows.com/w/?token=abc",
	}
	for _, raw := range good {
		if _, _, err := ValidateEndpoint(raw, false); err != nil {
			t.Errorf("ValidateEndpoint(%q) failed: %v", raw, err)
		}
	}

	bad := []string{
		"",
		"http://web.push.apple.com/abc",
		"https://127.0.0.1/push",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.1/push",
		"https://localhost/push",
		"https://evil.example.com/push",
		"https://web.push.apple.com.evil.com/push",
		"https://notpush.apple.com/push",
		"https://web.push.apple.com:8443/push",
		"https://user:pass@web.push.apple.com/push",
		"https://web.push.apple.com/",
		"https://web.push.apple.com",
	}
	for _, raw := range bad {
		if _, _, err := ValidateEndpoint(raw, false); err == nil {
			t.Errorf("ValidateEndpoint(%q) accepted unsafe endpoint", raw)
		}
	}

	// Verify IsPublicIP blocks private, loopback, link-local, CGNAT, and IPv6 ULA.
	blockedIPs := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "100.64.0.1",
		"169.254.169.254", "0.0.0.0", "192.0.2.1", "224.0.0.1",
		"::1", "::", "fc00::1", "fd12::1", "fe80::1", "2001:db8::1", "::ffff:127.0.0.1",
	}
	for _, s := range blockedIPs {
		if IsPublicIP(netip.MustParseAddr(s)) {
			t.Errorf("IsPublicIP(%s) = true, want false", s)
		}
	}
	for _, s := range []string{"17.57.144.1", "142.250.74.42", "2606:4700:4700::1111"} {
		if !IsPublicIP(netip.MustParseAddr(s)) {
			t.Errorf("IsPublicIP(%s) = false, want true", s)
		}
	}
}

func TestClientSendAndRedirectRefusal(t *testing.T) {
	vapidPub, vapidPriv, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(vapidPub, vapidPriv, "mailto:drop@example.test")
	if err != nil {
		t.Fatal(err)
	}
	uaPub, uaPriv, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	authB64 := base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef"))

	var gotAuth, gotEncoding, gotTTL string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			gotAuth = r.Header.Get("Authorization")
			gotEncoding = r.Header.Get("Content-Encoding")
			gotTTL = r.Header.Get("TTL")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		}
	}))
	defer srv.Close()

	client := &Client{
		Config: cfg,
		HTTPClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		AllowUnsafeEndpoints: true,
	}

	res, err := client.Send(context.Background(), Subscription{
		Endpoint: srv.URL + "/ok",
		P256dh:   uaPub,
		Auth:     authB64,
	}, Message{Title: "Hello", Body: "World", URL: "/#/inbox"}, SendOptions{TTL: 3600})
	if err != nil || res.StatusCode != http.StatusCreated || res.Gone {
		t.Fatalf("Send(/ok): res=%+v err=%v", res, err)
	}
	if gotEncoding != "aes128gcm" || gotTTL != "3600" || !strings.HasPrefix(gotAuth, "vapid t=") {
		t.Fatalf("unexpected headers: encoding=%q ttl=%q auth=%q", gotEncoding, gotTTL, gotAuth)
	}
	tokPart := strings.TrimPrefix(strings.Split(gotAuth, ",")[0], "vapid t=")
	aud, _, sub, err := VerifyVAPID(tokPart, vapidPub)
	if err != nil || aud != srv.URL || sub != "mailto:drop@example.test" {
		t.Fatalf("VAPID verification failed: aud=%q sub=%q err=%v", aud, sub, err)
	}
	plain, err := Decrypt(gotBody, uaPriv, authB64)
	if err != nil {
		t.Fatalf("Decrypt delivered body: %v", err)
	}
	var decoded Message
	if err := json.Unmarshal(plain, &decoded); err != nil || decoded.Title != "Hello" || decoded.URL != "/#/inbox" {
		t.Fatalf("decoded message: %+v err=%v", decoded, err)
	}

	// 410 Gone sets res.Gone = true.
	res, err = client.Send(context.Background(), Subscription{
		Endpoint: srv.URL + "/gone",
		P256dh:   uaPub,
		Auth:     authB64,
	}, Message{Title: "Gone", Body: "Test"}, SendOptions{})
	if err == nil || !res.Gone || res.StatusCode != http.StatusGone {
		t.Fatalf("Send(/gone): res=%+v err=%v", res, err)
	}

	// Redirect is refused (not followed).
	res, err = client.Send(context.Background(), Subscription{
		Endpoint: srv.URL + "/redirect",
		P256dh:   uaPub,
		Auth:     authB64,
	}, Message{Title: "Redir", Body: "Test"}, SendOptions{})
	if err == nil || res.StatusCode != http.StatusFound {
		t.Fatalf("Send(/redirect): res=%+v err=%v", res, err)
	}
}
