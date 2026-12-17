package polarx

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestConfigFromEnvDisabledWhenEmpty(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil config, got %+v", cfg)
	}
}

func TestConfigFromEnvSandboxDefaultsAndPacks(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		EnvAccessToken:    "polar_oat_test_secret",
		EnvWebhookSecret:  "whsec_dGVzdHNlY3JldGtleQ==",
		EnvProductID5EUR:  "prod_5",
		EnvProductID15EUR: "prod_15",
		EnvProductID50EUR: "prod_50",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Environment != EnvironmentSandbox {
		t.Fatalf("environment=%q, want sandbox", cfg.Environment)
	}
	if cfg.APIBaseURL != SandboxAPIBaseURL {
		t.Fatalf("baseURL=%q, want %q", cfg.APIBaseURL, SandboxAPIBaseURL)
	}
	if cfg.APIVersion != DefaultAPIVersion {
		t.Fatalf("apiVersion=%q, want %q", cfg.APIVersion, DefaultAPIVersion)
	}
	p, ok := cfg.PackBySlug(Pack15EUR)
	if !ok || p.ProductID != "prod_15" || p.AmountCents != 1500 {
		t.Fatalf("PackBySlug(15eur) = %+v, %v", p, ok)
	}
	p2, ok := cfg.PackByProductID("prod_50")
	if !ok || p2.Slug != Pack50EUR || p2.AmountCents != 5000 {
		t.Fatalf("PackByProductID(prod_50) = %+v, %v", p2, ok)
	}
}

func TestConfigValidationRejectsMismatches(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "sandbox pointing at production API",
			env: map[string]string{
				EnvEnvironment:   EnvironmentSandbox,
				EnvAPIBaseURL:    ProductionAPIBaseURL,
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
				EnvProductID5EUR: "prod_5",
			},
		},
		{
			name: "production pointing at sandbox API",
			env: map[string]string{
				EnvEnvironment:   EnvironmentProduction,
				EnvAPIBaseURL:    SandboxAPIBaseURL,
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
				EnvProductID5EUR: "prod_5",
			},
		},
		{
			name: "missing 5eur product",
			env: map[string]string{
				EnvEnvironment:   EnvironmentSandbox,
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
			},
		},
		{
			name: "duplicate product ids",
			env: map[string]string{
				EnvEnvironment:    EnvironmentSandbox,
				EnvAccessToken:    "polar_oat_1",
				EnvWebhookSecret:  "whsec_dGVzdA==",
				EnvProductID5EUR:  "prod_same",
				EnvProductID15EUR: "prod_same",
			},
		},
		{
			name: "http rejected in production",
			env: map[string]string{
				EnvEnvironment:   EnvironmentProduction,
				EnvAPIBaseURL:    "http://127.0.0.1:9000/v1",
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
				EnvProductID5EUR: "prod_5",
			},
		},
		{
			name: "invalid polar api version format",
			env: map[string]string{
				EnvEnvironment:   EnvironmentSandbox,
				EnvAPIVersion:    "2027-13",
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
				EnvProductID5EUR: "prod_5",
			},
		},
		{
			name: "non-numeric polar api version",
			env: map[string]string{
				EnvEnvironment:   EnvironmentSandbox,
				EnvAPIVersion:    "latest",
				EnvAccessToken:   "polar_oat_1",
				EnvWebhookSecret: "whsec_dGVzdA==",
				EnvProductID5EUR: "prod_5",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ConfigFromEnv(envMap(tc.env)); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestHTTPClientCreateCheckout(t *testing.T) {
	const sentinelToken = "polar_oat_sentinel_never_echo"
	var gotAuth string
	var gotVersion string
	var gotPath string
	var gotPayload map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get(HeaderAPIVersion)
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chk_123","url":"https://sandbox.polar.sh/checkout/chk_123","status":"open"}`))
	}))
	defer srv.Close()

	client := &HTTPClient{BaseURL: srv.URL + "/v1", AccessToken: sentinelToken}
	resp, err := client.CreateCheckout(context.Background(), CheckoutRequest{
		ProductID:          "prod_5",
		ExternalCustomerID: "user12345678901",
		CustomerEmail:      "alice@example.test",
		SuccessURL:         "https://drop.example.test/#/credits?checkout_id={CHECKOUT_ID}",
		Metadata:           map[string]string{"user_id": "user12345678901", "pack": Pack5EUR},
	})
	if err != nil {
		t.Fatalf("CreateCheckout: %v", err)
	}
	if gotAuth != "Bearer "+sentinelToken {
		t.Fatalf("auth header=%q", gotAuth)
	}
	if gotVersion != DefaultAPIVersion {
		t.Fatalf("Polar-Version header=%q, want %q", gotVersion, DefaultAPIVersion)
	}
	if gotPath != "/v1/checkouts/" {
		t.Fatalf("path=%q, want /v1/checkouts/", gotPath)
	}
	if resp.ID != "chk_123" || resp.URL != "https://sandbox.polar.sh/checkout/chk_123" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if gotPayload["external_customer_id"] != "user12345678901" {
		t.Fatalf("external_customer_id=%v", gotPayload["external_customer_id"])
	}
	products, ok := gotPayload["products"].([]any)
	if !ok || len(products) != 1 || products[0] != "prod_5" {
		t.Fatalf("products=%v, want [prod_5]", gotPayload["products"])
	}
}

func TestHTTPClientCreateRefundAndCustomerSession(t *testing.T) {
	const sentinelToken = "polar_oat_refund_portal_sentinel"
	var paths []string
	var versions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sentinelToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paths = append(paths, r.URL.Path)
		versions = append(versions, r.Header.Get(HeaderAPIVersion))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/refunds/":
			_, _ = w.Write([]byte(`{"id":"ref_123","order_id":"ord_1","status":"succeeded","amount":420}`))
		case "/v1/customer-sessions/":
			_, _ = w.Write([]byte(`{"customer_portal_url":"https://sandbox.polar.sh/org/portal?token=polar_cst_abc"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := &HTTPClient{BaseURL: srv.URL + "/v1", AccessToken: sentinelToken}
	ref, err := client.CreateRefund(context.Background(), RefundRequest{
		OrderID: "ord_1",
		Amount:  420,
		Reason:  "customer_request",
	})
	if err != nil || ref.ID != "ref_123" || ref.Amount != 420 {
		t.Fatalf("CreateRefund = %+v, %v", ref, err)
	}
	sess, err := client.CreateCustomerSession(context.Background(), CustomerSessionRequest{
		ExternalCustomerID: "usr123456789012",
		ReturnURL:          "https://drop.example.test/#/credits",
	})
	if err != nil || sess.CustomerPortalURL != "https://sandbox.polar.sh/org/portal?token=polar_cst_abc" {
		t.Fatalf("CreateCustomerSession = %+v, %v", sess, err)
	}
	if len(paths) != 2 || paths[0] != "/v1/refunds/" || paths[1] != "/v1/customer-sessions/" {
		t.Fatalf("paths=%v", paths)
	}
	for i, v := range versions {
		if v != DefaultAPIVersion {
			t.Fatalf("request %d Polar-Version=%q, want %q", i, v, DefaultAPIVersion)
		}
	}
}

func TestHTTPClientListAndGetOrdersPinVersion(t *testing.T) {
	const sentinelToken = "polar_oat_orders_sentinel"
	var versions []string
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sentinelToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paths = append(paths, r.URL.Path)
		versions = append(versions, r.Header.Get(HeaderAPIVersion))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/orders/":
			_, _ = w.Write([]byte(`{"items":[{"id":"ord_1","status":"paid","paid":true}],"pagination":{"total_count":1,"max_page":1}}`))
		case "/v1/orders/ord_1":
			_, _ = w.Write([]byte(`{"id":"ord_1","status":"paid","paid":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg, err := ConfigFromEnv(envMap(map[string]string{
		EnvEnvironment:   EnvironmentSandbox,
		EnvAPIBaseURL:    srv.URL + "/v1",
		EnvAPIVersion:    "2026-10",
		EnvAccessToken:   sentinelToken,
		EnvWebhookSecret: "whsec_dGVzdA==",
		EnvProductID5EUR: "prod_5",
	}))
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	client := NewHTTPClient(cfg)
	list, err := client.ListOrders(context.Background(), ListOrdersRequest{Page: 1, Limit: 25})
	if err != nil || len(list.Items) != 1 || list.Items[0].ID != "ord_1" {
		t.Fatalf("ListOrders = %+v, %v", list, err)
	}
	ord, err := client.GetOrder(context.Background(), "ord_1")
	if err != nil || ord.ID != "ord_1" {
		t.Fatalf("GetOrder = %+v, %v", ord, err)
	}
	if len(paths) != 2 || paths[0] != "/v1/orders/" || paths[1] != "/v1/orders/ord_1" {
		t.Fatalf("paths=%v", paths)
	}
	for i, v := range versions {
		if v != "2026-10" {
			t.Fatalf("request %d Polar-Version=%q, want 2026-10", i, v)
		}
	}
}

func TestHTTPClientErrorNeverLeaksToken(t *testing.T) {
	const sentinelToken = "polar_oat_secret_should_not_appear"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"invalid token"}`))
	}))
	defer srv.Close()

	client := &HTTPClient{BaseURL: srv.URL + "/v1", AccessToken: sentinelToken}
	_, err := client.CreateCheckout(context.Background(), CheckoutRequest{ProductID: "prod_5"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), sentinelToken) {
		t.Fatalf("error leaked access token: %v", err)
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("super-secret-polar-signing-key"))
	now := time.Unix(1765000000, 0)
	body := []byte(`{"type":"order.paid","data":{"id":"ord_1"}}`)

	headers := SignWebhook("msg_1", now, body, secret)
	id, err := VerifyWebhookSignature(body, headers, secret, now.Add(30*time.Second))
	if err != nil || id != "msg_1" {
		t.Fatalf("valid signature failed: id=%q err=%v", id, err)
	}

	// Rotated multi-signature header (invalid first, valid second).
	rotated := headers.Clone()
	rotated.Set(HeaderWebhookSignature, "v1,invalidSig== "+headers.Get(HeaderWebhookSignature))
	if _, err := VerifyWebhookSignature(body, rotated, secret, now); err != nil {
		t.Fatalf("rotated signature failed: %v", err)
	}

	// Legacy literal UTF-8 secret compatibility.
	legacySecret := "polar_whs_legacy_literal_secret"
	signed := "msg_legacy.1765000000." + string(body)
	mac := hmac.New(sha256.New, []byte(legacySecret))
	_, _ = mac.Write([]byte(signed))
	legacyHeaders := http.Header{}
	legacyHeaders.Set(HeaderWebhookID, "msg_legacy")
	legacyHeaders.Set(HeaderWebhookTimestamp, "1765000000")
	legacyHeaders.Set(HeaderWebhookSignature, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	if _, err := VerifyWebhookSignature(body, legacyHeaders, legacySecret, now); err != nil {
		t.Fatalf("legacy signature failed: %v", err)
	}

	// Tampered body must fail.
	if _, err := VerifyWebhookSignature([]byte(`{"type":"order.paid","data":{"id":"ord_2"}}`), headers, secret, now); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("tampered body err=%v, want ErrInvalidSignature", err)
	}

	// Expired timestamp must fail.
	if _, err := VerifyWebhookSignature(body, headers, secret, now.Add(6*time.Minute)); !errors.Is(err, ErrTimestampExpired) {
		t.Fatalf("expired timestamp err=%v, want ErrTimestampExpired", err)
	}

	// Missing headers must fail.
	if _, err := VerifyWebhookSignature(body, http.Header{}, secret, now); !errors.Is(err, ErrMissingHeaders) {
		t.Fatalf("missing headers err=%v, want ErrMissingHeaders", err)
	}
}

func TestOrderDataResolvedUserID(t *testing.T) {
	okOrder := OrderData{
		ID:       "ord_1",
		Customer: &OrderCustomer{ExternalID: "usr123456789012"},
		Metadata: map[string]any{"user_id": "usr123456789012"},
	}
	uid, err := okOrder.ResolvedUserID()
	if err != nil || uid != "usr123456789012" {
		t.Fatalf("ResolvedUserID = %q, %v", uid, err)
	}

	mismatch := OrderData{
		ID:       "ord_2",
		Customer: &OrderCustomer{ExternalID: "usrA"},
		Metadata: map[string]any{"user_id": "usrB"},
	}
	if _, err := mismatch.ResolvedUserID(); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("mismatch err=%v, want ErrInvalidPayload", err)
	}
}
