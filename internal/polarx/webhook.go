package polarx

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	HeaderWebhookID        = "webhook-id"
	HeaderWebhookTimestamp = "webhook-timestamp"
	HeaderWebhookSignature = "webhook-signature"

	DefaultWebhookTolerance = 5 * time.Minute

	EventOrderPaid     = "order.paid"
	EventOrderRefunded = "order.refunded"
)

var (
	ErrMissingHeaders   = errors.New("missing standard webhook headers")
	ErrInvalidTimestamp = errors.New("invalid webhook timestamp")
	ErrTimestampExpired = errors.New("webhook timestamp outside tolerance")
	ErrInvalidSignature = errors.New("invalid webhook signature")
	ErrInvalidPayload   = errors.New("invalid webhook payload")
)

// WebhookEvent is the outer envelope of a Polar webhook delivery.
type WebhookEvent struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

// OrderCustomer is the nested customer object in Polar order webhook payloads.
type OrderCustomer struct {
	ID         string `json:"id"`
	ExternalID string `json:"external_id"`
	Email      string `json:"email"`
}

// OrderData is the order payload inside order.paid and order.refunded events.
// Monetary values are integer smallest currency units (EUR cents).
type OrderData struct {
	ID                 string         `json:"id"`
	CheckoutID         string         `json:"checkout_id"`
	Status             string         `json:"status"`
	Paid               bool           `json:"paid"`
	Currency           string         `json:"currency"`
	SubtotalAmount     int64          `json:"subtotal_amount"`
	DiscountAmount     int64          `json:"discount_amount"`
	NetAmount          int64          `json:"net_amount"`
	TaxAmount          int64          `json:"tax_amount"`
	TotalAmount        int64          `json:"total_amount"`
	RefundedAmount     int64          `json:"refunded_amount"`
	RefundedTaxAmount  int64          `json:"refunded_tax_amount"`
	ProductID          string         `json:"product_id"`
	CustomerID         string         `json:"customer_id"`
	ExternalCustomerID string         `json:"external_customer_id"`
	Customer           *OrderCustomer `json:"customer"`
	Metadata           map[string]any `json:"metadata"`
}

// ResolvedUserID extracts Drop's internal user_id from the order's external
// customer ID and/or metadata. If multiple fields are populated and disagree,
// it returns an error.
func (o OrderData) ResolvedUserID() (string, error) {
	candidates := make([]string, 0, 3)
	if o.Customer != nil {
		if id := strings.TrimSpace(o.Customer.ExternalID); id != "" {
			candidates = append(candidates, id)
		}
	}
	if id := strings.TrimSpace(o.ExternalCustomerID); id != "" {
		candidates = append(candidates, id)
	}
	if o.Metadata != nil {
		if raw, ok := o.Metadata["user_id"]; ok && raw != nil {
			s, ok := raw.(string)
			if !ok {
				return "", fmt.Errorf("%w: metadata.user_id must be a string", ErrInvalidPayload)
			}
			if id := strings.TrimSpace(s); id != "" {
				candidates = append(candidates, id)
			}
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("%w: missing user_id / external_customer_id", ErrInvalidPayload)
	}
	first := candidates[0]
	for _, c := range candidates[1:] {
		if c != first {
			return "", fmt.Errorf("%w: conflicting user identifiers on order", ErrInvalidPayload)
		}
	}
	return first, nil
}

// VerifyWebhookSignature validates a Polar webhook request according to the
// Standard Webhooks specification (HMAC-SHA256 over "<id>.<timestamp>.<body>").
// It returns the verified webhook-id on success.
func VerifyWebhookSignature(rawBody []byte, headers http.Header, secret string, now time.Time) (string, error) {
	if secret == "" {
		return "", ErrInvalidSignature
	}
	webhookID := strings.TrimSpace(headers.Get(HeaderWebhookID))
	timestampStr := strings.TrimSpace(headers.Get(HeaderWebhookTimestamp))
	sigHeader := strings.TrimSpace(headers.Get(HeaderWebhookSignature))
	if webhookID == "" || timestampStr == "" || sigHeader == "" {
		return "", ErrMissingHeaders
	}
	ts, err := strconv.ParseInt(timestampStr, 10, 64)
	if err != nil {
		return "", ErrInvalidTimestamp
	}
	delta := now.Unix() - ts
	if delta < 0 {
		delta = -delta
	}
	if time.Duration(delta)*time.Second > DefaultWebhookTolerance {
		return "", ErrTimestampExpired
	}

	keys := candidateWebhookKeys(secret)
	if len(keys) == 0 {
		return "", ErrInvalidSignature
	}

	signed := make([]byte, 0, len(webhookID)+1+len(timestampStr)+1+len(rawBody))
	signed = append(signed, webhookID...)
	signed = append(signed, '.')
	signed = append(signed, timestampStr...)
	signed = append(signed, '.')
	signed = append(signed, rawBody...)

	expected := make([][]byte, 0, len(keys))
	for _, k := range keys {
		mac := hmac.New(sha256.New, k)
		_, _ = mac.Write(signed)
		expected = append(expected, []byte(base64.StdEncoding.EncodeToString(mac.Sum(nil))))
	}

	for _, part := range strings.Fields(sigHeader) {
		version, sig, ok := strings.Cut(part, ",")
		if !ok || version != "v1" || sig == "" {
			continue
		}
		got := []byte(sig)
		for _, want := range expected {
			if hmac.Equal(got, want) {
				return webhookID, nil
			}
		}
	}
	return "", ErrInvalidSignature
}

// SignWebhook creates Standard Webhooks headers signed with secret (for tests).
func SignWebhook(webhookID string, ts time.Time, rawBody []byte, secret string) http.Header {
	timestampStr := strconv.FormatInt(ts.Unix(), 10)
	key := primaryWebhookKey(secret)
	signed := make([]byte, 0, len(webhookID)+1+len(timestampStr)+1+len(rawBody))
	signed = append(signed, webhookID...)
	signed = append(signed, '.')
	signed = append(signed, timestampStr...)
	signed = append(signed, '.')
	signed = append(signed, rawBody...)

	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(signed)
	sig := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))

	h := http.Header{}
	h.Set(HeaderWebhookID, webhookID)
	h.Set(HeaderWebhookTimestamp, timestampStr)
	h.Set(HeaderWebhookSignature, sig)
	return h
}

// candidateWebhookKeys returns the Standard Webhooks decoded key (after
// stripping whsec_ / polar_whs_) as well as the literal UTF-8 secret bytes for
// compatibility with Polar's legacy webhook secret format.
func candidateWebhookKeys(secret string) [][]byte {
	keys := make([][]byte, 0, 2)
	if decoded, ok := decodeStandardWebhookKey(secret); ok {
		keys = append(keys, decoded)
	}
	raw := []byte(secret)
	if len(raw) > 0 && (len(keys) == 0 || !hmac.Equal(keys[0], raw)) {
		keys = append(keys, raw)
	}
	return keys
}

func primaryWebhookKey(secret string) []byte {
	if decoded, ok := decodeStandardWebhookKey(secret); ok {
		return decoded
	}
	return []byte(secret)
}

func decodeStandardWebhookKey(secret string) ([]byte, bool) {
	trimmed := secret
	switch {
	case strings.HasPrefix(secret, "whsec_"):
		trimmed = strings.TrimPrefix(secret, "whsec_")
	case strings.HasPrefix(secret, "polar_whs_"):
		trimmed = strings.TrimPrefix(secret, "polar_whs_")
	default:
		return nil, false
	}
	if trimmed == "" {
		return nil, false
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) > 0 {
		return decoded, true
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil && len(decoded) > 0 {
		return decoded, true
	}
	return nil, false
}

// ParseWebhookEvent parses the outer Polar webhook envelope.
func ParseWebhookEvent(rawBody []byte) (WebhookEvent, error) {
	var ev WebhookEvent
	if err := json.Unmarshal(rawBody, &ev); err != nil {
		return WebhookEvent{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	if strings.TrimSpace(ev.Type) == "" {
		return WebhookEvent{}, fmt.Errorf("%w: missing event type", ErrInvalidPayload)
	}
	return ev, nil
}

// ParseOrderData decodes the data field of an order.* webhook event.
func ParseOrderData(ev WebhookEvent) (OrderData, error) {
	var order OrderData
	if len(ev.Data) == 0 {
		return OrderData{}, fmt.Errorf("%w: missing order data", ErrInvalidPayload)
	}
	if err := json.Unmarshal(ev.Data, &order); err != nil {
		return OrderData{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	if strings.TrimSpace(order.ID) == "" {
		return OrderData{}, fmt.Errorf("%w: missing order id", ErrInvalidPayload)
	}
	return order, nil
}
