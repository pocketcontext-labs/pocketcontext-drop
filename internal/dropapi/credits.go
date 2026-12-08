package dropapi

const (
	// PolarWebhookRoute receives Standard Webhooks signed events from Polar.
	PolarWebhookRoute = "/api/drop/webhooks/polar"
)

type BillingCheckoutInput struct {
	Pack       string `json:"pack"`
	SuccessURL string `json:"success_url,omitempty"`
}

type CreditViewInput struct {
	Account      string `json:"account,omitempty"`
	Before       int64  `json:"before,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Search       string `json:"search,omitempty"`
	OrdersLimit  int    `json:"orders_limit,omitempty"`
	OrdersOffset int    `json:"orders_offset,omitempty"`
}

type CreditAdjustment struct {
	TargetMicrocredits *int64 `json:"target_microcredits,omitempty"`
	Account            string `json:"account"`
	Microcredits       int64  `json:"microcredits"`
}

type CreditSettings struct {
	EuroMicrosPerCredit              int64 `db:"euro_micros_per_credit" json:"euro_micros_per_credit"`
	Pack                             int64 `db:"pack" json:"pack"`
	Cap                              int64 `db:"cap" json:"cap"`
	Starting                         int64 `db:"starting" json:"starting"`
	OverdraftLimit                   int64 `db:"overdraft_limit" json:"overdraft_limit"`
	MarkupPPM                        int64 `db:"markup_ppm" json:"markup_ppm"`
	EURPerUSDPPM                     int64 `db:"eur_per_usd_ppm" json:"eur_per_usd_ppm"`
	DefaultUnfundedAppLimit          int   `db:"default_unfunded_app_limit" json:"default_unfunded_app_limit"`
	DefaultFundedAppLimit            int   `db:"default_funded_app_limit" json:"default_funded_app_limit"`
	CustomDomainMonthlyEuroCents     int64 `db:"custom_domain_monthly_euro_cents" json:"custom_domain_monthly_euro_cents"`
	CustomDomainProviderCostEuroCents int64 `db:"custom_domain_provider_cost_euro_cents" json:"custom_domain_provider_cost_euro_cents"`
}

// CreditConfigureInput updates one or more credit settings. Omitted fields keep
// their current values so admins can adjust overdraft_limit or default app
// limits alone via API or MCP.
type CreditConfigureInput struct {
	EuroMicrosPerCredit              *int64 `json:"euro_micros_per_credit,omitempty"`
	Pack                             *int64 `json:"pack,omitempty"`
	Cap                              *int64 `json:"cap,omitempty"`
	Starting                         *int64 `json:"starting,omitempty"`
	OverdraftLimit                   *int64 `json:"overdraft_limit,omitempty"`
	MarkupPPM                        *int64 `json:"markup_ppm,omitempty"`
	EURPerUSDPPM                     *int64 `json:"eur_per_usd_ppm,omitempty"`
	DefaultUnfundedAppLimit          *int   `json:"default_unfunded_app_limit,omitempty"`
	DefaultFundedAppLimit            *int   `json:"default_funded_app_limit,omitempty"`
	CustomDomainMonthlyEuroCents     *int64 `json:"custom_domain_monthly_euro_cents,omitempty"`
	CustomDomainProviderCostEuroCents *int64 `json:"custom_domain_provider_cost_euro_cents,omitempty"`
}

// MeCredits summarizes a customer account's balance, overdraft allowance,
// personal app limits and current running-cost rate for the UI header and banners.
type MeCredits struct {
	Balance             int64 `json:"balance"`
	Available           int64 `json:"available"`
	OverdraftLimit      int64 `json:"overdraft_limit"`
	EuroMicrosPerCredit int64 `json:"euro_micros_per_credit"`
	DailyCost           int64 `json:"daily_cost"`
	AwakeRate           int64 `json:"awake_rate"`
	ActiveRate          int64 `json:"active_rate"`
	Blocked             bool   `json:"blocked,omitempty"`
	AppsCount           int    `json:"apps_count"`
	AppLimit            int    `json:"app_limit"`
	UnfundedAppLimit    int    `json:"unfunded_app_limit"`
	FundedAppLimit      int    `json:"funded_app_limit"`
	AppLimitReached     bool   `json:"app_limit_reached,omitempty"`
	AppLimitMessage     string `json:"app_limit_message,omitempty"`
	AppLimitNextStep    string `json:"app_limit_next_step,omitempty"`
	MinTopUpLabel       string `json:"min_top_up_label,omitempty"`
}

type CreditAccountListInput struct {
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Search string `json:"search,omitempty"`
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

// BillingReconcilePolarInput asks Drop to query Polar's REST API and apply any
// paid or refunded orders whose webhooks were missed.
type BillingReconcilePolarInput struct {
	OrderID string `json:"order_id,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// PolarReconcileItem describes the outcome for one Polar order inspected by
// billing.reconcile_polar.
type PolarReconcileItem struct {
	OrderID       string `json:"order_id"`
	Owner         string `json:"owner,omitempty"`
	Status        string `json:"status"`
	AmountCents   int64  `json:"amount_cents,omitempty"`
	RefundedCents int64  `json:"refunded_cents,omitempty"`
	Microcredits  int64  `json:"microcredits,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// PolarReconcileResult summarizes one billing.reconcile_polar run.
type PolarReconcileResult struct {
	Environment string               `json:"environment"`
	Scanned     int                  `json:"scanned"`
	Credited    int                  `json:"credited"`
	Refunded    int                  `json:"refunded"`
	Duplicates  int                  `json:"duplicates"`
	Skipped     int                  `json:"skipped"`
	Errors      int                  `json:"errors"`
	Orders      []PolarReconcileItem `json:"orders"`
}
