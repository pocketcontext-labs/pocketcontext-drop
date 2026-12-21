package dropserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"golang.org/x/time/rate"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/polarx"
)

const (
	maxPolarWebhookBytes       = 1 << 20
	statutoryWithdrawalSeconds = 14 * 86400
	polarReconcileStartupDelay = 15 * time.Second
	polarReconcileEvery        = 10 * time.Minute
	polarReconcileBatchLimit   = 25
)

func init() {
	register("billing.checkout", billingCheckout)
	register("billing.withdraw", billingWithdraw)
	register("billing.portal", billingPortal)
	register("billing.reconcile_polar", billingReconcilePolar)
}

func registerBillingRoutes(e *core.ServeEvent) {
	webhookLimiter := newClientLimiter(rate.Every(100*time.Millisecond), 60)
	e.Router.POST(dropapi.PolarWebhookRoute, func(re *core.RequestEvent) error {
		return handlePolarWebhook(re, webhookLimiter)
	})
}

func billingCheckout(c *Ctx, in *dropapi.BillingCheckoutInput) (any, error) {
	if hostedAdmin(c.App, c.Auth) {
		return nil, Forbidden("Administrator accounts do not hold customer credit wallets.")
	}
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Polar checkout is disabled in metered Enterprise mode.")
	}
	if isEnterpriseDemoEnabled(c.App) {
		return nil, Conflict("enterprise_demo_mode", "Polar checkout is disabled in Enterprise Demo mode.")
	}
	svc := servicesOf(c.App)
	if svc.Polar == nil || svc.polarClient() == nil {
		return nil, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Polar billing is not configured on this server.",
		}
	}

	slug := strings.ToLower(strings.TrimSpace(in.Pack))
	if slug == "" {
		if packs := svc.Polar.Packs(); len(packs) > 0 {
			slug = packs[0].Slug
		} else {
			slug = polarx.Pack5EUR
		}
	}
	pack, ok := svc.Polar.PackBySlug(slug)
	if !ok {
		return nil, Invalid("pack", "Choose a configured credit pack.")
	}

	domain := accountsOf(c.App).domain
	successURL, err := resolveCheckoutSuccessURL(in.SuccessURL, domain)
	if err != nil {
		return nil, err
	}

	if err := expireOwnerCredits(c.App, c.Auth.Id, agentStateOf(c.App).clock().Unix()); err != nil {
		return nil, err
	}
	settings, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	state, err := balanceOf(c.App, c.Auth.Id)
	if err != nil {
		return nil, err
	}
	deltaMicros, err := centsToMicrocredits(pack.AmountCents, settings)
	if err != nil {
		return nil, err
	}
	if deltaMicros > settings.Cap*microcredits-state.Balance {
		return nil, Conflict("credit_cap", fmt.Sprintf("This pack would exceed the balance cap of %d credits.", settings.Cap))
	}

	ctx := context.Background()
	if c.Request != nil {
		ctx = c.Request.Context()
	}
	checkout, err := svc.polarClient().CreateCheckout(ctx, polarx.CheckoutRequest{
		ProductID:          pack.ProductID,
		ExternalCustomerID: c.Auth.Id,
		CustomerEmail:      c.Auth.Email(),
		SuccessURL:         successURL,
		Metadata: map[string]string{
			"user_id":      c.Auth.Id,
			"pack":         pack.Slug,
			"amount_cents": strconv.FormatInt(pack.AmountCents, 10),
			"environment":  svc.Polar.Environment,
		},
	})
	if err != nil {
		c.App.Logger().Error("Polar checkout creation failed", "error", err.Error(), "pack", pack.Slug, "owner", c.Auth.Id)
		return nil, &dropapi.Error{
			Status:  http.StatusBadGateway,
			Code:    "billing_upstream_error",
			Message: "Could not start checkout with Polar. Please retry.",
		}
	}

	if err := c.App.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`INSERT OR REPLACE INTO drop_polar_checkouts(checkout_id,owner,product_id,pack,amount_cents,environment)
			VALUES({:id},{:owner},{:product},{:pack},{:cents},{:env})`).Bind(dbx.Params{
			"id":      checkout.ID,
			"owner":   c.Auth.Id,
			"product": pack.ProductID,
			"pack":    pack.Slug,
			"cents":   pack.AmountCents,
			"env":     svc.Polar.Environment,
		}).Execute()
		if err != nil {
			return err
		}
		return WriteEvent(tx, EventRecord{
			Actor:       c.Auth.Id,
			SubjectUser: c.Auth.Id,
			Action:      "billing.checkout_created",
			Detail: map[string]any{
				"checkout_id":  checkout.ID,
				"pack":         pack.Slug,
				"amount_cents": pack.AmountCents,
				"environment":  svc.Polar.Environment,
			},
		})
	}); err != nil {
		return nil, err
	}

	return map[string]any{
		"checkout_id":  checkout.ID,
		"checkout_url": checkout.URL,
		"pack":         pack.Slug,
		"amount_cents": pack.AmountCents,
		"currency":     "eur",
		"environment":  svc.Polar.Environment,
	}, nil
}

func resolveCheckoutSuccessURL(raw, domain string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if domain == "" {
			return "", nil
		}
		return "https://" + domain + "/#/credits?checkout_id={CHECKOUT_ID}", nil
	}
	if domain == "" {
		return "", Invalid("success_url", "success_url is not allowed without a configured domain.")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", Invalid("success_url", "success_url must be an https URL on this Drop origin.")
	}
	if !strings.EqualFold(u.Host, domain) {
		return "", Invalid("success_url", "success_url must stay on this Drop origin.")
	}
	return u.String(), nil
}

func handlePolarWebhook(re *core.RequestEvent, limiter *clientLimiter) error {
	re.Response.Header().Set("Cache-Control", "no-store")
	if !limiter.allow(re.Request.RemoteAddr, time.Now()) {
		return rateLimited(re, "Too many webhook requests.")
	}
	svc := servicesOf(re.App)
	if svc.Polar == nil {
		return writeError(re, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Polar billing is not configured on this server.",
		})
	}

	rawBody, err := io.ReadAll(io.LimitReader(re.Request.Body, maxPolarWebhookBytes+1))
	if err != nil {
		return writeError(re, Invalid("request", "Could not read webhook body."))
	}
	if len(rawBody) > maxPolarWebhookBytes {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: dropapi.CodeInvalidInput, Message: "Webhook body exceeds limit."})
	}

	now := agentStateOf(re.App).clock()
	webhookID, err := polarx.VerifyWebhookSignature(rawBody, re.Request.Header, svc.Polar.WebhookSecret, now)
	if err != nil {
		return writeError(re, &dropapi.Error{
			Status:  http.StatusUnauthorized,
			Code:    "invalid_signature",
			Message: "Webhook signature verification failed.",
		})
	}

	ev, err := polarx.ParseWebhookEvent(rawBody)
	if err != nil {
		return writeError(re, Invalid("payload", "Malformed webhook JSON payload."))
	}

	switch ev.Type {
	case polarx.EventOrderPaid:
		return handlePolarOrderPaid(re, svc.Polar, webhookID, ev)
	case polarx.EventOrderRefunded:
		return handlePolarOrderRefunded(re, svc.Polar, webhookID, ev)
	default:
		return re.JSON(http.StatusOK, map[string]any{
			"received": true,
			"ignored":  true,
			"event":    ev.Type,
		})
	}
}

type polarOrderPaidOutcome struct {
	Owner        string
	Duplicate    bool
	AmountCents  int64
	Microcredits int64
	ExpiresAt    int64
}

func applyPolarOrderPaid(app core.App, cfg *polarx.Config, webhookID string, order polarx.OrderData, allowRefundedStatus bool) (polarOrderPaidOutcome, error) {
	isPaid := order.Paid || strings.EqualFold(order.Status, "paid")
	if !isPaid && allowRefundedStatus {
		isPaid = strings.EqualFold(order.Status, "refunded") || strings.EqualFold(order.Status, "partially_refunded")
	}
	if !isPaid {
		return polarOrderPaidOutcome{}, Invalid("status", "Order is not marked as paid.")
	}
	if order.Currency != "" && !strings.EqualFold(order.Currency, "eur") {
		return polarOrderPaidOutcome{}, Invalid("currency", "Only EUR orders are supported.")
	}
	owner, err := order.ResolvedUserID()
	if err != nil {
		return polarOrderPaidOutcome{}, Invalid("metadata", "Order is missing a valid customer user_id.")
	}
	account, err := app.FindRecordById("users", owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return polarOrderPaidOutcome{}, err
	}
	if account == nil || hostedAdmin(app, account) {
		return polarOrderPaidOutcome{}, NotFound("Account")
	}
	pack, ok := cfg.PackByProductID(order.ProductID)
	if !ok {
		return polarOrderPaidOutcome{}, Invalid("product_id", "Unrecognized Polar product ID.")
	}
	creditedCents := pack.AmountCents
	if order.TotalAmount > 0 && order.TotalAmount < creditedCents {
		creditedCents = order.TotalAmount
	} else if order.TotalAmount == 0 && order.NetAmount > 0 && order.NetAmount < creditedCents {
		creditedCents = order.NetAmount
	} else if order.TotalAmount <= 0 && order.NetAmount <= 0 {
		return polarOrderPaidOutcome{}, Invalid("amount", "Order has no paid amount.")
	}
	if creditedCents <= 0 {
		return polarOrderPaidOutcome{}, Invalid("amount", "Order has no paid amount.")
	}

	externalEventID := "polar:order.paid:" + order.ID
	duplicate := false
	var appliedMicros int64
	nowUnix := agentStateOf(app).clock().Unix()
	expiresAt := creditExpiryAt(nowUnix)

	err = app.RunInTransaction(func(tx core.App) error {
		if order.CheckoutID != "" {
			var chk struct {
				Owner     string `db:"owner"`
				ProductID string `db:"product_id"`
			}
			chkErr := tx.DB().NewQuery("SELECT owner, product_id FROM drop_polar_checkouts WHERE checkout_id={:cid}").
				Bind(dbx.Params{"cid": order.CheckoutID}).One(&chk)
			if chkErr != nil && !errors.Is(chkErr, sql.ErrNoRows) {
				return chkErr
			}
			if chkErr == nil && (chk.Owner != owner || chk.ProductID != order.ProductID) {
				return Invalid("checkout_id", "Checkout does not match order owner or product.")
			}
		}
		var existing int
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM credit_transactions WHERE external_event_id={:e}").
			Bind(dbx.Params{"e": externalEventID}).Row(&existing); err != nil {
			return err
		}
		if existing > 0 {
			duplicate = true
			return nil
		}

		if err := reconcileAndExpireCreditsTx(tx, owner, nowUnix); err != nil {
			return err
		}
		settings, err := creditSettings(tx)
		if err != nil {
			return err
		}
		before, err := balanceOf(tx, owner)
		if err != nil {
			return err
		}
		deltaMicros, err := centsToMicrocredits(creditedCents, settings)
		if err != nil {
			return err
		}
		appliedMicros = deltaMicros

		_, err = tx.DB().Insert("credit_transactions", dbx.Params{
			"external_event_id":  externalEventID,
			"webhook_id":         webhookID,
			"provider":           "polar",
			"environment":        cfg.Environment,
			"event_type":         polarx.EventOrderPaid,
			"order_id":           order.ID,
			"checkout_id":        order.CheckoutID,
			"product_id":         order.ProductID,
			"owner":              owner,
			"currency":           "eur",
			"amount_cents":       creditedCents,
			"net_amount_cents":   order.NetAmount,
			"tax_amount_cents":   order.TaxAmount,
			"total_amount_cents": order.TotalAmount,
			"microcredits_delta": deltaMicros,
			"ledger_source":      externalEventID,
			"disputed":           0,
			"expires_at":         expiresAt,
			"created":            nowUnix,
		}).Execute()
		if err != nil {
			if isUniqueConstraintError(err) {
				duplicate = true
				return nil
			}
			return err
		}

		if err := appendCreditAt(tx, owner, "", "purchase", externalEventID, deltaMicros, nowUnix); err != nil {
			return err
		}
		if err := reconcileAndExpireCreditsTx(tx, owner, nowUnix); err != nil {
			return err
		}
		if !account.GetBool("suspended") {
			if err := settleWalletChange(tx, owner, before); err != nil {
				return err
			}
		}
		return WriteEvent(tx, EventRecord{
			SubjectUser: owner,
			Action:      "billing.polar_order_paid",
			Detail: map[string]any{
				"order_id":     order.ID,
				"checkout_id":  order.CheckoutID,
				"product_id":   order.ProductID,
				"pack":         pack.Slug,
				"amount_cents": creditedCents,
				"microcredits": deltaMicros,
				"expires_at":   expiresAt,
				"environment":  cfg.Environment,
				"reconciled":   strings.HasPrefix(webhookID, "reconcile:"),
			},
		})
	})
	if err != nil {
		return polarOrderPaidOutcome{}, err
	}
	return polarOrderPaidOutcome{
		Owner:        owner,
		Duplicate:    duplicate,
		AmountCents:  creditedCents,
		Microcredits: appliedMicros,
		ExpiresAt:    expiresAt,
	}, nil
}

func handlePolarOrderPaid(re *core.RequestEvent, cfg *polarx.Config, webhookID string, ev polarx.WebhookEvent) error {
	order, err := polarx.ParseOrderData(ev)
	if err != nil {
		return writeError(re, Invalid("data", "Invalid Polar order payload."))
	}
	out, err := applyPolarOrderPaid(re.App, cfg, webhookID, order, false)
	if err != nil {
		return writeError(re, err)
	}
	return re.JSON(http.StatusOK, map[string]any{
		"received":     true,
		"event":        polarx.EventOrderPaid,
		"order_id":     order.ID,
		"duplicate":    out.Duplicate,
		"amount_cents": out.AmountCents,
		"microcredits": out.Microcredits,
		"expires_at":   out.ExpiresAt,
	})
}

type polarOrderRefundedOutcome struct {
	Owner         string
	Duplicate     bool
	Ignored       bool
	Disputed      bool
	RefundedCents int64
	Microcredits  int64
}

func applyPolarOrderRefunded(app core.App, cfg *polarx.Config, webhookID string, order polarx.OrderData) (polarOrderRefundedOutcome, error) {
	out := polarOrderRefundedOutcome{}
	err := app.RunInTransaction(func(tx core.App) error {
		var orig struct {
			Owner          string `db:"owner"`
			ProductID      string `db:"product_id"`
			AmountCents    int64  `db:"amount_cents"`
			NetAmountCents int64  `db:"net_amount_cents"`
		}
		err := tx.DB().NewQuery(`SELECT owner, product_id, amount_cents, net_amount_cents
			FROM credit_transactions
			WHERE order_id={:oid} AND event_type={:et}
			LIMIT 1`).Bind(dbx.Params{"oid": order.ID, "et": polarx.EventOrderPaid}).One(&orig)
		if errors.Is(err, sql.ErrNoRows) {
			out.Ignored = true
			return nil
		}
		if err != nil {
			return err
		}
		out.Owner = orig.Owner

		var targetRefundCents int64
		switch {
		case strings.EqualFold(order.Status, "refunded"):
			// Full refund always claws back 100% of the credited pack (handles both
			// tax-exclusive and tax-inclusive Polar products cleanly).
			targetRefundCents = orig.AmountCents
		case order.RefundedAmount > 0:
			if orig.NetAmountCents > 0 && orig.NetAmountCents != orig.AmountCents {
				// Tax-inclusive or discounted order: scale proportionally by refunded_amount / net_amount.
				targetRefundCents = (order.RefundedAmount*orig.AmountCents + orig.NetAmountCents/2) / orig.NetAmountCents
			} else {
				targetRefundCents = order.RefundedAmount
			}
		default:
			out.Ignored = true
			return nil
		}
		if targetRefundCents > orig.AmountCents {
			targetRefundCents = orig.AmountCents
		}

		var alreadyRefunded int64
		if err := tx.DB().NewQuery(`SELECT COALESCE(-SUM(amount_cents), 0)
			FROM credit_transactions
			WHERE order_id={:oid} AND event_type={:et}`).
			Bind(dbx.Params{"oid": order.ID, "et": polarx.EventOrderRefunded}).Row(&alreadyRefunded); err != nil {
			return err
		}
		deductCents := targetRefundCents - alreadyRefunded
		if deductCents <= 0 {
			out.Duplicate = true
			return nil
		}

		externalEventID := fmt.Sprintf("polar:order.refunded:%s:%d", order.ID, targetRefundCents)
		var existing int
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM credit_transactions WHERE external_event_id={:e}").
			Bind(dbx.Params{"e": externalEventID}).Row(&existing); err != nil {
			return err
		}
		if existing > 0 {
			out.Duplicate = true
			return nil
		}

		nowUnix := agentStateOf(tx).clock().Unix()
		if err := reconcileAndExpireCreditsTx(tx, orig.Owner, nowUnix); err != nil {
			return err
		}
		settings, err := creditSettings(tx)
		if err != nil {
			return err
		}
		before, err := balanceOf(tx, orig.Owner)
		if err != nil {
			return err
		}
		deltaMicros, err := centsToMicrocredits(deductCents, settings)
		if err != nil {
			return err
		}
		deltaMicros = -deltaMicros
		// Account for microcredits already frozen/deducted when billing.withdraw was submitted.
		var heldMicros int64
		if err := tx.DB().NewQuery(`SELECT COALESCE(-SUM(delta), 0)
			FROM drop_credit_ledger
			WHERE owner={:o} AND kind='refund' AND source LIKE {:p}`).
			Bind(dbx.Params{"o": orig.Owner, "p": "polar:withdrawal:" + order.ID + "%"}).Row(&heldMicros); err != nil {
			return err
		}
		var releasedMicros int64
		if err := tx.DB().NewQuery(`SELECT COALESCE(SUM(delta), 0)
			FROM drop_credit_ledger
			WHERE owner={:o} AND kind='withdrawal_release' AND source LIKE {:p}`).
			Bind(dbx.Params{"o": orig.Owner, "p": "polar:withdrawal_release:" + order.ID + "%"}).Row(&releasedMicros); err != nil {
			return err
		}
		netHeld := max(int64(0), heldMicros-releasedMicros)
		ledgerDelta := deltaMicros + netHeld
		if ledgerDelta > 0 {
			ledgerDelta = 0
		}
		disputedFlag := 0
		if before.Balance+ledgerDelta <= 0 {
			disputedFlag = 1
			out.Disputed = true
		}

		_, err = tx.DB().Insert("credit_transactions", dbx.Params{
			"external_event_id":  externalEventID,
			"webhook_id":         webhookID,
			"provider":           "polar",
			"environment":        cfg.Environment,
			"event_type":         polarx.EventOrderRefunded,
			"order_id":           order.ID,
			"checkout_id":        order.CheckoutID,
			"product_id":         orig.ProductID,
			"owner":              orig.Owner,
			"currency":           "eur",
			"amount_cents":       -deductCents,
			"net_amount_cents":   order.NetAmount,
			"tax_amount_cents":   order.TaxAmount,
			"total_amount_cents": order.TotalAmount,
			"microcredits_delta": deltaMicros,
			"ledger_source":      externalEventID,
			"disputed":           disputedFlag,
			"expires_at":         0,
			"created":            nowUnix,
		}).Execute()
		if err != nil {
			if isUniqueConstraintError(err) {
				out.Duplicate = true
				return nil
			}
			return err
		}

		if ledgerDelta < 0 {
			if err := appendCreditAt(tx, orig.Owner, "", "refund", externalEventID, ledgerDelta, nowUnix); err != nil {
				return err
			}
		}
		if err := reconcileAndExpireCreditsTx(tx, orig.Owner, nowUnix); err != nil {
			return err
		}
		if err := settleWalletChange(tx, orig.Owner, before); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery("UPDATE drop_billing_withdrawals SET status='refunded' WHERE order_id={:oid}").
			Bind(dbx.Params{"oid": order.ID}).Execute(); err != nil {
			return err
		}

		out.RefundedCents = deductCents
		out.Microcredits = deltaMicros
		return WriteEvent(tx, EventRecord{
			SubjectUser: orig.Owner,
			Action:      "billing.polar_order_refunded",
			Detail: map[string]any{
				"order_id":       order.ID,
				"refunded_cents": deductCents,
				"microcredits":   deltaMicros,
				"disputed":       out.Disputed,
				"environment":    cfg.Environment,
				"reconciled":     strings.HasPrefix(webhookID, "reconcile:"),
			},
		})
	})
	return out, err
}

func handlePolarOrderRefunded(re *core.RequestEvent, cfg *polarx.Config, webhookID string, ev polarx.WebhookEvent) error {
	order, err := polarx.ParseOrderData(ev)
	if err != nil {
		return writeError(re, Invalid("data", "Invalid Polar order payload."))
	}
	out, err := applyPolarOrderRefunded(re.App, cfg, webhookID, order)
	if err != nil {
		return writeError(re, err)
	}
	return re.JSON(http.StatusOK, map[string]any{
		"received":       true,
		"event":          polarx.EventOrderRefunded,
		"order_id":       order.ID,
		"duplicate":      out.Duplicate,
		"ignored":        out.Ignored,
		"refunded_cents": out.RefundedCents,
		"microcredits":   out.Microcredits,
		"disputed":       out.Disputed,
	})
}

func reconcilePolarOrders(ctx context.Context, app core.App, orderID string, limit int) (dropapi.PolarReconcileResult, error) {
	svc := servicesOf(app)
	if svc.Polar == nil || svc.polarClient() == nil {
		return dropapi.PolarReconcileResult{}, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Polar billing is not configured on this server.",
		}
	}
	var orders []polarx.OrderData
	if oid := strings.TrimSpace(orderID); oid != "" {
		o, err := svc.polarClient().GetOrder(ctx, oid)
		if err != nil {
			var apiErr *polarx.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				return dropapi.PolarReconcileResult{}, NotFound("Polar order")
			}
			return dropapi.PolarReconcileResult{}, &dropapi.Error{
				Status:  http.StatusBadGateway,
				Code:    "billing_upstream_error",
				Message: "Could not fetch order from Polar.",
			}
		}
		orders = []polarx.OrderData{o}
	} else {
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		pageSize := min(limit, 100)
		for page := 1; len(orders) < limit; page++ {
			resp, err := svc.polarClient().ListOrders(ctx, polarx.ListOrdersRequest{
				Page:  page,
				Limit: pageSize,
			})
			if err != nil {
				return dropapi.PolarReconcileResult{}, &dropapi.Error{
					Status:  http.StatusBadGateway,
					Code:    "billing_upstream_error",
					Message: "Could not list orders from Polar.",
				}
			}
			if len(resp.Items) == 0 {
				break
			}
			for _, item := range resp.Items {
				orders = append(orders, item)
				if len(orders) >= limit {
					break
				}
			}
			if resp.Pagination.MaxPage <= page || len(resp.Items) < pageSize {
				break
			}
		}
	}

	res := dropapi.PolarReconcileResult{
		Environment: svc.Polar.Environment,
		Scanned:     len(orders),
		Orders:      make([]dropapi.PolarReconcileItem, 0, len(orders)),
	}
	for _, order := range orders {
		webhookID := "reconcile:" + order.ID
		hasPayment := order.Paid || strings.EqualFold(order.Status, "paid") ||
			strings.EqualFold(order.Status, "refunded") || strings.EqualFold(order.Status, "partially_refunded")
		if !hasPayment {
			res.Skipped++
			res.Orders = append(res.Orders, dropapi.PolarReconcileItem{
				OrderID: order.ID,
				Status:  "skipped",
				Reason:  "order not paid",
			})
			continue
		}
		paidOut, err := applyPolarOrderPaid(app, svc.Polar, webhookID, order, true)
		if err != nil {
			var dropErr *dropapi.Error
			if errors.As(err, &dropErr) && (dropErr.Status == http.StatusBadRequest || dropErr.Status == http.StatusNotFound) {
				res.Skipped++
				res.Orders = append(res.Orders, dropapi.PolarReconcileItem{
					OrderID: order.ID,
					Status:  "skipped",
					Reason:  dropErr.Message,
				})
				continue
			}
			res.Errors++
			res.Orders = append(res.Orders, dropapi.PolarReconcileItem{
				OrderID: order.ID,
				Status:  "error",
				Reason:  "failed to apply paid order",
			})
			continue
		}

		item := dropapi.PolarReconcileItem{
			OrderID:      order.ID,
			Owner:        paidOut.Owner,
			Status:       "duplicate",
			AmountCents:  paidOut.AmountCents,
			Microcredits: paidOut.Microcredits,
		}
		if !paidOut.Duplicate {
			item.Status = "credited"
			res.Credited++
		}

		hasRefund := order.RefundedAmount > 0 ||
			strings.EqualFold(order.Status, "refunded") || strings.EqualFold(order.Status, "partially_refunded")
		if hasRefund {
			refOut, rerr := applyPolarOrderRefunded(app, svc.Polar, webhookID, order)
			if rerr != nil {
				res.Errors++
				item.Status = "error"
				item.Reason = "failed to apply order refund"
			} else if !refOut.Duplicate && !refOut.Ignored {
				res.Refunded++
				item.RefundedCents = refOut.RefundedCents
				if item.Status == "duplicate" {
					item.Status = "refunded"
					item.Microcredits = refOut.Microcredits
				}
			}
		}
		if item.Status == "duplicate" {
			res.Duplicates++
		}
		res.Orders = append(res.Orders, item)
	}
	return res, nil
}

func billingReconcilePolar(c *Ctx, in *dropapi.BillingReconcilePolarInput) (any, error) {
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Polar billing is disabled in metered Enterprise mode.")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	res, err := reconcilePolarOrders(ctx, c.App, in.OrderID, in.Limit)
	if err != nil {
		return nil, err
	}
	if res.Credited > 0 || res.Refunded > 0 {
		c.AnswerAfterReplica()
	}
	c.Event(Event{
		Detail: map[string]any{
			"environment": res.Environment,
			"scanned":     res.Scanned,
			"credited":    res.Credited,
			"refunded":    res.Refunded,
			"duplicates":  res.Duplicates,
			"skipped":     res.Skipped,
			"errors":      res.Errors,
		},
	})
	return res, nil
}

func runPolarReconcile(ctx context.Context, app core.App) {
	timer := time.NewTimer(polarReconcileStartupDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	ticker := time.NewTicker(polarReconcileEvery)
	defer ticker.Stop()
	for {
		svc := servicesOf(app)
		if svc.Polar != nil && svc.polarClient() != nil {
			callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			res, err := reconcilePolarOrders(callCtx, app, "", polarReconcileBatchLimit)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					app.Logger().Warn("Polar background reconcile failed", "error", err)
					reportWorkerOutcome(app, "billing_reconcile_failed", "billing_reconcile_failed",
						"Polar billing background reconcile failed repeatedly", 3, 10, err, nil)
				}
			} else {
				reportWorkerOutcome(app, "billing_reconcile_failed", "billing_reconcile_failed", "", 3, 10, nil, nil)
				if res.Credited > 0 || res.Refunded > 0 {
					app.Logger().Warn(
						"Polar background reconcile recovered missed webhook(s)",
						"environment", res.Environment,
						"scanned", res.Scanned,
						"credited", res.Credited,
						"refunded", res.Refunded,
					)
					_ = WriteEvent(app, EventRecord{
						Action: "billing.polar_reconcile_auto",
						Detail: map[string]any{
							"environment": res.Environment,
							"scanned":     res.Scanned,
							"credited":    res.Credited,
							"refunded":    res.Refunded,
							"duplicates":  res.Duplicates,
							"skipped":     res.Skipped,
							"errors":      res.Errors,
						},
					})
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func centsToMicrocredits(cents int64, settings dropapi.CreditSettings) (int64, error) {
	if cents <= 0 || settings.EuroMicrosPerCredit <= 0 {
		return 0, Invalid("amount_cents", "Invalid credit amount or exchange rate.")
	}
	// 1 EUR cent = 10,000 micro-euros; 1 credit = 1,000,000 microcredits.
	return (cents * 10_000 * microcredits) / settings.EuroMicrosPerCredit, nil
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint failed")
}

// polarOrderView summarizes one Polar credit purchase for the Credits UI,
// including German B2C statutory withdrawal eligibility (§ 355, § 356a BGB)
// and 3-year end-of-year credit validity (§ 195, § 199 Abs. 1 BGB).
type polarOrderView struct {
	OrderID               string `json:"order_id"`
	AmountCents           int64  `json:"amount_cents"`
	NetAmountCents        int64  `json:"net_amount_cents"`
	TaxAmountCents        int64  `json:"tax_amount_cents"`
	TotalAmountCents      int64  `json:"total_amount_cents"`
	RefundedCents         int64  `json:"refunded_cents"`
	RemainingMicrocredits int64  `json:"remaining_microcredits"`
	RefundableCents       int64  `json:"refundable_cents"`
	Withdrawable          bool   `json:"withdrawable"`
	WithdrawalDeadline    int64  `json:"withdrawal_deadline"`
	WithdrawalStatus      string `json:"withdrawal_status,omitempty"`
	WithdrawalRequestedAt int64  `json:"withdrawal_requested_at,omitempty"`
	ExpiresAt             int64  `json:"expires_at"`
	Created               int64  `json:"created"`
}

func customerPolarOrdersPage(app core.App, owner string, now int64, settings dropapi.CreditSettings, limit, offset int) ([]polarOrderView, int, bool, error) {
	var total int
	if err := app.DB().NewQuery(`SELECT COUNT(*)
		FROM credit_transactions
		WHERE owner={:o} AND event_type={:et}`).
		Bind(dbx.Params{"o": owner, "et": polarx.EventOrderPaid}).Row(&total); err != nil {
		return nil, 0, false, err
	}
	var paid []struct {
		ExternalEventID  string `db:"external_event_id"`
		OrderID          string `db:"order_id"`
		AmountCents      int64  `db:"amount_cents"`
		NetAmountCents   int64  `db:"net_amount_cents"`
		TaxAmountCents   int64  `db:"tax_amount_cents"`
		TotalAmountCents int64  `db:"total_amount_cents"`
		ExpiresAt        int64  `db:"expires_at"`
		Created          int64  `db:"created"`
		RefundedCents    int64  `db:"refunded_cents"`
		RemainingMicros  int64  `db:"remaining_micros"`
		WithdrawalStatus string `db:"wd_status"`
		WithdrawalAt     int64  `db:"wd_created"`
	}
	err := app.DB().NewQuery(`SELECT ct.external_event_id, ct.order_id, ct.amount_cents, ct.net_amount_cents,
			ct.tax_amount_cents, ct.total_amount_cents, ct.expires_at, ct.created,
			COALESCE((SELECT -SUM(r.amount_cents) FROM credit_transactions r WHERE r.order_id=ct.order_id AND r.event_type={:ret}), 0) AS refunded_cents,
			COALESCE((SELECT l.remaining_microcredits FROM drop_credit_lots l WHERE l.source=ct.external_event_id AND l.expired_at=0 LIMIT 1), 0) AS remaining_micros,
			COALESCE(w.status, '') AS wd_status,
			COALESCE(w.created, 0) AS wd_created
		FROM credit_transactions ct
		LEFT JOIN drop_billing_withdrawals w ON w.order_id = ct.order_id
		WHERE ct.owner={:o} AND ct.event_type={:et}
		ORDER BY ct.created DESC, ct.id DESC
		LIMIT {:l} OFFSET {:off}`).Bind(dbx.Params{"o": owner, "et": polarx.EventOrderPaid, "ret": polarx.EventOrderRefunded, "l": limit + 1, "off": offset}).All(&paid)
	if err != nil {
		return nil, 0, false, err
	}
	hasMore := len(paid) > limit
	if hasMore {
		paid = paid[:limit]
	}
	polarReady := servicesOf(app).Polar != nil && servicesOf(app).polarClient() != nil
	out := make([]polarOrderView, 0, len(paid))
	for _, p := range paid {
		refundedCents := p.RefundedCents
		remainingMicros := p.RemainingMicros
		hasWithdrawal := p.WithdrawalStatus != ""
		wd := struct {
			Status  string
			Created int64
		}{Status: p.WithdrawalStatus, Created: p.WithdrawalAt}

		unrefunded := max(int64(0), p.AmountCents-refundedCents)
		unusedCents := microcreditsToCentsFloor(remainingMicros, settings)
		refundableCents := min(unrefunded, unusedCents)
		deadline := p.Created + statutoryWithdrawalSeconds

		status := ""
		switch {
		case refundedCents >= p.AmountCents:
			status = "refunded"
		case refundedCents > 0:
			status = "partially_refunded"
		case hasWithdrawal:
			status = wd.Status
		}

		out = append(out, polarOrderView{
			OrderID:               p.OrderID,
			AmountCents:           p.AmountCents,
			NetAmountCents:        p.NetAmountCents,
			TaxAmountCents:        p.TaxAmountCents,
			TotalAmountCents:      p.TotalAmountCents,
			RefundedCents:         refundedCents,
			RemainingMicrocredits: remainingMicros,
			RefundableCents:       refundableCents,
			Withdrawable:          polarReady && now <= deadline && !hasWithdrawal && refundableCents > 0 && refundedCents < p.AmountCents,
			WithdrawalDeadline:    deadline,
			WithdrawalStatus:      status,
			WithdrawalRequestedAt: wd.Created,
			ExpiresAt:             p.ExpiresAt,
			Created:               p.Created,
		})
	}
	return out, total, hasMore, nil
}

func microcreditsToCentsFloor(micros int64, settings dropapi.CreditSettings) int64 {
	if micros <= 0 || settings.EuroMicrosPerCredit <= 0 {
		return 0
	}
	return (micros * settings.EuroMicrosPerCredit) / (10_000 * microcredits)
}

// billingWithdraw exercises the statutory 14-day German/EU B2C withdrawal right
// (§ 355, § 356 Abs. 4, § 356a, § 357a Abs. 2 BGB) for unused credits of a
// Polar order, issuing the refund via Polar and sending an immediate durable
// email confirmation.
func billingWithdraw(c *Ctx, in *dropapi.BillingWithdrawInput) (any, error) {
	if hostedAdmin(c.App, c.Auth) {
		return nil, Forbidden("Administrator accounts do not hold customer credit wallets.")
	}
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Polar billing is disabled in metered Enterprise mode.")
	}
	if isEnterpriseDemoEnabled(c.App) {
		return nil, Conflict("enterprise_demo_mode", "Polar billing is disabled in Enterprise Demo mode.")
	}
	orderID := strings.TrimSpace(in.OrderID)
	if orderID == "" || len(orderID) > 128 {
		return nil, Invalid("order_id", "Provide the Polar order ID to withdraw from.")
	}
	if !in.Confirm {
		return nil, Invalid("confirm", "Confirm the withdrawal before submitting.")
	}
	svc := servicesOf(c.App)
	if svc.Polar == nil || svc.polarClient() == nil {
		return nil, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Polar billing is not configured on this server.",
		}
	}

	now := agentStateOf(c.App).clock().Unix()
	var refundableCents, polarNetCents, holdMicros int64
	holdNonce := security.RandomString(8)

	// Atomically validate eligibility, reserve the unique withdrawal row, and
	// deduct the withdrawn microcredits BEFORE calling Polar so concurrent
	// requests cannot double-refund and credits cannot be spent mid-withdrawal.
	if err := c.App.RunInTransaction(func(tx core.App) error {
		if err := reconcileAndExpireCreditsTx(tx, c.Auth.Id, now); err != nil {
			return err
		}
		var orig struct {
			ExternalEventID  string `db:"external_event_id"`
			OrderID          string `db:"order_id"`
			AmountCents      int64  `db:"amount_cents"`
			NetAmountCents   int64  `db:"net_amount_cents"`
			TaxAmountCents   int64  `db:"tax_amount_cents"`
			TotalAmountCents int64  `db:"total_amount_cents"`
			Created          int64  `db:"created"`
		}
		err := tx.DB().NewQuery(`SELECT external_event_id, order_id, amount_cents, net_amount_cents, tax_amount_cents, total_amount_cents, created
			FROM credit_transactions
			WHERE owner={:o} AND order_id={:oid} AND event_type={:et}
			LIMIT 1`).Bind(dbx.Params{"o": c.Auth.Id, "oid": orderID, "et": polarx.EventOrderPaid}).One(&orig)
		if errors.Is(err, sql.ErrNoRows) {
			return NotFound("Order")
		}
		if err != nil {
			return err
		}
		if now > orig.Created+statutoryWithdrawalSeconds {
			return Conflict("withdrawal_window_expired", "The 14-day statutory withdrawal period for this order has ended.")
		}
		var existingWD int
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM drop_billing_withdrawals WHERE order_id={:oid}").
			Bind(dbx.Params{"oid": orderID}).Row(&existingWD); err != nil {
			return err
		}
		if existingWD > 0 {
			return Conflict("withdrawal_already_requested", "A withdrawal for this order has already been submitted.")
		}
		var alreadyRefunded int64
		if err := tx.DB().NewQuery(`SELECT COALESCE(-SUM(amount_cents), 0)
			FROM credit_transactions
			WHERE order_id={:oid} AND event_type={:et}`).
			Bind(dbx.Params{"oid": orderID, "et": polarx.EventOrderRefunded}).Row(&alreadyRefunded); err != nil {
			return err
		}
		if alreadyRefunded >= orig.AmountCents {
			return Conflict("already_refunded", "This order has already been fully refunded.")
		}
		settings, err := creditSettings(tx)
		if err != nil {
			return err
		}
		var remainingMicros int64
		if err := tx.DB().NewQuery(`SELECT COALESCE(remaining_microcredits, 0)
			FROM drop_credit_lots
			WHERE source={:s} AND expired_at=0`).
			Bind(dbx.Params{"s": orig.ExternalEventID}).Row(&remainingMicros); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		unrefunded := orig.AmountCents - alreadyRefunded
		unusedCents := microcreditsToCentsFloor(remainingMicros, settings)
		refundableCents = min(unrefunded, unusedCents)
		if refundableCents <= 0 {
			return Conflict("order_fully_consumed", "All credits from this purchase have already been used, so the withdrawal right has expired under § 356 Abs. 4 BGB.")
		}
		holdMicros, err = centsToMicrocredits(refundableCents, settings)
		if err != nil {
			return err
		}
		// Polar's POST /v1/refunds/ expects the excl.-tax amount in cents.
		if refundableCents == orig.AmountCents && alreadyRefunded == 0 {
			if orig.NetAmountCents > 0 {
				polarNetCents = orig.NetAmountCents
			} else {
				polarNetCents = orig.AmountCents
			}
		} else if orig.NetAmountCents > 0 && orig.NetAmountCents != orig.AmountCents {
			polarNetCents = (refundableCents*orig.NetAmountCents + orig.AmountCents/2) / orig.AmountCents
			if polarNetCents < 1 {
				polarNetCents = 1
			}
			if polarNetCents > orig.NetAmountCents {
				polarNetCents = orig.NetAmountCents
			}
		} else {
			polarNetCents = refundableCents
		}

		_, err = tx.DB().Insert("drop_billing_withdrawals", dbx.Params{
			"order_id":             orderID,
			"owner":                c.Auth.Id,
			"refund_id":            "",
			"refunded_cents":       refundableCents,
			"polar_net_cents":      polarNetCents,
			"status":               "submitting",
			"confirmation_sent_at": 0,
			"created":              now,
		}).Execute()
		if err != nil {
			if isUniqueConstraintError(err) {
				return Conflict("withdrawal_already_requested", "A withdrawal for this order has already been submitted.")
			}
			return err
		}
		before, err := balanceOf(tx, c.Auth.Id)
		if err != nil {
			return err
		}
		if err := appendCreditAt(tx, c.Auth.Id, "", "refund", "polar:withdrawal:"+orderID+":"+holdNonce, -holdMicros, now); err != nil {
			return err
		}
		if err := reconcileAndExpireCreditsTx(tx, c.Auth.Id, now); err != nil {
			return err
		}
		return settleWalletChange(tx, c.Auth.Id, before)
	}); err != nil {
		return nil, err
	}

	// Detach from the caller's request context so a client disconnect mid-refund
	// cannot abort the call after Polar accepts it.
	refundCtx, cancelRefund := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelRefund()
	refund, err := svc.polarClient().CreateRefund(refundCtx, polarx.RefundRequest{
		OrderID:        orderID,
		Amount:         polarNetCents,
		Reason:         "customer_request",
		RevokeBenefits: false,
		Comment:        "Statutory EU/DE withdrawal (§ 356a BGB)",
		Metadata: map[string]string{
			"user_id":        c.Auth.Id,
			"withdrawal_bgb": "356a",
		},
	})
	if err != nil {
		c.App.Logger().Error("Polar refund request failed", "error", err.Error(), "order_id", orderID, "owner", c.Auth.Id)
		var apiErr *polarx.APIError
		definitiveReject := errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500
		if definitiveReject {
			_ = c.App.RunInTransaction(func(tx core.App) error {
				if _, delErr := tx.DB().NewQuery("DELETE FROM drop_billing_withdrawals WHERE order_id={:oid} AND status='submitting'").
					Bind(dbx.Params{"oid": orderID}).Execute(); delErr != nil {
					return delErr
				}
				before, bErr := balanceOf(tx, c.Auth.Id)
				if bErr != nil {
					return bErr
				}
				if aErr := appendCreditAt(tx, c.Auth.Id, "", "withdrawal_release", "polar:withdrawal_release:"+orderID+":"+holdNonce, holdMicros, now); aErr != nil {
					return aErr
				}
				if rErr := reconcileAndExpireCreditsTx(tx, c.Auth.Id, now); rErr != nil {
					return rErr
				}
				return settleWalletChange(tx, c.Auth.Id, before)
			})
			return nil, &dropapi.Error{
				Status:  http.StatusBadGateway,
				Code:    "billing_upstream_error",
				Message: "Could not submit the refund to Polar. Ensure the Polar token has refunds:write scope and retry.",
			}
		}
		// Ambiguous network/5xx/timeout failure: keep the withdrawal hold in place
		// as 'uncertain' so credits cannot be double-spent before Polar settles.
		_ = c.App.RunInTransaction(func(tx core.App) error {
			_, uErr := tx.DB().NewQuery("UPDATE drop_billing_withdrawals SET status='uncertain' WHERE order_id={:oid} AND status='submitting'").
				Bind(dbx.Params{"oid": orderID}).Execute()
			return uErr
		})
		return nil, &dropapi.Error{
			Status:  http.StatusBadGateway,
			Code:    "billing_upstream_uncertain",
			Message: "The refund request timed out or failed before Polar confirmed it. Your withdrawal hold remains active while status is reconciled.",
		}
	}

	if err := c.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("UPDATE drop_billing_withdrawals SET refund_id={:rid}, status='requested' WHERE order_id={:oid}").
			Bind(dbx.Params{"rid": refund.ID, "oid": orderID}).Execute(); err != nil {
			return err
		}
		return WriteEvent(tx, EventRecord{
			Actor:       c.Auth.Id,
			SubjectUser: c.Auth.Id,
			Action:      "billing.withdrawal_submitted",
			Detail: map[string]any{
				"order_id":        orderID,
				"refund_id":       refund.ID,
				"refunded_cents":  refundableCents,
				"polar_net_cents": polarNetCents,
				"environment":     svc.Polar.Environment,
			},
		})
	}); err != nil {
		return nil, err
	}

	// § 356a Abs. 4 BGB: immediately send a durable-medium confirmation of the
	// withdrawal receipt (date/time, order ID, refunded EUR amount).
	confirmationSent := false
	if err := sendWithdrawalConfirmationEmail(c.App, c.Auth.Email(), orderID, refund.ID, refundableCents, now); err == nil {
		confirmationSent = true
		_, _ = c.App.DB().NewQuery("UPDATE drop_billing_withdrawals SET confirmation_sent_at={:at} WHERE order_id={:oid}").
			Bind(dbx.Params{"at": now, "oid": orderID}).Execute()
	} else {
		c.App.Logger().Warn("Withdrawal confirmation email could not be sent", "error", err.Error(), "order_id", orderID)
	}

	return map[string]any{
		"order_id":               orderID,
		"refund_id":              refund.ID,
		"refunded_cents":         refundableCents,
		"currency":               "eur",
		"status":                 "requested",
		"withdrawn_at":           now,
		"confirmation_email_sent": confirmationSent,
	}, nil
}

func sendWithdrawalConfirmationEmail(app core.App, recipient, orderID, refundID string, refundedCents, at int64) error {
	if recipient == "" || app.Settings().Meta.SenderAddress == "" {
		return errors.New("mailer sender or recipient missing")
	}
	subject, htmlBody, textBody := droppolicy.WithdrawalConfirmationEmail(
		app.Settings().Meta.AppURL,
		recipient,
		orderID,
		refundID,
		refundedCents,
		at,
	)
	msg := &mailer.Message{
		From:    mail.Address{Name: app.Settings().Meta.SenderName, Address: app.Settings().Meta.SenderAddress},
		To:      []mail.Address{{Address: recipient}},
		Subject: subject,
		HTML:    htmlBody,
		Text:    textBody,
	}
	return app.NewMailClient().Send(msg)
}

// billingPortal creates a short-lived Polar Customer Portal link for the
// authenticated customer so they can view orders and download VAT invoices.
// The returned URL contains a short-lived session token and is never stored.
func billingPortal(c *Ctx, _ *dropapi.MeInput) (any, error) {
	if hostedAdmin(c.App, c.Auth) {
		return nil, Forbidden("Administrator accounts do not hold customer credit wallets.")
	}
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Polar Customer Portal is disabled in metered Enterprise mode.")
	}
	if isEnterpriseDemoEnabled(c.App) {
		return nil, Conflict("enterprise_demo_mode", "Polar Customer Portal is disabled in Enterprise Demo mode.")
	}
	svc := servicesOf(c.App)
	if svc.Polar == nil || svc.polarClient() == nil {
		return nil, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Polar billing is not configured on this server.",
		}
	}
	returnURL := ""
	if domain := accountsOf(c.App).domain; domain != "" {
		returnURL = "https://" + domain + "/#/credits"
	}
	ctx := context.Background()
	if c.Request != nil {
		ctx = c.Request.Context()
	}
	session, err := svc.polarClient().CreateCustomerSession(ctx, polarx.CustomerSessionRequest{
		ExternalCustomerID: c.Auth.Id,
		ReturnURL:          returnURL,
	})
	if err != nil {
		c.App.Logger().Error("Polar customer portal session failed", "error", err.Error(), "owner", c.Auth.Id)
		return nil, &dropapi.Error{
			Status:  http.StatusBadGateway,
			Code:    "billing_upstream_error",
			Message: "Could not open the Polar Customer Portal. Ensure you have at least one Polar order and the token has customer_sessions:write scope.",
		}
	}
	return map[string]any{
		"portal_url":  session.CustomerPortalURL,
		"environment": svc.Polar.Environment,
	}, nil
}
