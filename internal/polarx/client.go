package polarx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxAPIResponseBytes = 1 << 20

// CheckoutRequest describes a Polar hosted checkout session creation request.
type CheckoutRequest struct {
	ProductID          string
	ExternalCustomerID string
	CustomerEmail      string
	SuccessURL         string
	Metadata           map[string]string
}

// CheckoutResponse is the subset of Polar's Checkout object Drop needs.
type CheckoutResponse struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Status string `json:"status"`
}

// RefundRequest requests a full or partial refund for a Polar order via
// POST /v1/refunds/. Amount is in smallest currency units (EUR cents),
// excluding tax.
type RefundRequest struct {
	OrderID        string            `json:"order_id"`
	Amount         int64             `json:"amount"`
	Reason         string            `json:"reason"`
	RevokeBenefits bool              `json:"revoke_benefits"`
	Comment        string            `json:"comment,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// RefundResponse is the subset of Polar's Refund object Drop needs.
type RefundResponse struct {
	ID      string `json:"id"`
	OrderID string `json:"order_id"`
	Status  string `json:"status"`
	Amount  int64  `json:"amount"`
}

// CustomerSessionRequest asks Polar for a pre-authenticated Customer Portal
// session URL via POST /v1/customer-sessions/.
type CustomerSessionRequest struct {
	ExternalCustomerID string `json:"external_customer_id"`
	ReturnURL          string `json:"return_url,omitempty"`
}

// CustomerSessionResponse contains the short-lived Customer Portal URL.
// Never log or store CustomerPortalURL (it carries a customer session token).
type CustomerSessionResponse struct {
	CustomerPortalURL string `json:"customer_portal_url"`
}

// Client talks to Polar's REST API (or an in-memory fake in tests).
type Client interface {
	CreateCheckout(ctx context.Context, req CheckoutRequest) (CheckoutResponse, error)
	CreateRefund(ctx context.Context, req RefundRequest) (RefundResponse, error)
	CreateCustomerSession(ctx context.Context, req CustomerSessionRequest) (CustomerSessionResponse, error)
}

// HTTPClient calls Polar's REST API directly over net/http.
type HTTPClient struct {
	BaseURL     string
	AccessToken string
	HTTP        *http.Client
}

// NewHTTPClient creates an HTTPClient from a validated Config.
func NewHTTPClient(cfg *Config) *HTTPClient {
	return &HTTPClient{
		BaseURL:     strings.TrimRight(cfg.APIBaseURL, "/"),
		AccessToken: cfg.AccessToken,
		HTTP:        &http.Client{Timeout: 15 * time.Second},
	}
}

type polarCheckoutPayload struct {
	Products           []string          `json:"products"`
	ExternalCustomerID string            `json:"external_customer_id,omitempty"`
	CustomerEmail      string            `json:"customer_email,omitempty"`
	SuccessURL         string            `json:"success_url,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
}

// CreateCheckout calls POST <BaseURL>/checkouts/ to mint a Polar checkout session.
func (c *HTTPClient) CreateCheckout(ctx context.Context, req CheckoutRequest) (CheckoutResponse, error) {
	if c == nil || c.BaseURL == "" || c.AccessToken == "" {
		return CheckoutResponse{}, errors.New("polar client is not configured")
	}
	if req.ProductID == "" {
		return CheckoutResponse{}, errors.New("polar checkout requires a product id")
	}
	payload := polarCheckoutPayload{
		Products:           []string{req.ProductID},
		ExternalCustomerID: req.ExternalCustomerID,
		CustomerEmail:      req.CustomerEmail,
		SuccessURL:         req.SuccessURL,
		Metadata:           req.Metadata,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return CheckoutResponse{}, fmt.Errorf("encode polar checkout request: %w", err)
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/checkouts/"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return CheckoutResponse{}, fmt.Errorf("build polar checkout request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.AccessToken)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "pocketcontext-drop")

	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return CheckoutResponse{}, fmt.Errorf("polar checkout request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		return CheckoutResponse{}, fmt.Errorf("read polar checkout response: %w", err)
	}
	if len(raw) > maxAPIResponseBytes {
		return CheckoutResponse{}, errors.New("polar checkout response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CheckoutResponse{}, fmt.Errorf("polar checkout returned HTTP %d", resp.StatusCode)
	}
	var out CheckoutResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return CheckoutResponse{}, fmt.Errorf("decode polar checkout response: %w", err)
	}
	if out.ID == "" || out.URL == "" {
		return CheckoutResponse{}, errors.New("polar checkout response missing id or url")
	}
	if !validPolarRedirectURL(out.URL) {
		return CheckoutResponse{}, errors.New("polar checkout response returned invalid url")
	}
	return out, nil
}

// CreateRefund calls POST <BaseURL>/refunds/ to issue a full or partial refund.

// APIError reports an HTTP status error returned by Polar's API.
type APIError struct {
	Label      string
	StatusCode int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("polar %s returned HTTP %d", e.Label, e.StatusCode)
}

func validPolarRedirectURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" {
		h := u.Hostname()
		return h == "127.0.0.1" || h == "::1" || h == "localhost"
	}
	return false
}
func (c *HTTPClient) CreateRefund(ctx context.Context, req RefundRequest) (RefundResponse, error) {
	if c == nil || c.BaseURL == "" || c.AccessToken == "" {
		return RefundResponse{}, errors.New("polar client is not configured")
	}
	if req.OrderID == "" || req.Amount <= 0 {
		return RefundResponse{}, errors.New("polar refund requires order_id and positive amount")
	}
	if req.Reason == "" {
		req.Reason = "customer_request"
	}
	raw, err := c.postJSON(ctx, "/refunds/", req, "refund")
	if err != nil {
		return RefundResponse{}, err
	}
	var out RefundResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return RefundResponse{}, fmt.Errorf("decode polar refund response: %w", err)
	}
	if out.ID == "" {
		return RefundResponse{}, errors.New("polar refund response missing id")
	}
	return out, nil
}

// CreateCustomerSession calls POST <BaseURL>/customer-sessions/ to mint a
// short-lived authenticated Customer Portal URL for viewing invoices/orders.
func (c *HTTPClient) CreateCustomerSession(ctx context.Context, req CustomerSessionRequest) (CustomerSessionResponse, error) {
	if c == nil || c.BaseURL == "" || c.AccessToken == "" {
		return CustomerSessionResponse{}, errors.New("polar client is not configured")
	}
	if req.ExternalCustomerID == "" {
		return CustomerSessionResponse{}, errors.New("polar customer session requires external_customer_id")
	}
	raw, err := c.postJSON(ctx, "/customer-sessions/", req, "customer session")
	if err != nil {
		return CustomerSessionResponse{}, err
	}
	var out CustomerSessionResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return CustomerSessionResponse{}, fmt.Errorf("decode polar customer session response: %w", err)
	}
	if !validPolarRedirectURL(out.CustomerPortalURL) {
		return CustomerSessionResponse{}, errors.New("polar customer session response returned invalid url")
	}
	return out, nil
}

func (c *HTTPClient) postJSON(ctx context.Context, path string, payload any, label string) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode polar %s request: %w", label, err)
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build polar %s request: %w", label, err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.AccessToken)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "pocketcontext-drop")

	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("polar %s request failed: %w", label, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read polar %s response: %w", label, err)
	}
	if len(raw) > maxAPIResponseBytes {
		return nil, fmt.Errorf("polar %s response too large", label)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Label: label, StatusCode: resp.StatusCode}
	}
	return raw, nil
}

// FakeClient is an in-memory Client for offline tests.
type FakeClient struct {
	mu             sync.Mutex
	seq            int
	Requests       []CheckoutRequest
	RefundRequests []RefundRequest
	PortalRequests []CustomerSessionRequest
	Err            error
	RefundErr      error
	PortalErr      error
	Hook           func(CheckoutRequest) (CheckoutResponse, error)
	RefundHook     func(RefundRequest) (RefundResponse, error)
	PortalHook     func(CustomerSessionRequest) (CustomerSessionResponse, error)
}

func NewFakeClient() *FakeClient {
	return &FakeClient{}
}

func (f *FakeClient) CreateCheckout(_ context.Context, req CheckoutRequest) (CheckoutResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := req
	if req.Metadata != nil {
		copied.Metadata = make(map[string]string, len(req.Metadata))
		for k, v := range req.Metadata {
			copied.Metadata[k] = v
		}
	}
	f.Requests = append(f.Requests, copied)
	if f.Err != nil {
		return CheckoutResponse{}, f.Err
	}
	if f.Hook != nil {
		return f.Hook(copied)
	}
	f.seq++
	id := fmt.Sprintf("chk_test_%d", f.seq)
	return CheckoutResponse{
		ID:     id,
		URL:    "https://sandbox.polar.sh/checkout/" + id,
		Status: "open",
	}, nil
}

func (f *FakeClient) CreateRefund(_ context.Context, req RefundRequest) (RefundResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := req
	if req.Metadata != nil {
		copied.Metadata = make(map[string]string, len(req.Metadata))
		for k, v := range req.Metadata {
			copied.Metadata[k] = v
		}
	}
	f.RefundRequests = append(f.RefundRequests, copied)
	if f.RefundErr != nil {
		return RefundResponse{}, f.RefundErr
	}
	if f.RefundHook != nil {
		return f.RefundHook(copied)
	}
	f.seq++
	return RefundResponse{
		ID:      fmt.Sprintf("ref_test_%d", f.seq),
		OrderID: req.OrderID,
		Status:  "succeeded",
		Amount:  req.Amount,
	}, nil
}

func (f *FakeClient) CreateCustomerSession(_ context.Context, req CustomerSessionRequest) (CustomerSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.PortalRequests = append(f.PortalRequests, req)
	if f.PortalErr != nil {
		return CustomerSessionResponse{}, f.PortalErr
	}
	if f.PortalHook != nil {
		return f.PortalHook(req)
	}
	f.seq++
	return CustomerSessionResponse{
		CustomerPortalURL: fmt.Sprintf("https://sandbox.polar.sh/portal?token=polar_cst_test_%d", f.seq),
	}, nil
}
