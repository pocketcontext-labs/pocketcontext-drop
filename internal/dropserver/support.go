package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/mail"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
)

const (
	supportSubjectMaxRunes = 200
	supportBodyMaxRunes    = 10000
	supportCreateHourlyMax = 12
	supportReplyHourlyMax  = 60
)

var (
	supportKinds    = []string{dropapi.SupportKindBug, dropapi.SupportKindHelp, dropapi.SupportKindBilling, dropapi.SupportKindFeature}
	supportStatuses = []string{dropapi.SupportStatusOpen, dropapi.SupportStatusWaitingOnUser, dropapi.SupportStatusResolved, dropapi.SupportStatusClosed}
	requestIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
)

func init() {
	register("support.diagnostics", supportDiagnostics)
	register("support.create", supportCreate)
	register("support.list", supportList)
	register("support.get", supportGet)
	register("support.reply", supportReply)
	register("support.update", supportUpdate)
}

func newDropID() string {
	return security.RandomStringWithAlphabet(15, "abcdefghijklmnopqrstuvwxyz0123456789")
}

func cleanSingleLine(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes])
	}
	return strings.TrimSpace(s)
}

func cleanMultiline(s string, maxRunes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes])
	}
	return strings.TrimSpace(s)
}

func unixISO(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

type supportTicketRow struct {
	ID              string `db:"id"`
	Owner           string `db:"owner"`
	OwnerEmail      string `db:"owner_email"`
	App             string `db:"app"`
	AppSlug         string `db:"app_slug"`
	Product         string `db:"product"`
	Kind            string `db:"kind"`
	Status          string `db:"status"`
	Subject         string `db:"subject"`
	DiagnosticsJSON string `db:"diagnostics_json"`
	RequestID       string `db:"request_id"`
	NotifyEmail     int    `db:"notify_email"`
	MessageCount    int    `db:"message_count"`
	LastActor       string `db:"last_actor"`
	LastMessageAt   int64  `db:"last_message_at"`
	Created         int64  `db:"created"`
	Updated         int64  `db:"updated"`
}

func (r supportTicketRow) out(includeOwnerEmail bool) dropapi.SupportTicket {
	var diag map[string]any
	if strings.TrimSpace(r.DiagnosticsJSON) != "" && r.DiagnosticsJSON != "{}" {
		_ = json.Unmarshal([]byte(r.DiagnosticsJSON), &diag)
	}
	out := dropapi.SupportTicket{
		ID:            r.ID,
		Owner:         r.Owner,
		App:           r.App,
		AppSlug:       r.AppSlug,
		Product:       r.Product,
		Kind:          r.Kind,
		Status:        r.Status,
		Subject:       r.Subject,
		Diagnostics:   diag,
		RequestID:     r.RequestID,
		NotifyEmail:   r.NotifyEmail != 0,
		MessageCount:  r.MessageCount,
		LastActor:     r.LastActor,
		LastMessageAt: unixISO(r.LastMessageAt),
		Created:       unixISO(r.Created),
		Updated:       unixISO(r.Updated),
	}
	if includeOwnerEmail {
		out.OwnerEmail = r.OwnerEmail
	}
	return out
}

type supportMessageRow struct {
	ID           string `db:"id"`
	Ticket       string `db:"ticket"`
	Author       string `db:"author"`
	AuthorEmail  string `db:"author_email"`
	AuthorRole   string `db:"author_role"`
	Body         string `db:"body"`
	InternalNote int    `db:"internal_note"`
	Created      int64  `db:"created"`
}

func (r supportMessageRow) out(includeAuthorEmail bool) dropapi.SupportMessage {
	out := dropapi.SupportMessage{
		ID:           r.ID,
		Ticket:       r.Ticket,
		Author:       r.Author,
		AuthorRole:   r.AuthorRole,
		Body:         r.Body,
		InternalNote: r.InternalNote != 0,
		Created:      unixISO(r.Created),
	}
	if includeAuthorEmail {
		out.AuthorEmail = r.AuthorEmail
	}
	return out
}

// buildSupportDiagnostics collects strictly metadata-only operational state for
// an optional app (and/or request_id). Never includes secret values, env vars,
// tokens, or private app content.
func buildSupportDiagnostics(c *Ctx, appRef, reqID string, clientCtx *dropapi.SupportClientContext) (*core.Record, map[string]any, error) {
	diag := map[string]any{
		"captured_at": time.Now().UTC().Format(time.RFC3339),
	}
	if reqID != "" {
		diag["request_id"] = reqID
	}
	if clientCtx != nil {
		cc := map[string]string{}
		if v := cleanSingleLine(clientCtx.Route, 160); v != "" {
			cc["route"] = v
		}
		if v := cleanSingleLine(clientCtx.ErrorCode, 64); v != "" {
			cc["error_code"] = v
		}
		if v := cleanSingleLine(clientCtx.Viewport, 32); v != "" {
			cc["viewport"] = v
		}
		if v := cleanSingleLine(clientCtx.Source, 64); v != "" {
			cc["source"] = v
		}
		if len(cc) > 0 {
			diag["client"] = cc
		}
	}
	if c.Auth != nil {
		limits := map[string]any{}
		if acct, err := balanceOf(c.App, c.Auth.Id); err == nil {
			limits["apps_count"] = acct.AppsCount
			limits["app_limit"] = acct.AppLimit
			limits["unfunded_app_limit"] = acct.UnfundedAppLimit
			limits["funded_app_limit"] = acct.FundedAppLimit
			limits["app_limit_reached"] = acct.AppLimitReached
			limits["funded"] = isMeteredBilling(c.App) || acct.Balance > 0
		}
		if q, err := c.quota(); err == nil {
			limits["disk_used_mib"] = q.Used
			limits["disk_limit_mib"] = q.Limit
			limits["disk_unlimited"] = q.Unlimited
		}
		if len(limits) > 0 {
			diag["account_limits"] = limits
		}
	}
	if strings.TrimSpace(appRef) == "" {
		return nil, diag, nil
	}
	appRec, err := c.findApp(strings.TrimSpace(appRef), false)
	if err != nil {
		return nil, nil, err
	}
	// Owners can only attach their own apps; admins cannot open tickets for apps anyway.
	if appRec.GetString("owner") != c.Auth.Id && !c.Admin {
		return nil, nil, NotFound("App")
	}
	appDiag := map[string]any{
		"id":            appRec.Id,
		"slug":          appRec.GetString("slug"),
		"product":       appRec.GetString("official_product"),
		"version":       appRec.GetString("official_version"),
		"desired_state": appRec.GetString("desired_state"),
		"deployment_id": deploymentID(appRec),
		"memory_mib":    appRec.GetInt("memory_mib"),
		"disk_mib":      appRec.GetInt("disk_mib"),
		"archived":      appRec.GetBool("archived"),
	}
	if st, err := appStatusOf(c.App, appRec, false); err == nil {
		appDiag["phase"] = st.Phase
		if st.Message != "" {
			appDiag["phase_message"] = cleanSingleLine(st.Message, 400)
		}
		appDiag["restart_count"] = st.RestartCount
		if st.LastExitCode != nil {
			appDiag["last_exit_code"] = *st.LastExitCode
		}
		if st.LastHook != nil {
			appDiag["last_hook"] = map[string]any{
				"event":       st.LastHook.Event,
				"outcome":     st.LastHook.Outcome,
				"time":        st.LastHook.Time,
				"duration_ms": st.LastHook.DurationMs,
			}
		}
		appDiag["reported_deployment_id"] = st.ReportedDeploymentID
	}
	if customHost := activeCustomDomainForApp(c.App, appRec.Id); customHost != "" {
		appDiag["custom_domain_active"] = true
	}
	// Include last 8 metadata-only event actions and timestamps (never detail payload that could vary).
	evRows, err := c.App.FindRecordsByFilter("events", "app = {:app}", "-created,-id", 8, 0, dbx.Params{"app": appRec.Id})
	if err == nil && len(evRows) > 0 {
		recent := make([]map[string]any, 0, len(evRows))
		for _, ev := range evRows {
			recent = append(recent, map[string]any{
				"action":  ev.GetString("action"),
				"created": dateString(ev, "created"),
			})
		}
		appDiag["recent_events"] = recent
	}
	diag["app"] = appDiag
	return appRec, diag, nil
}

func supportDiagnostics(c *Ctx, in *dropapi.SupportDiagnosticsInput) (any, error) {
	reqID := strings.TrimSpace(in.RequestID)
	if reqID != "" && !requestIDRe.MatchString(reqID) {
		return nil, Invalid("request_id", "Invalid request_id format.")
	}
	appRec, diag, err := buildSupportDiagnostics(c, in.App, reqID, nil)
	if err != nil {
		return nil, err
	}
	res := dropapi.SupportDiagnosticsResult{Diagnostics: diag}
	if appRec != nil {
		res.App = appRec.Id
		res.AppSlug = appRec.GetString("slug")
		res.AppName = strings.TrimSpace(appRec.GetString("name"))
		res.Product = appRec.GetString("official_product")
	}
	return res, nil
}

func supportCreate(c *Ctx, in *dropapi.SupportCreateInput) (any, error) {
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = dropapi.SupportKindBug
	}
	if !slices.Contains(supportKinds, kind) {
		return nil, Invalid("kind", "kind must be bug, help, billing, or feature.")
	}
	subject := cleanSingleLine(in.Subject, supportSubjectMaxRunes)
	if subject == "" {
		return nil, Invalid("subject", "Please enter a short summary.")
	}
	body := cleanMultiline(in.Body, supportBodyMaxRunes)
	if body == "" {
		return nil, Invalid("body", "Please describe what happened or how we can help.")
	}
	reqID := strings.TrimSpace(in.RequestID)
	if reqID != "" && !requestIDRe.MatchString(reqID) {
		return nil, Invalid("request_id", "Invalid request_id format.")
	}

	// Rate limit per account to prevent ticket flooding.
	var recentCount int
	since := time.Now().UTC().Add(-time.Hour).Unix()
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_support_tickets WHERE owner={:owner} AND created>={:since}").
		Bind(dbx.Params{"owner": c.Auth.Id, "since": since}).Row(&recentCount); err != nil {
		return nil, err
	}
	if recentCount >= supportCreateHourlyMax {
		return nil, &dropapi.Error{Status: http.StatusTooManyRequests, Code: dropapi.CodeRateLimited, Message: "Too many support requests in the last hour. Please reply to an existing ticket or try again later."}
	}

	includeDiag := true
	if in.IncludeDiagnostics != nil {
		includeDiag = *in.IncludeDiagnostics
	}
	notifyEmail := 1
	if in.NotifyEmail != nil && !*in.NotifyEmail {
		notifyEmail = 0
	}

	var appID, appSlug, appName, product string
	diagJSON := "{}"
	var diagMap map[string]any
	if strings.TrimSpace(in.App) != "" || includeDiag {
		appRec, diag, err := buildSupportDiagnostics(c, in.App, reqID, in.ClientContext)
		if err != nil {
			return nil, err
		}
		if appRec != nil {
			appID = appRec.Id
			appSlug = appRec.GetString("slug")
			appName = strings.TrimSpace(appRec.GetString("name"))
			product = appRec.GetString("official_product")
		}
		if includeDiag && len(diag) > 0 {
			raw, err := json.Marshal(diag)
			if err != nil {
				return nil, err
			}
			if len(raw) <= 16384 {
				diagJSON = string(raw)
				diagMap = diag
			}
		}
	}
	if product == "" && appID == "" {
		product = "drop"
	}

	now := time.Now().UTC().Unix()
	ticketID := newDropID()
	msgID := newDropID()
	authorRole := c.Auth.GetString("role")
	if authorRole == "" {
		authorRole = string(dropapi.RoleUser)
	}

	if err := waitExec(c.App, `INSERT INTO drop_support_tickets(
		id, owner, owner_email, app, app_slug, product, kind, status, subject,
		diagnostics_json, request_id, notify_email, message_count, last_actor, last_message_at, created, updated
	) VALUES (
		{:id}, {:owner}, {:owner_email}, {:app}, {:app_slug}, {:product}, {:kind}, 'open', {:subject},
		{:diag}, {:request_id}, {:notify_email}, 1, 'user', {:now}, {:now}, {:now}
	)`, dbx.Params{
		"id":           ticketID,
		"owner":        c.Auth.Id,
		"owner_email":  c.Auth.Email(),
		"app":          appID,
		"app_slug":     appSlug,
		"product":      product,
		"kind":         kind,
		"subject":      subject,
		"diag":         diagJSON,
		"request_id":   reqID,
		"notify_email": notifyEmail,
		"now":          now,
	}); err != nil {
		return nil, err
	}

	if err := waitExec(c.App, `INSERT INTO drop_support_messages(
		id, ticket, author, author_email, author_role, body, internal_note, created
	) VALUES (
		{:id}, {:ticket}, {:author}, {:email}, {:role}, {:body}, 0, {:now}
	)`, dbx.Params{
		"id":     msgID,
		"ticket": ticketID,
		"author": c.Auth.Id,
		"email":  c.Auth.Email(),
		"role":   authorRole,
		"body":   body,
		"now":    now,
	}); err != nil {
		return nil, err
	}

	c.Event(Event{
		App: appID,
		Detail: map[string]any{
			"ticket":       ticketID,
			"kind":         kind,
			"product":      product,
			"notify_email": notifyEmail != 0,
		},
	})
	ownerID := c.Auth.Id
	ticketKind := kind
	ticketSubject := subject
	c.afterCommit = func(app core.App) {
		broadcastSupportChange(app, ticketID, ownerID, false)
		notifyWakeSupport(app, "support.ticket.created", ticketID, "New "+ticketKind+" ticket")
		notifyPushSupportNew(app, ticketID, ownerID, ticketKind, ticketSubject)
	}

	ticket := dropapi.SupportTicket{
		ID:            ticketID,
		Owner:         c.Auth.Id,
		OwnerEmail:    c.Auth.Email(),
		App:           appID,
		AppSlug:       appSlug,
		AppName:       appName,
		Product:       product,
		Kind:          kind,
		Status:        dropapi.SupportStatusOpen,
		Subject:       subject,
		Diagnostics:   diagMap,
		RequestID:     reqID,
		NotifyEmail:   notifyEmail != 0,
		MessageCount:  1,
		LastActor:     "user",
		LastMessageAt: unixISO(now),
		Created:       unixISO(now),
		Updated:       unixISO(now),
	}
	msg := dropapi.SupportMessage{
		ID:          msgID,
		Ticket:      ticketID,
		Author:      c.Auth.Id,
		AuthorEmail: c.Auth.Email(),
		AuthorRole:  authorRole,
		Body:        body,
		Created:     unixISO(now),
	}
	return dropapi.SupportTicketResult{
		Ticket:   ticket,
		Messages: []dropapi.SupportMessage{msg},
	}, nil
}

func supportList(c *Ctx, in *dropapi.SupportListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	if in.All && !c.Admin {
		return nil, Forbidden("Only admins can list all support tickets.")
	}
	status := strings.TrimSpace(in.Status)
	if status != "" && !slices.Contains(supportStatuses, status) {
		return nil, Invalid("status", "status must be open, waiting_on_user, resolved, or closed.")
	}
	kind := strings.TrimSpace(in.Kind)
	if kind != "" && !slices.Contains(supportKinds, kind) {
		return nil, Invalid("kind", "kind must be bug, help, billing, or feature.")
	}

	where := []string{}
	params := dbx.Params{"limit": limit + 1, "offset": offset}
	countWhere := []string{}
	countParams := dbx.Params{}

	if !in.All {
		where = append(where, "owner={:owner}")
		params["owner"] = c.Auth.Id
		countWhere = append(countWhere, "owner={:owner}")
		countParams["owner"] = c.Auth.Id
	}
	if status != "" {
		where = append(where, "status={:status}")
		params["status"] = status
	}
	if kind != "" {
		where = append(where, "kind={:kind}")
		params["kind"] = kind
	}
	if appRef := strings.TrimSpace(in.App); appRef != "" {
		appRec, err := c.findApp(appRef, true)
		if err != nil {
			return nil, err
		}
		where = append(where, "app={:app}")
		params["app"] = appRec.Id
	}

	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var rows []supportTicketRow
	q := "SELECT id, owner, owner_email, app, app_slug, product, kind, status, subject, diagnostics_json, request_id, notify_email, message_count, last_actor, last_message_at, created, updated FROM drop_support_tickets" +
		clause + " ORDER BY updated DESC, id DESC LIMIT {:limit} OFFSET {:offset}"
	if err := c.App.DB().NewQuery(q).Bind(params).All(&rows); err != nil {
		return nil, err
	}

	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	appNames := map[string]string{}
	tickets := make([]dropapi.SupportTicket, 0, len(rows))
	for _, r := range rows {
		t := r.out(c.Admin || r.Owner == c.Auth.Id)
		if t.App != "" {
			t.AppName = lookupAppName(c.App, appNames, t.App)
		}
		tickets = append(tickets, t)
	}

	var countRows []struct {
		Status string `db:"status"`
		N      int    `db:"n"`
	}
	countClause := ""
	if len(countWhere) > 0 {
		countClause = " WHERE " + strings.Join(countWhere, " AND ")
	}
	_ = c.App.DB().NewQuery("SELECT status, COUNT(*) AS n FROM drop_support_tickets" + countClause + " GROUP BY status").
		Bind(countParams).All(&countRows)
	var counts dropapi.SupportCounts
	for _, cr := range countRows {
		switch cr.Status {
		case dropapi.SupportStatusOpen:
			counts.Open = cr.N
		case dropapi.SupportStatusWaitingOnUser:
			counts.WaitingOnUser = cr.N
		case dropapi.SupportStatusResolved:
			counts.Resolved = cr.N
		case dropapi.SupportStatusClosed:
			counts.Closed = cr.N
		}
	}
	return dropapi.SupportListResult{
		Tickets: tickets,
		HasMore: hasMore,
		Counts:  counts,
	}, nil
}

func loadSupportTicket(c *Ctx, id string) (*supportTicketRow, error) {
	id = strings.TrimSpace(id)
	if !recordID.MatchString(id) {
		return nil, NotFound("Support ticket")
	}
	var row supportTicketRow
	err := c.App.DB().NewQuery(`SELECT id, owner, owner_email, app, app_slug, product, kind, status, subject,
		diagnostics_json, request_id, notify_email, message_count, last_actor, last_message_at, created, updated
		FROM drop_support_tickets WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Support ticket")
	}
	if err != nil {
		return nil, err
	}
	if row.Owner != c.Auth.Id && !c.Admin {
		return nil, NotFound("Support ticket")
	}
	return &row, nil
}

func supportGet(c *Ctx, in *dropapi.SupportGetInput) (any, error) {
	row, err := loadSupportTicket(c, in.Ticket)
	if err != nil {
		return nil, err
	}
	msgQuery := "SELECT id, ticket, author, author_email, author_role, body, internal_note, created FROM drop_support_messages WHERE ticket={:ticket}"
	if !c.Admin {
		msgQuery += " AND internal_note=0"
	}
	msgQuery += " ORDER BY created ASC, id ASC"
	var msgRows []supportMessageRow
	if err := c.App.DB().NewQuery(msgQuery).Bind(dbx.Params{"ticket": row.ID}).All(&msgRows); err != nil {
		return nil, err
	}
	msgs := make([]dropapi.SupportMessage, 0, len(msgRows))
	for _, m := range msgRows {
		// Customers see their own email, admins see everyone's email; admin reply shows role without leaking admin personal email to customers.
		showEmail := c.Admin || m.Author == c.Auth.Id
		msgs = append(msgs, m.out(showEmail))
	}

	ticketOut := row.out(c.Admin || row.Owner == c.Auth.Id)
	if ticketOut.App != "" {
		ticketOut.AppName = lookupAppName(c.App, nil, ticketOut.App)
	}
	res := dropapi.SupportTicketResult{
		Ticket:   ticketOut,
		Messages: msgs,
	}
	if c.Admin {
		live := &dropapi.SupportLiveContext{}
		if u, err := c.App.FindRecordById("users", row.Owner); err == nil {
			live.AccountRole = u.GetString("role")
			live.AccountSuspended = u.GetBool("suspended")
		}
		if acct, err := balanceOf(c.App, row.Owner); err == nil {
			live.AccountLimits = &dropapi.SupportAccountLimits{
				AppsCount:        acct.AppsCount,
				AppLimit:         acct.AppLimit,
				UnfundedAppLimit: acct.UnfundedAppLimit,
				FundedAppLimit:   acct.FundedAppLimit,
				AppLimitReached:  acct.AppLimitReached,
				Funded:           isMeteredBilling(c.App) || acct.Balance > 0,
			}
		}
		if row.App != "" {
			if a, err := c.App.FindRecordById("apps", row.App); err == nil {
				live.InstalledVersion = a.GetString("official_version")
				if st, err := appStatusOf(c.App, a, true); err == nil {
					live.AppPhase = st.Phase
					live.AppMessage = st.Message
					live.NodeName = st.Node
				}
			}
		}
		res.LiveContext = live
	}
	return res, nil
}

func supportReply(c *Ctx, in *dropapi.SupportReplyInput) (any, error) {
	row, err := loadSupportTicket(c, in.Ticket)
	if err != nil {
		return nil, err
	}
	body := cleanMultiline(in.Body, supportBodyMaxRunes)
	if body == "" {
		return nil, Invalid("body", "Reply message cannot be empty.")
	}
	if in.InternalNote && !c.Admin {
		return nil, Forbidden("Only admins can add internal notes.")
	}
	nextStatus := row.Status
	if st := strings.TrimSpace(in.Status); st != "" {
		if !c.Admin {
			return nil, Forbidden("Only admins can set a custom ticket status on reply.")
		}
		if !slices.Contains(supportStatuses, st) {
			return nil, Invalid("status", "status must be open, waiting_on_user, resolved, or closed.")
		}
		nextStatus = st
	} else if !c.Admin {
		if row.Status == dropapi.SupportStatusWaitingOnUser || row.Status == dropapi.SupportStatusResolved || row.Status == dropapi.SupportStatusClosed {
			nextStatus = dropapi.SupportStatusOpen
		}
	} else if !in.InternalNote && row.Status == dropapi.SupportStatusOpen {
		nextStatus = dropapi.SupportStatusWaitingOnUser
	}

	// Rate limit non-admin replies.
	if !c.Admin {
		var recentReplies int
		since := time.Now().UTC().Add(-time.Hour).Unix()
		if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_support_messages WHERE author={:author} AND created>={:since}").
			Bind(dbx.Params{"author": c.Auth.Id, "since": since}).Row(&recentReplies); err != nil {
			return nil, err
		}
		if recentReplies >= supportReplyHourlyMax {
			return nil, &dropapi.Error{Status: http.StatusTooManyRequests, Code: dropapi.CodeRateLimited, Message: "Too many replies in the last hour. Please wait a moment."}
		}
	}

	now := time.Now().UTC().Unix()
	msgID := newDropID()
	authorRole := c.Auth.GetString("role")
	if c.Admin {
		authorRole = string(dropapi.RoleAdmin)
	}
	internalInt := 0
	if in.InternalNote {
		internalInt = 1
	}

	if err := waitExec(c.App, `INSERT INTO drop_support_messages(
		id, ticket, author, author_email, author_role, body, internal_note, created
	) VALUES (
		{:id}, {:ticket}, {:author}, {:email}, {:role}, {:body}, {:internal}, {:now}
	)`, dbx.Params{
		"id":       msgID,
		"ticket":   row.ID,
		"author":   c.Auth.Id,
		"email":    c.Auth.Email(),
		"role":     authorRole,
		"body":     body,
		"internal": internalInt,
		"now":      now,
	}); err != nil {
		return nil, err
	}

	lastActor := row.LastActor
	msgCount := row.MessageCount
	lastMsgAt := row.LastMessageAt
	if !in.InternalNote {
		msgCount++
		lastMsgAt = now
		if c.Admin {
			lastActor = "admin"
		} else {
			lastActor = "user"
		}
	}

	if err := waitExec(c.App, `UPDATE drop_support_tickets
		SET status={:status}, message_count={:count}, last_actor={:actor}, last_message_at={:last_msg}, updated={:now}
		WHERE id={:id}`, dbx.Params{
		"status":   nextStatus,
		"count":    msgCount,
		"actor":    lastActor,
		"last_msg": lastMsgAt,
		"now":      now,
		"id":       row.ID,
	}); err != nil {
		return nil, err
	}

	emailQueued := false
	if c.Admin && !in.InternalNote && row.NotifyEmail != 0 && row.OwnerEmail != "" {
		mailID := newDropID()
		if err := waitExec(c.App, `INSERT INTO drop_support_mail(
			id, ticket, message_id, recipient, state, attempts, due, created
		) VALUES (
			{:id}, {:ticket}, {:msg}, {:recipient}, 'queued', 0, {:now}, {:now}
		)`, dbx.Params{
			"id":        mailID,
			"ticket":    row.ID,
			"msg":       msgID,
			"recipient": row.OwnerEmail,
			"now":       now,
		}); err != nil {
			return nil, err
		}
		emailQueued = true
	}

	eventApp, err := existingEventApp(c.App, row.App)
	if err != nil {
		return nil, err
	}
	c.Event(Event{
		App: eventApp,
		Detail: map[string]any{
			"ticket":        row.ID,
			"internal_note": in.InternalNote,
			"status":        nextStatus,
			"email_queued":  emailQueued,
		},
	})
	tid := row.ID
	ownerID := row.Owner
	actorID := c.Auth.Id
	fromAdmin := c.Admin
	ticketSubject := row.Subject
	isInternal := in.InternalNote
	wakeUserReply := !c.Admin
	c.afterCommit = func(app core.App) {
		broadcastSupportChange(app, tid, ownerID, isInternal)
		if wakeUserReply {
			notifyWakeSupport(app, "support.ticket.replied", tid, "User replied to ticket")
		}
		if !isInternal {
			notifyPushSupportReply(app, tid, ownerID, actorID, fromAdmin, ticketSubject)
		}
	}

	row.Status = nextStatus
	row.MessageCount = msgCount
	row.LastActor = lastActor
	row.LastMessageAt = lastMsgAt
	row.Updated = now
	ticketOut := row.out(c.Admin || row.Owner == c.Auth.Id)
	if ticketOut.App != "" {
		ticketOut.AppName = lookupAppName(c.App, nil, ticketOut.App)
	}
	return dropapi.SupportReplyResult{
		Ticket: ticketOut,
		Message: dropapi.SupportMessage{
			ID:           msgID,
			Ticket:       row.ID,
			Author:       c.Auth.Id,
			AuthorEmail:  c.Auth.Email(),
			AuthorRole:   authorRole,
			Body:         body,
			InternalNote: in.InternalNote,
			Created:      unixISO(now),
		},
		EmailQueued: emailQueued,
	}, nil
}

func supportUpdate(c *Ctx, in *dropapi.SupportUpdateInput) (any, error) {
	row, err := loadSupportTicket(c, in.Ticket)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Status) == "" && in.NotifyEmail == nil {
		return nil, Invalid("status", "Provide status or notify_email to update.")
	}
	nextStatus := row.Status
	if st := strings.TrimSpace(in.Status); st != "" {
		if !slices.Contains(supportStatuses, st) {
			return nil, Invalid("status", "status must be open, waiting_on_user, resolved, or closed.")
		}
		if !c.Admin && st != dropapi.SupportStatusClosed && st != dropapi.SupportStatusOpen {
			return nil, Forbidden("You can only close or reopen your ticket.")
		}
		nextStatus = st
	}
	nextNotify := row.NotifyEmail
	if in.NotifyEmail != nil {
		if *in.NotifyEmail {
			nextNotify = 1
		} else {
			nextNotify = 0
		}
	}
	now := time.Now().UTC().Unix()
	if err := waitExec(c.App, `UPDATE drop_support_tickets SET status={:status}, notify_email={:notify}, updated={:now} WHERE id={:id}`,
		dbx.Params{"status": nextStatus, "notify": nextNotify, "now": now, "id": row.ID}); err != nil {
		return nil, err
	}
	eventApp, err := existingEventApp(c.App, row.App)
	if err != nil {
		return nil, err
	}
	c.Event(Event{
		App: eventApp,
		Detail: map[string]any{
			"ticket":       row.ID,
			"status":       nextStatus,
			"notify_email": nextNotify != 0,
		},
	})
	tid, ownerID := row.ID, row.Owner
	c.afterCommit = func(app core.App) {
		broadcastSupportChange(app, tid, ownerID, false)
	}
	row.Status = nextStatus
	row.NotifyEmail = nextNotify
	row.Updated = now
	// Re-fetch messages via supportGet shape.
	return supportGet(c, &dropapi.SupportGetInput{Ticket: row.ID})
}

type supportMailJob struct {
	ID        string `db:"id"`
	Ticket    string `db:"ticket"`
	MessageID string `db:"message_id"`
	Recipient string `db:"recipient"`
	Attempts  int    `db:"attempts"`
}

func deliverSupportMail(app core.App) (bool, error) {
	var job supportMailJob
	err := app.DB().NewQuery(`UPDATE drop_support_mail SET due=unixepoch()+300, attempts=attempts+1
		WHERE id=(SELECT id FROM drop_support_mail WHERE state='queued' AND due<=unixepoch() ORDER BY due,id LIMIT 1)
		RETURNING id, ticket, message_id, recipient, attempts`).One(&job)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var ticket struct {
		Subject     string `db:"subject"`
		NotifyEmail int    `db:"notify_email"`
	}
	err = app.DB().NewQuery("SELECT subject, notify_email FROM drop_support_tickets WHERE id={:id}").
		Bind(dbx.Params{"id": job.Ticket}).One(&ticket)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && ticket.NotifyEmail == 0) {
		return true, waitExec(app, "UPDATE drop_support_mail SET state='cancelled' WHERE id={:id}", dbx.Params{"id": job.ID})
	}
	if err != nil {
		return false, err
	}

	var msg struct {
		Body         string `db:"body"`
		InternalNote int    `db:"internal_note"`
	}
	err = app.DB().NewQuery("SELECT body, internal_note FROM drop_support_messages WHERE id={:id}").
		Bind(dbx.Params{"id": job.MessageID}).One(&msg)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && msg.InternalNote != 0) {
		return true, waitExec(app, "UPDATE drop_support_mail SET state='cancelled' WHERE id={:id}", dbx.Params{"id": job.ID})
	}
	if err != nil {
		return false, err
	}

	if awaitReplica(context.Background(), app, "support_mail") != nil {
		return false, waitExec(app, "UPDATE drop_support_mail SET due=unixepoch()+5, attempts=attempts-1 WHERE id={:id} AND attempts={:n} AND state='queued'",
			dbx.Params{"id": job.ID, "n": job.Attempts})
	}

	base := strings.TrimRight(app.Settings().Meta.AppURL, "/")
	subject, htmlBody, textBody := droppolicy.SupportReplyEmail(base, job.Ticket, ticket.Subject, msg.Body)
	m := &mailer.Message{
		From:    mail.Address{Name: app.Settings().Meta.SenderName, Address: app.Settings().Meta.SenderAddress},
		To:      []mail.Address{{Address: job.Recipient}},
		Subject: subject,
		HTML:    htmlBody,
		Text:    textBody,
	}
	sendErr := app.NewMailClient().Send(m)
	state := "sent"
	if sendErr != nil {
		state = "queued"
		if job.Attempts >= 8 {
			state = "failed"
		}
	}
	delay := min(3600, 15<<min(job.Attempts, 8))
	return true, waitExec(app, "UPDATE drop_support_mail SET state={:state}, due=unixepoch()+{:delay} WHERE id={:id} AND attempts={:n} AND state='queued'",
		dbx.Params{"state": state, "delay": delay, "id": job.ID, "n": job.Attempts})
}

func runSupportMail(ctx context.Context, app core.App) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for range 16 {
				if ctx.Err() != nil {
					return
				}
				did, err := deliverSupportMail(app)
				if err != nil {
					app.Logger().Error("Support mail processing failed")
					break
				}
				if !did {
					break
				}
			}
		case <-prune.C:
			_ = waitExec(app, "DELETE FROM drop_support_mail WHERE state IN ('sent','cancelled') AND created<unixepoch()-2592000", nil)
		}
	}
}
