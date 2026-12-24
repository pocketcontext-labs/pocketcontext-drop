package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

const (
	pushHubStoreKey       = "dropWebPushHub"
	pushQueueSize         = 256
	pushWorkerCount       = 4
	pushMaxConsecutiveErr = 10
	pushRateLimitWindow   = 60 * time.Second
	pushSendTimeout       = 10 * time.Second
)

func init() {
	register("push.status", pushStatus)
	register("push.subscribe", pushSubscribe)
	register("push.unsubscribe", pushUnsubscribe)
	register("push.test", pushTest)
}

type pushSubRow struct {
	ID           string `db:"id"`
	User         string `db:"user"`
	Endpoint     string `db:"endpoint"`
	EndpointHost string `db:"endpoint_host"`
	P256dh       string `db:"p256dh"`
	Auth         string `db:"auth"`
	Label        string `db:"label"`
	TopicsJSON   string `db:"topics_json"`
	Created      int64  `db:"created"`
	Updated      int64  `db:"updated"`
	LastOKAt     int64  `db:"last_ok_at"`
	LastError    string `db:"last_error"`
	FailCount    int    `db:"fail_count"`
}

func (r pushSubRow) topics() []string {
	var list []string
	if strings.TrimSpace(r.TopicsJSON) != "" {
		_ = json.Unmarshal([]byte(r.TopicsJSON), &list)
	}
	if list == nil {
		list = []string{}
	}
	return list
}

func (r pushSubRow) view() dropapi.PushSubscriptionView {
	return dropapi.PushSubscriptionView{
		ID:           r.ID,
		Label:        r.Label,
		EndpointHost: r.EndpointHost,
		Topics:       r.topics(),
		Created:      unixISO(r.Created),
		Updated:      unixISO(r.Updated),
		LastOKAt:     unixISO(r.LastOKAt),
		LastError:    r.LastError,
		FailCount:    r.FailCount,
	}
}

type pushJob struct {
	sub  pushSubRow
	msg  webpush.Message
	opts webpush.SendOptions
}

type pushHub struct {
	mu       sync.Mutex
	started  bool
	closed   bool
	ctx      context.Context
	cancel   context.CancelFunc
	queue    chan pushJob
	wg       sync.WaitGroup
	lastSent map[string]time.Time
	nowFn    func() time.Time
}

func pushHubOf(app core.App) *pushHub {
	return app.Store().GetOrSet(pushHubStoreKey, func() any {
		ctx, cancel := context.WithCancel(context.Background())
		h := &pushHub{
			ctx:      ctx,
			cancel:   cancel,
			queue:    make(chan pushJob, pushQueueSize),
			lastSent: map[string]time.Time{},
			nowFn:    time.Now,
		}
		app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
			h.stop()
			return e.Next()
		})
		return h
	}).(*pushHub)
}

func (h *pushHub) ensureStarted(app core.App) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started || h.closed {
		return
	}
	h.started = true
	for i := 0; i < pushWorkerCount; i++ {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for {
				select {
				case <-h.ctx.Done():
					return
				case job := <-h.queue:
					deliverPushJob(h.ctx, app, job)
				}
			}
		}()
	}
}

func (h *pushHub) stop() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	h.cancel()
	h.mu.Unlock()
	h.wg.Wait()
}

func (h *pushHub) allowRateKey(key string) bool {
	if key == "" {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.nowFn()
	if prev, ok := h.lastSent[key]; ok && now.Sub(prev) < pushRateLimitWindow {
		return false
	}
	// Periodically prune stale keys to keep memory bounded.
	if len(h.lastSent) > 1024 {
		for k, ts := range h.lastSent {
			if now.Sub(ts) >= pushRateLimitWindow {
				delete(h.lastSent, k)
			}
		}
	}
	h.lastSent[key] = now
	return true
}

func (h *pushHub) enqueue(app core.App, job pushJob) bool {
	h.ensureStarted(app)
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		return false
	}
	select {
	case h.queue <- job:
		return true
	default:
		app.Logger().Warn("Drop Web Push queue full, dropping notification", "subscription", job.sub.ID, "host", job.sub.EndpointHost)
		return false
	}
}

func pushClientOf(app core.App) *webpush.Client {
	svc := servicesOf(app)
	if svc.WebPushClient != nil {
		return svc.WebPushClient
	}
	if svc.WebPush == nil {
		return nil
	}
	return &webpush.Client{Config: svc.WebPush}
}

func pushEnabledOf(app core.App) (bool, string) {
	c := pushClientOf(app)
	if c == nil || c.Config == nil || c.Config.PublicKey == "" {
		return false, ""
	}
	return true, c.Config.PublicKey
}

func callerRole(c *Ctx) dropapi.Role {
	if c.Admin {
		return dropapi.RoleAdmin
	}
	if dropapi.Role(c.Auth.GetString("role")) == dropapi.RoleDeveloper {
		return dropapi.RoleDeveloper
	}
	return dropapi.RoleUser
}

func availablePushTopics(role dropapi.Role) []string {
	switch role {
	case dropapi.RoleAdmin:
		return []string{dropapi.PushTopicIncidents, dropapi.PushTopicSupport}
	case dropapi.RoleDeveloper:
		return []string{dropapi.PushTopicInbox, dropapi.PushTopicDoorbell, dropapi.PushTopicIncidents, dropapi.PushTopicSupport}
	default:
		return []string{dropapi.PushTopicInbox, dropapi.PushTopicDoorbell, dropapi.PushTopicSupport}
	}
}

func validatePushTopics(raw []string, role dropapi.Role) ([]string, error) {
	if raw == nil {
		return availablePushTopics(role), nil
	}
	if len(raw) == 0 {
		return nil, Invalid("topics", "Select at least one notification topic.")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		topic := strings.TrimSpace(strings.ToLower(t))
		switch topic {
		case dropapi.PushTopicIncidents:
			if role != dropapi.RoleAdmin && role != dropapi.RoleDeveloper {
				return nil, Forbidden("Only developers and admins can subscribe to incident notifications.")
			}
		case dropapi.PushTopicInbox, dropapi.PushTopicDoorbell:
			if role == dropapi.RoleAdmin {
				return nil, Invalid("topics", "Admins subscribe to incidents and support topics.")
			}
		case dropapi.PushTopicSupport:
		default:
			return nil, Invalid("topics", "Unknown notification topic.")
		}
		if !seen[topic] {
			seen[topic] = true
			out = append(out, topic)
		}
	}
	return out, nil
}

func listUserPushSubs(app core.App, userID string) ([]pushSubRow, error) {
	var rows []pushSubRow
	err := app.DB().NewQuery(`SELECT id, user, endpoint, endpoint_host, p256dh, auth, label, topics_json, created, updated, last_ok_at, last_error, fail_count
		FROM drop_push_subscriptions WHERE user={:u} ORDER BY updated DESC, id DESC`).
		Bind(dbx.Params{"u": userID}).All(&rows)
	return rows, err
}

func pushStatus(c *Ctx, _ *dropapi.MeInput) (any, error) {
	enabled, pubKey := pushEnabledOf(c.App)
	rows, err := listUserPushSubs(c.App, c.Auth.Id)
	if err != nil {
		return nil, err
	}
	subs := make([]dropapi.PushSubscriptionView, 0, len(rows))
	for _, r := range rows {
		subs = append(subs, r.view())
	}
	return dropapi.PushStatusResult{
		Enabled:         enabled,
		PublicKey:       pubKey,
		AvailableTopics: availablePushTopics(callerRole(c)),
		Subscriptions:   subs,
	}, nil
}

func pushSubscribe(c *Ctx, in *dropapi.PushSubscribeInput) (any, error) {
	client := pushClientOf(c.App)
	if client == nil || client.Config == nil {
		return nil, ServiceUnavailable(dropapi.CodePushUnavailable, "Web Push notifications are not configured on this server.")
	}
	label := cleanSingleLine(in.Label, 80)

	// Path A: update topics/label of an existing subscription owned by caller.
	if id := strings.TrimSpace(in.ID); id != "" {
		if strings.TrimSpace(in.Endpoint) != "" || strings.TrimSpace(in.P256dh) != "" || strings.TrimSpace(in.Auth) != "" {
			return nil, Invalid("id", "Provide either id (to update topics/label) or endpoint, p256dh, and auth (to register a device).")
		}
		if !recordID.MatchString(id) {
			return nil, NotFound("Push subscription")
		}
		var row pushSubRow
		err := c.App.DB().NewQuery(`SELECT id, user, endpoint, endpoint_host, p256dh, auth, label, topics_json, created, updated, last_ok_at, last_error, fail_count
			FROM drop_push_subscriptions WHERE id={:id} AND user={:u}`).
			Bind(dbx.Params{"id": id, "u": c.Auth.Id}).One(&row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, NotFound("Push subscription")
		}
		if err != nil {
			return nil, err
		}
		nextTopics := row.topics()
		if in.Topics != nil {
			var terr error
			nextTopics, terr = validatePushTopics(in.Topics, callerRole(c))
			if terr != nil {
				return nil, terr
			}
		}
		nextLabel := row.Label
		if strings.TrimSpace(in.Label) != "" {
			nextLabel = label
		}
		topicsRaw, err := json.Marshal(nextTopics)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC().Unix()
		if err := waitExec(c.App, `UPDATE drop_push_subscriptions SET label={:label}, topics_json={:topics}, updated={:now} WHERE id={:id} AND user={:u}`, dbx.Params{
			"label":  nextLabel,
			"topics": string(topicsRaw),
			"now":    now,
			"id":     row.ID,
			"u":      c.Auth.Id,
		}); err != nil {
			return nil, err
		}
		row.Label = nextLabel
		row.TopicsJSON = string(topicsRaw)
		row.Updated = now
		c.Event(Event{Detail: map[string]any{
			"subscription_id": row.ID,
			"endpoint_host":   row.EndpointHost,
			"topics":          nextTopics,
			"created":         false,
		}})
		return dropapi.PushSubscribeResult{Subscription: row.view(), Created: false}, nil
	}

	// Path B: register or upsert a browser device subscription.
	_, endpointHost, err := webpush.ValidateEndpoint(in.Endpoint, client.AllowUnsafeEndpoints)
	if err != nil {
		if errors.Is(err, webpush.ErrDisallowedHost) {
			return nil, Invalid("endpoint", "Push endpoint host is not a supported browser push service.")
		}
		return nil, Invalid("endpoint", "Enter a valid HTTPS browser push endpoint.")
	}
	cleanEndpoint := strings.TrimSpace(in.Endpoint)
	cleanP256dh, cleanAuth, err := webpush.ValidateSubscriberKeys(in.P256dh, in.Auth)
	if err != nil {
		return nil, Invalid("p256dh", "Invalid browser push encryption keys.")
	}
	topics, err := validatePushTopics(in.Topics, callerRole(c))
	if err != nil {
		return nil, err
	}
	topicsRaw, err := json.Marshal(topics)
	if err != nil {
		return nil, err
	}
	if label == "" {
		label = defaultPushLabel(endpointHost)
	}
	now := time.Now().UTC().Unix()

	var existing pushSubRow
	findErr := c.App.DB().NewQuery(`SELECT id, user, endpoint, endpoint_host, p256dh, auth, label, topics_json, created, updated, last_ok_at, last_error, fail_count
		FROM drop_push_subscriptions WHERE user={:u} AND endpoint={:ep}`).
		Bind(dbx.Params{"u": c.Auth.Id, "ep": cleanEndpoint}).One(&existing)
	if findErr == nil {
		if err := waitExec(c.App, `UPDATE drop_push_subscriptions
			SET endpoint_host={:host}, p256dh={:p256dh}, auth={:auth}, label={:label}, topics_json={:topics},
				updated={:now}, last_error='', fail_count=0
			WHERE id={:id}`, dbx.Params{
			"host":   endpointHost,
			"p256dh": cleanP256dh,
			"auth":   cleanAuth,
			"label":  label,
			"topics": string(topicsRaw),
			"now":    now,
			"id":     existing.ID,
		}); err != nil {
			return nil, err
		}
		existing.EndpointHost = endpointHost
		existing.Label = label
		existing.TopicsJSON = string(topicsRaw)
		existing.Updated = now
		existing.LastError = ""
		existing.FailCount = 0
		c.Event(Event{Detail: map[string]any{
			"subscription_id": existing.ID,
			"endpoint_host":   endpointHost,
			"topics":          topics,
			"created":         false,
		}})
		return dropapi.PushSubscribeResult{Subscription: existing.view(), Created: false}, nil
	}
	if !errors.Is(findErr, sql.ErrNoRows) {
		return nil, findErr
	}

	var count int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_push_subscriptions WHERE user={:u}").
		Bind(dbx.Params{"u": c.Auth.Id}).Row(&count); err != nil {
		return nil, err
	}
	if count >= dropapi.MaxPushSubscriptionsPerUser {
		return nil, Conflict(dropapi.CodePushLimitReached, fmt.Sprintf("You can register at most %d push notification devices per account. Remove an older device first.", dropapi.MaxPushSubscriptionsPerUser))
	}

	id := newDropID()
	if err := waitExec(c.App, `INSERT INTO drop_push_subscriptions(
		id, user, endpoint, endpoint_host, p256dh, auth, label, topics_json, created, updated, last_ok_at, last_error, fail_count
	) VALUES (
		{:id}, {:u}, {:ep}, {:host}, {:p256dh}, {:auth}, {:label}, {:topics}, {:now}, {:now}, 0, '', 0
	)`, dbx.Params{
		"id":     id,
		"u":      c.Auth.Id,
		"ep":     cleanEndpoint,
		"host":   endpointHost,
		"p256dh": cleanP256dh,
		"auth":   cleanAuth,
		"label":  label,
		"topics": string(topicsRaw),
		"now":    now,
	}); err != nil {
		return nil, err
	}
	row := pushSubRow{
		ID:           id,
		User:         c.Auth.Id,
		EndpointHost: endpointHost,
		Label:        label,
		TopicsJSON:   string(topicsRaw),
		Created:      now,
		Updated:      now,
	}
	c.Event(Event{Detail: map[string]any{
		"subscription_id": id,
		"endpoint_host":   endpointHost,
		"topics":          topics,
		"created":         true,
	}})
	return dropapi.PushSubscribeResult{Subscription: row.view(), Created: true}, nil
}

func defaultPushLabel(host string) string {
	switch {
	case strings.HasSuffix(host, ".push.apple.com") || host == "web.push.apple.com":
		return "Apple Safari"
	case host == "fcm.googleapis.com" || strings.HasSuffix(host, ".fcm.googleapis.com"):
		return "Chrome / Chromium"
	case strings.HasSuffix(host, ".push.services.mozilla.com"):
		return "Firefox"
	case strings.HasSuffix(host, ".notify.windows.com"):
		return "Edge / Windows"
	default:
		return "Browser device"
	}
}

func pushUnsubscribe(c *Ctx, in *dropapi.PushUnsubscribeInput) (any, error) {
	id := strings.TrimSpace(in.ID)
	ep := strings.TrimSpace(in.Endpoint)
	if (id == "" && ep == "") || (id != "" && ep != "") {
		return nil, Invalid("id", "Provide either id or endpoint to remove a subscription.")
	}
	var row pushSubRow
	var err error
	if id != "" {
		if !recordID.MatchString(id) {
			return nil, NotFound("Push subscription")
		}
		err = c.App.DB().NewQuery(`SELECT id, user, endpoint_host FROM drop_push_subscriptions WHERE id={:id} AND user={:u}`).
			Bind(dbx.Params{"id": id, "u": c.Auth.Id}).One(&row)
	} else {
		err = c.App.DB().NewQuery(`SELECT id, user, endpoint_host FROM drop_push_subscriptions WHERE endpoint={:ep} AND user={:u}`).
			Bind(dbx.Params{"ep": ep, "u": c.Auth.Id}).One(&row)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Push subscription")
	}
	if err != nil {
		return nil, err
	}
	if err := waitExec(c.App, "DELETE FROM drop_push_subscriptions WHERE id={:id} AND user={:u}", dbx.Params{
		"id": row.ID,
		"u":  c.Auth.Id,
	}); err != nil {
		return nil, err
	}
	c.Event(Event{Detail: map[string]any{
		"subscription_id": row.ID,
		"endpoint_host":   row.EndpointHost,
	}})
	return dropapi.PushUnsubscribeResult{Deleted: true, ID: row.ID}, nil
}

func pushTest(c *Ctx, in *dropapi.PushTestInput) (any, error) {
	client := pushClientOf(c.App)
	if client == nil || client.Config == nil {
		return nil, ServiceUnavailable(dropapi.CodePushUnavailable, "Web Push notifications are not configured on this server.")
	}
	var subs []pushSubRow
	if id := strings.TrimSpace(in.ID); id != "" {
		if !recordID.MatchString(id) {
			return nil, NotFound("Push subscription")
		}
		var row pushSubRow
		err := c.App.DB().NewQuery(`SELECT id, user, endpoint, endpoint_host, p256dh, auth, label, topics_json, created, updated, last_ok_at, last_error, fail_count
			FROM drop_push_subscriptions WHERE id={:id} AND user={:u}`).
			Bind(dbx.Params{"id": id, "u": c.Auth.Id}).One(&row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, NotFound("Push subscription")
		}
		if err != nil {
			return nil, err
		}
		subs = []pushSubRow{row}
	} else {
		var err error
		subs, err = listUserPushSubs(c.App, c.Auth.Id)
		if err != nil {
			return nil, err
		}
		if len(subs) == 0 {
			return nil, NotFound("Push subscription")
		}
	}

	targetURL := "/#/notifications"
	msg := webpush.Message{
		Title: "Drop Test Notification",
		Body:  "Push notifications are working on this device.",
		Tag:   "drop-test",
		URL:   targetURL,
	}

	out := dropapi.PushTestResult{
		Outcomes: make([]dropapi.PushDeliveryOutcome, 0, len(subs)),
	}
	for _, sub := range subs {
		outcome := deliverPushOnce(c.Request.Context(), c.App, client, sub, msg, webpush.SendOptions{
			TTL:     300,
			Urgency: "high",
		})
		out.Outcomes = append(out.Outcomes, outcome)
		if outcome.OK {
			out.Sent++
		} else {
			out.Failed++
			if outcome.Removed {
				out.Removed++
			}
		}
	}
	_ = WriteEvent(c.App, EventRecord{
		Actor:  c.Auth.Id,
		Action: "push.test",
		Detail: map[string]any{
			"sent":    out.Sent,
			"failed":  out.Failed,
			"removed": out.Removed,
		},
	})
	return out, nil
}

func deliverPushJob(parentCtx context.Context, app core.App, job pushJob) {
	client := pushClientOf(app)
	if client == nil || client.Config == nil {
		return
	}
	deliverPushOnce(parentCtx, app, client, job.sub, job.msg, job.opts)
}

func deliverPushOnce(parentCtx context.Context, app core.App, client *webpush.Client, sub pushSubRow, msg webpush.Message, opts webpush.SendOptions) dropapi.PushDeliveryOutcome {
	ctx, cancel := context.WithTimeout(parentCtx, pushSendTimeout)
	defer cancel()

	res, err := client.Send(ctx, webpush.Subscription{
		Endpoint: sub.Endpoint,
		P256dh:   sub.P256dh,
		Auth:     sub.Auth,
	}, msg, opts)
	outcome := dropapi.PushDeliveryOutcome{
		ID:           sub.ID,
		Label:        sub.Label,
		EndpointHost: sub.EndpointHost,
		StatusCode:   res.StatusCode,
	}
	now := time.Now().UTC().Unix()
	if err == nil {
		outcome.OK = true
		_ = waitExec(app, `UPDATE drop_push_subscriptions SET last_ok_at={:now}, last_error='', fail_count=0 WHERE id={:id}`, dbx.Params{
			"now": now,
			"id":  sub.ID,
		})
		return outcome
	}

	errText := cleanSingleLine(err.Error(), 160)
	outcome.Error = errText
	if res.Gone {
		outcome.Removed = true
		_ = waitExec(app, "DELETE FROM drop_push_subscriptions WHERE id={:id}", dbx.Params{"id": sub.ID})
		return outcome
	}

	nextFails := sub.FailCount + 1
	if nextFails >= pushMaxConsecutiveErr {
		outcome.Removed = true
		_ = waitExec(app, "DELETE FROM drop_push_subscriptions WHERE id={:id}", dbx.Params{"id": sub.ID})
		return outcome
	}
	_ = waitExec(app, `UPDATE drop_push_subscriptions SET last_error={:err}, fail_count=fail_count+1 WHERE id={:id}`, dbx.Params{
		"err": errText,
		"id":  sub.ID,
	})
	return outcome
}

// dispatchPushToUsers enqueues msg for every push subscription owned by one of
// userIDs that includes topic.
func dispatchPushToUsers(app core.App, userIDs []string, topic, rateKey string, msg webpush.Message, opts webpush.SendOptions) {
	if app == nil || len(userIDs) == 0 {
		return
	}
	if enabled, _ := pushEnabledOf(app); !enabled {
		return
	}
	hub := pushHubOf(app)
	if !hub.allowRateKey(rateKey) {
		return
	}
	for _, uid := range userIDs {
		subs, err := listUserPushSubs(app, uid)
		if err != nil {
			continue
		}
		for _, sub := range subs {
			if !slices.Contains(sub.topics(), topic) {
				continue
			}
			hub.enqueue(app, pushJob{sub: sub, msg: msg, opts: opts})
		}
	}
}

func activeAdminUserIDs(app core.App, excludeID string) []string {
	users, err := app.FindRecordsByFilter("users", "role = 'admin' && suspended = false", "", 100, 0)
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(users))
	for _, u := range users {
		if excludeID != "" && u.Id == excludeID {
			continue
		}
		ids = append(ids, u.Id)
	}
	return ids
}

func isUnsuspendedUser(app core.App, userID string) bool {
	if userID == "" {
		return false
	}
	u, err := app.FindRecordById("users", userID)
	return err == nil && !u.GetBool("suspended")
}

func activeUserRole(app core.App, userID string) (dropapi.Role, bool) {
	if userID == "" {
		return "", false
	}
	u, err := app.FindRecordById("users", userID)
	if err != nil || u.GetBool("suspended") {
		return "", false
	}
	if isOwner(app, u) || u.GetString("role") == string(dropapi.RoleAdmin) {
		return dropapi.RoleAdmin, true
	}
	if u.GetString("role") == string(dropapi.RoleDeveloper) {
		return dropapi.RoleDeveloper, true
	}
	return dropapi.RoleUser, true
}

// notifyPushIncident sends a Web Push alert to subscribed admins when a new
// platform or catalog incident opens.
func notifyPushIncident(app core.App, incidentID, dedupKey, kind, severity, summary string) {
	if app == nil || dedupKey == "" {
		return
	}
	admins := activeAdminUserIDs(app, "")
	if len(admins) == 0 {
		return
	}
	prefix := "Incident"
	if severity == dropapi.IncidentSeverityCritical {
		prefix = "Critical incident"
	}
	title := fmt.Sprintf("Drop %s: %s", prefix, strings.ReplaceAll(kind, "_", " "))
	targetURL := "/#/admin/incidents"
	if id := strings.TrimSpace(incidentID); id != "" {
		targetURL = "/#/admin/incidents?incident=" + url.QueryEscape(id)
	}
	dispatchPushToUsers(app, admins, dropapi.PushTopicIncidents, "incident:"+dedupKey, webpush.Message{
		Title: cleanSingleLine(title, 120),
		Body:  cleanSingleLine(summary, 280),
		Tag:   "incident-" + cleanSingleLine(dedupKey, 48),
		URL:   targetURL,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}

// notifyPushDeveloperIncident sends a Web Push alert ONLY to the owning
// developer when a new custom-app incident opens (never includes node details).
func notifyPushDeveloperIncident(app core.App, ownerID, incidentID, appSlug, dedupKey, kind, severity, summary string) {
	if app == nil || ownerID == "" || dedupKey == "" {
		return
	}
	role, ok := activeUserRole(app, ownerID)
	if !ok || role != dropapi.RoleDeveloper {
		return
	}
	prefix := "App alert"
	if severity == dropapi.IncidentSeverityCritical {
		prefix = "Critical app alert"
	}
	label := strings.TrimSpace(appSlug)
	title := fmt.Sprintf("%s: %s", prefix, strings.ReplaceAll(kind, "_", " "))
	if label != "" {
		title = fmt.Sprintf("%s (%s): %s", prefix, label, strings.ReplaceAll(kind, "_", " "))
	}
	targetURL := "/#/incidents"
	if id := strings.TrimSpace(incidentID); id != "" {
		targetURL = "/#/incidents?incident=" + url.QueryEscape(id)
	}
	dispatchPushToUsers(app, []string{ownerID}, dropapi.PushTopicIncidents, "dev-incident:"+dedupKey, webpush.Message{
		Title: cleanSingleLine(title, 120),
		Body:  cleanSingleLine(summary, 280),
		Tag:   "dev-incident-" + cleanSingleLine(dedupKey, 44),
		URL:   targetURL,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}

type inboxPushNotice struct {
	Owner    string
	AppID    string
	AppSlug  string
	AppName  string
	NewItems []dropapi.InboxGuestItem
}

// notifyPushInbox sends a Web Push alert to an app's owner (user or developer)
// when new pending approval or needs-attention items arrive in the Action Inbox.
func notifyPushInbox(app core.App, notice inboxPushNotice) {
	if app == nil || notice.Owner == "" || len(notice.NewItems) == 0 {
		return
	}
	role, ok := activeUserRole(app, notice.Owner)
	if !ok || role == dropapi.RoleAdmin {
		return
	}
	appLabel := notice.AppName
	if appLabel == "" {
		appLabel = notice.AppSlug
	}
	if appLabel == "" {
		appLabel = "Drop App"
	}
	first := notice.NewItems[0]
	title := fmt.Sprintf("%s: Action needed", appLabel)
	if len(notice.NewItems) > 1 {
		title = fmt.Sprintf("%s: %d items need attention", appLabel, len(notice.NewItems))
	} else if first.Kind == "approval" {
		title = fmt.Sprintf("%s: Approval requested", appLabel)
	}
	body := first.Title
	if body == "" {
		body = first.Description
	}
	if body == "" {
		body = "Open your Action Inbox to review."
	}
	targetURL := "/#/inbox"
	if notice.AppSlug != "" {
		targetURL = "/#/inbox?app=" + url.QueryEscape(notice.AppSlug)
		if len(notice.NewItems) == 1 && first.ItemID != "" {
			targetURL += "&item=" + url.QueryEscape(first.ItemID)
		}
	} else if len(notice.NewItems) == 1 && first.ItemID != "" {
		targetURL = "/#/inbox?item=" + url.QueryEscape(first.ItemID)
	}
	dispatchPushToUsers(app, []string{notice.Owner}, dropapi.PushTopicInbox, "inbox:"+notice.AppID, webpush.Message{
		Title: cleanSingleLine(title, 120),
		Body:  cleanSingleLine(body, 280),
		Tag:   "inbox-" + notice.AppID,
		URL:   targetURL,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}

// notifyPushDoorbell sends a privacy-safe Web Push alert to an app's owner
// (user or developer) when its guest rings wake_stream_v1 (/_drop/wake).
func notifyPushDoorbell(app core.App, appRec *core.Record, topic string, count int) {
	if app == nil || appRec == nil {
		return
	}
	ownerID := appRec.GetString("owner")
	role, ok := activeUserRole(app, ownerID)
	if !ok || role == dropapi.RoleAdmin {
		return
	}
	if count < 1 {
		count = 1
	}
	appLabel := strings.TrimSpace(appRec.GetString("name"))
	if appLabel == "" {
		appLabel = strings.TrimSpace(appRec.GetString("slug"))
	}
	if appLabel == "" {
		appLabel = "Drop App"
	}
	product := strings.ToLower(strings.TrimSpace(appRec.GetString("official_product")))
	var eventNoun string
	switch product {
	case "forms":
		if count > 1 {
			eventNoun = fmt.Sprintf("%d new form submissions", count)
		} else {
			eventNoun = "New form submission"
		}
	case "sites":
		if count > 1 {
			eventNoun = fmt.Sprintf("%d new site events", count)
		} else {
			eventNoun = "New site activity"
		}
	case "crew":
		if count > 1 {
			eventNoun = fmt.Sprintf("%d new workspace updates", count)
		} else {
			eventNoun = "New workspace activity"
		}
	default:
		if count > 1 {
			eventNoun = fmt.Sprintf("%d new app events", count)
		} else {
			eventNoun = "New app activity"
		}
	}
	title := fmt.Sprintf("%s: %s", appLabel, eventNoun)
	body := "Your app rang its doorbell. Open Drop to check."
	if cleanTopic := cleanSingleLine(topic, 64); cleanTopic != "" {
		body = fmt.Sprintf("Doorbell activity on %q. Open Drop to check.", cleanTopic)
	}
	dispatchPushToUsers(app, []string{ownerID}, dropapi.PushTopicDoorbell, "doorbell:"+appRec.Id, webpush.Message{
		Title: cleanSingleLine(title, 120),
		Body:  cleanSingleLine(body, 280),
		Tag:   "doorbell-" + appRec.Id,
		URL:   "/#/apps/" + appRec.Id,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}

// notifyPushSupportNew notifies subscribed admins when a new support ticket opens.
func notifyPushSupportNew(app core.App, ticketID, authorID, kind, subject string) {
	if app == nil || ticketID == "" {
		return
	}
	admins := activeAdminUserIDs(app, authorID)
	if len(admins) == 0 {
		return
	}
	title := fmt.Sprintf("New %s ticket", kind)
	dispatchPushToUsers(app, admins, dropapi.PushTopicSupport, "support:new:"+ticketID, webpush.Message{
		Title: cleanSingleLine(title, 120),
		Body:  cleanSingleLine(subject, 280),
		Tag:   "support-" + ticketID,
		URL:   "/#/admin/support/" + ticketID,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}

// notifyPushSupportReply notifies subscribed admins (on user reply) or the
// ticket owner (on public admin reply). Never called for internal notes.
func notifyPushSupportReply(app core.App, ticketID, ownerID, actorID string, fromAdmin bool, subject string) {
	if app == nil || ticketID == "" {
		return
	}
	if fromAdmin {
		if ownerID == "" || ownerID == actorID || !isUnsuspendedUser(app, ownerID) {
			return
		}
		dispatchPushToUsers(app, []string{ownerID}, dropapi.PushTopicSupport, "support:reply:admin:"+ticketID, webpush.Message{
			Title: "Support replied to your ticket",
			Body:  cleanSingleLine(subject, 280),
			Tag:   "support-" + ticketID,
			URL:   "/#/support/" + ticketID,
		}, webpush.SendOptions{
			TTL:     86400,
			Urgency: "high",
		})
		return
	}
	admins := activeAdminUserIDs(app, actorID)
	if len(admins) == 0 {
		return
	}
	dispatchPushToUsers(app, admins, dropapi.PushTopicSupport, "support:reply:user:"+ticketID, webpush.Message{
		Title: "Customer replied to support ticket",
		Body:  cleanSingleLine(subject, 280),
		Tag:   "support-" + ticketID,
		URL:   "/#/admin/support/" + ticketID,
	}, webpush.SendOptions{
		TTL:     86400,
		Urgency: "high",
	})
}
