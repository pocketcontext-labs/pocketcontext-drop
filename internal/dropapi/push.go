package dropapi

const (
	PushTopicIncidents          = "incidents"
	PushTopicInbox              = "inbox"
	PushTopicDoorbell           = "doorbell"
	PushTopicSupport            = "support"
	MaxPushSubscriptionsPerUser = 20
	CodePushLimitReached        = "push_limit_reached"
	CodePushUnavailable         = "push_unavailable"
)

// PushSubscriptionView is the read-safe summary of one registered browser push
// subscription. It never includes raw endpoint URLs, p256dh, or auth keys.
type PushSubscriptionView struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	EndpointHost string   `json:"endpoint_host"`
	Topics       []string `json:"topics"`
	Created      string   `json:"created"`
	Updated      string   `json:"updated"`
	LastOKAt     string   `json:"last_ok_at,omitempty"`
	LastError    string   `json:"last_error,omitempty"`
	FailCount    int      `json:"fail_count"`
}

// PushStatusResult is the answer of push.status (and drop_read what=push).
type PushStatusResult struct {
	Enabled         bool                   `json:"enabled"`
	PublicKey       string                 `json:"public_key,omitempty"`
	AvailableTopics []string               `json:"available_topics"`
	Subscriptions   []PushSubscriptionView `json:"subscriptions"`
}

// PushSubscribeInput registers a browser push subscription (endpoint + p256dh +
// auth) or updates topics/label on an existing subscription by id.
type PushSubscribeInput struct {
	ID       string   `json:"id,omitempty"`
	Endpoint string   `json:"endpoint,omitempty"`
	P256dh   string   `json:"p256dh,omitempty"`
	Auth     string   `json:"auth,omitempty"`
	Label    string   `json:"label,omitempty"`
	Topics   []string `json:"topics,omitempty"`
}

// PushSubscribeResult is the answer of push.subscribe.
type PushSubscribeResult struct {
	Subscription PushSubscriptionView `json:"subscription"`
	Created      bool                 `json:"created"`
}

// PushUnsubscribeInput deletes one push subscription owned by the caller, by id
// or by its endpoint URL.
type PushUnsubscribeInput struct {
	ID       string `json:"id,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
}

// PushUnsubscribeResult is the answer of push.unsubscribe.
type PushUnsubscribeResult struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

// PushTestInput triggers a test Web Push notification to one subscription (id)
// or all of the caller's subscriptions.
type PushTestInput struct {
	ID string `json:"id,omitempty"`
}

// PushDeliveryOutcome reports the delivery outcome for one device subscription.
type PushDeliveryOutcome struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	EndpointHost string `json:"endpoint_host"`
	OK           bool   `json:"ok"`
	StatusCode   int    `json:"status_code,omitempty"`
	Removed      bool   `json:"removed,omitempty"`
	Error        string `json:"error,omitempty"`
}

// PushTestResult is the answer of push.test.
type PushTestResult struct {
	Sent     int                   `json:"sent"`
	Failed   int                   `json:"failed"`
	Removed  int                   `json:"removed"`
	Outcomes []PushDeliveryOutcome `json:"outcomes"`
}
