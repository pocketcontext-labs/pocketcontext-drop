package dropapi

const (
	// BillingCheckoutRoute creates a Polar hosted checkout session for the
	// authenticated customer account.
	BillingCheckoutRoute = "/api/billing/checkout"
	// PolarWebhookRoute receives Standard Webhooks signed events from Polar.
	PolarWebhookRoute = "/api/webhooks/polar"
)

type CreditViewInput struct {
	Account      string `json:"account,omitempty"`
	Before       int64  `json:"before,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Query        string `json:"query,omitempty"`
	OrdersLimit  int    `json:"orders_limit,omitempty"`
	OrdersOffset int    `json:"orders_offset,omitempty"`
}

type CreditAdjustment struct {
	TargetMicrocredits *int64 `json:"target_microcredits,omitempty"`
	Account            string `json:"account"`
	Microcredits       int64  `json:"microcredits"`
}

type CreditSettings struct {
	EuroMicrosPerCredit int64 `db:"euro_micros_per_credit" json:"euro_micros_per_credit"`
	Pack                int64 `db:"pack" json:"pack"`
	Cap                 int64 `db:"cap" json:"cap"`
	Starting            int64 `db:"starting" json:"starting"`
	OverdraftLimit      int64 `db:"overdraft_limit" json:"overdraft_limit"`
	MarkupPPM           int64 `db:"markup_ppm" json:"markup_ppm"`
	EURPerUSDPPM        int64 `db:"eur_per_usd_ppm" json:"eur_per_usd_ppm"`
}

// MeCredits summarizes a customer account's balance, overdraft allowance and
// current running-cost rate for the UI header and banners.
type MeCredits struct {
	Balance             int64 `json:"balance"`
	Available           int64 `json:"available"`
	OverdraftLimit      int64 `json:"overdraft_limit"`
	EuroMicrosPerCredit int64 `json:"euro_micros_per_credit"`
	DailyCost           int64 `json:"daily_cost"`
	AwakeRate           int64 `json:"awake_rate"`
	ActiveRate          int64 `json:"active_rate"`
	Blocked             bool  `json:"blocked,omitempty"`
}

type CreditAccountListInput struct {
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Query  string `json:"query,omitempty"`
	Sort   string `json:"sort,omitempty"`
	Status string `json:"status,omitempty"`
}

// BillingWithdrawInput exercises the statutory 14-day EU/German withdrawal
// right (§ 355, § 356a BGB) for unused credits of a Polar order. No reason is
// required.
type BillingWithdrawInput struct {
	OrderID string `json:"order_id"`
	Confirm bool   `json:"confirm"`
}
