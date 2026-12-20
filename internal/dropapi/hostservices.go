package dropapi

import "regexp"

var errorTokenPattern = regexp.MustCompile(`^[A-Za-z0-9:_-]{0,96}$`)

// Host services (docs/agent.md "Host services"): the node's S3 proxy for
// guests that hold no AWS credential. The desired document carries each
// app's limits; the agent's report carries the proxy's usage counters of the
// app's current deployment.

// HostLimits bound one app's S3 traffic through the node's proxy. Zero
// StoredBytesQuota or MonthlyBytesOut means no limit; zero RPS, Burst or
// MaxObjectBytes means the node's default (20 req/s, burst 200, 100 MiB).
type HostLimits struct {
	RPS              int   `json:"rps"`
	Burst            int   `json:"burst"`
	MaxObjectBytes   int64 `json:"maxObjectBytes"`
	StoredBytesQuota int64 `json:"storedBytesQuota"`
	MonthlyBytesOut  int64 `json:"monthlyBytesOut"`
}

// Bounds of HostLimits.
const (
	MaxHostRPS         = 1000
	MaxHostBurst       = 10000
	MinHostObjectBytes = 1 << 20
	MaxHostObjectBytes = 5 << 30
	MaxHostBytes       = 1 << 50
)

// Valid reports whether every limit is zero or within its bounds.
func (l *HostLimits) Valid() bool {
	if l == nil {
		return true
	}
	return l.RPS >= 0 && l.RPS <= MaxHostRPS && l.Burst >= 0 && l.Burst <= MaxHostBurst &&
		(l.MaxObjectBytes == 0 || (l.MaxObjectBytes >= MinHostObjectBytes && l.MaxObjectBytes <= MaxHostObjectBytes)) &&
		l.StoredBytesQuota >= 0 && l.StoredBytesQuota <= MaxHostBytes && l.MonthlyBytesOut >= 0 && l.MonthlyBytesOut <= MaxHostBytes
}

// HostUsage is the proxy's monotonic counters of one deployment. Seq goes up
// by one with every change the node persisted; the server takes a report
// only when Seq is above the one it stored for the deployment, and adds the
// difference to the app's running total.
type HostUsage struct {
	DeploymentID string        `json:"deploymentId"`
	Seq          int64         `json:"seq"`
	Counters     UsageCounters `json:"counters"`
}

// UsageCounters are the proxy's counters: requests by class and payload
// bytes in (from the guest) and out (to the guest), plus upstream S3/STS error
// telemetry (metadata only, never keys or messages).
type UsageCounters struct {
	ReadRequests      int64  `json:"readRequests"`
	WriteRequests     int64  `json:"writeRequests"`
	ListRequests      int64  `json:"listRequests"`
	DeleteRequests    int64  `json:"deleteRequests"`
	RejectedRequests  int64  `json:"rejectedRequests"`
	BytesIn           int64  `json:"bytesIn"`
	BytesOut          int64  `json:"bytesOut"`
	BudgetRefusals    int64  `json:"budgetRefusals,omitempty"`
	Upstream4xx       int64  `json:"upstream4xx,omitempty"`
	Upstream5xx       int64  `json:"upstream5xx,omitempty"`
	UpstreamTransport int64  `json:"upstreamTransport,omitempty"`
	STSErrors         int64  `json:"stsErrors,omitempty"`
	LastUpstreamError string `json:"lastUpstreamError,omitempty"`
}

// MaxUsageCounter bounds each counter.
const MaxUsageCounter = 1 << 62

// Valid reports whether every counter is within bounds.
func (c UsageCounters) Valid() bool {
	if !errorTokenPattern.MatchString(c.LastUpstreamError) {
		return false
	}
	for _, v := range c.values() {
		if v < 0 || v > MaxUsageCounter {
			return false
		}
	}
	return true
}

func (c UsageCounters) values() []int64 {
	return []int64{
		c.ReadRequests, c.WriteRequests, c.ListRequests, c.DeleteRequests,
		c.RejectedRequests, c.BytesIn, c.BytesOut, c.BudgetRefusals,
		c.Upstream4xx, c.Upstream5xx, c.UpstreamTransport, c.STSErrors,
	}
}

// Minus returns c - prev, or ok false when any counter went down.
func (c UsageCounters) Minus(prev UsageCounters) (UsageCounters, bool) {
	d := UsageCounters{
		ReadRequests:      c.ReadRequests - prev.ReadRequests,
		WriteRequests:     c.WriteRequests - prev.WriteRequests,
		ListRequests:      c.ListRequests - prev.ListRequests,
		DeleteRequests:    c.DeleteRequests - prev.DeleteRequests,
		RejectedRequests:  c.RejectedRequests - prev.RejectedRequests,
		BytesIn:           c.BytesIn - prev.BytesIn,
		BytesOut:          c.BytesOut - prev.BytesOut,
		BudgetRefusals:    c.BudgetRefusals - prev.BudgetRefusals,
		Upstream4xx:       c.Upstream4xx - prev.Upstream4xx,
		Upstream5xx:       c.Upstream5xx - prev.Upstream5xx,
		UpstreamTransport: c.UpstreamTransport - prev.UpstreamTransport,
		STSErrors:         c.STSErrors - prev.STSErrors,
	}
	for _, v := range d.values() {
		if v < 0 {
			return UsageCounters{}, false
		}
	}
	if d.Upstream4xx > 0 || d.Upstream5xx > 0 || d.UpstreamTransport > 0 || d.STSErrors > 0 {
		d.LastUpstreamError = c.LastUpstreamError
	}
	return d, true
}

// Plus returns c + d (each capped at MaxUsageCounter).
func (c UsageCounters) Plus(d UsageCounters) UsageCounters {
	add := func(a, b int64) int64 { return min(a+b, MaxUsageCounter) }
	lastErr := c.LastUpstreamError
	if d.LastUpstreamError != "" {
		lastErr = d.LastUpstreamError
	}
	return UsageCounters{
		ReadRequests:      add(c.ReadRequests, d.ReadRequests),
		WriteRequests:     add(c.WriteRequests, d.WriteRequests),
		ListRequests:      add(c.ListRequests, d.ListRequests),
		DeleteRequests:    add(c.DeleteRequests, d.DeleteRequests),
		RejectedRequests:  add(c.RejectedRequests, d.RejectedRequests),
		BytesIn:           add(c.BytesIn, d.BytesIn),
		BytesOut:          add(c.BytesOut, d.BytesOut),
		BudgetRefusals:    add(c.BudgetRefusals, d.BudgetRefusals),
		Upstream4xx:       add(c.Upstream4xx, d.Upstream4xx),
		Upstream5xx:       add(c.Upstream5xx, d.Upstream5xx),
		UpstreamTransport: add(c.UpstreamTransport, d.UpstreamTransport),
		STSErrors:         add(c.STSErrors, d.STSErrors),
		LastUpstreamError: lastErr,
	}
}

// HostServicesReport carries node-wide host-services health and monotonic
// delivery counters (guest sign-in SMTP and wake ring forwarding). Never holds
// email addresses, OTP codes, or credentials.
type HostServicesReport struct {
	SocketOK       bool   `json:"socketOk"`
	Seq            int64  `json:"seq,omitempty"`
	MailAccepted   int64  `json:"mailAccepted,omitempty"`
	MailFailed     int64  `json:"mailFailed,omitempty"`
	MailThrottled  int64  `json:"mailThrottled,omitempty"`
	LastMailError  string `json:"lastMailError,omitempty"`
	WakeRingFailed int64  `json:"wakeRingFailed,omitempty"`
}

// Valid reports whether every host-services field is within bounds.
func (h *HostServicesReport) Valid() bool {
	if h == nil {
		return true
	}
	if !errorTokenPattern.MatchString(h.LastMailError) {
		return false
	}
	for _, v := range []int64{h.Seq, h.MailAccepted, h.MailFailed, h.MailThrottled, h.WakeRingFailed} {
		if v < 0 || v > MaxUsageCounter {
			return false
		}
	}
	return true
}
