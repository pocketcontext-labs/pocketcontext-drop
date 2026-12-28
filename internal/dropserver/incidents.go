package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	incidentWakeCooldownSeconds = 1800 // 30 minutes cooldown between wake rings for the same active incident
	httpMetricsFlushInterval    = 5 * time.Minute
	httpMetricsStateKey         = "dropHTTPMetricsState"
)

var incidentStatuses = []string{
	dropapi.IncidentStatusOpen,
	dropapi.IncidentStatusAcknowledged,
	dropapi.IncidentStatusResolved,
}

var degradedAppPhases = []string{"failed", "unhealthy", "staging_failed", "secret_failed"}

func init() {
	register("incident.list", incidentList)
	register("incident.update", incidentUpdate)
}

type incidentInput struct {
	DedupKey       string
	Origin         string
	Owner          string
	Kind           string
	Severity       string
	App            string
	AppSlug        string
	AppName        string
	Product        string
	ProductVersion string
	Node           string
	NodeName       string
	Summary        string
	Detail         map[string]any
}

func appIncidentOrigin(appRec *core.Record) (origin, owner string) {
	if appRec == nil {
		return dropapi.IncidentOriginPlatform, ""
	}
	owner = appRec.GetString("owner")
	if appRec.GetBool("developer_private") {
		return dropapi.IncidentOriginCustom, owner
	}
	return dropapi.IncidentOriginCatalog, owner
}

func appIncidentLabel(appRec *core.Record) string {
	if appRec == nil {
		return ""
	}
	if name := strings.TrimSpace(appRec.GetString("name")); name != "" {
		return name
	}
	return strings.TrimSpace(appRec.GetString("slug"))
}

func lookupAppName(app core.App, cache map[string]string, appID string) string {
	appID = strings.TrimSpace(appID)
	if app == nil || appID == "" {
		return ""
	}
	if cache != nil {
		if name, ok := cache[appID]; ok {
			return name
		}
	}
	var name string
	if appRec, err := app.FindRecordById("apps", appID); err == nil {
		name = strings.TrimSpace(appRec.GetString("name"))
	}
	if cache != nil {
		cache[appID] = name
	}
	return name
}

func isSlugTokenChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func replaceAppSlugInSummary(summary, slug, name string) string {
	slug = strings.TrimSpace(slug)
	name = strings.TrimSpace(name)
	if summary == "" || slug == "" || name == "" || slug == name {
		return summary
	}
	var b strings.Builder
	b.Grow(len(summary))
	i := 0
	for i < len(summary) {
		idx := strings.Index(summary[i:], slug)
		if idx < 0 {
			b.WriteString(summary[i:])
			break
		}
		start := i + idx
		end := start + len(slug)
		beforeOK := start == 0 || !isSlugTokenChar(summary[start-1])
		afterOK := end == len(summary) || !isSlugTokenChar(summary[end])
		if beforeOK && afterOK {
			b.WriteString(summary[i:start])
			b.WriteString(name)
			i = end
		} else {
			b.WriteString(summary[i : start+1])
			i = start + 1
		}
	}
	return b.String()
}

type incidentRow struct {
	ID             string `db:"id"`
	DedupKey       string `db:"dedup_key"`
	Origin         string `db:"origin"`
	Owner          string `db:"owner"`
	Kind           string `db:"kind"`
	Severity       string `db:"severity"`
	Status         string `db:"status"`
	App            string `db:"app"`
	AppSlug        string `db:"app_slug"`
	Product        string `db:"product"`
	ProductVersion string `db:"product_version"`
	Node           string `db:"node"`
	NodeName       string `db:"node_name"`
	Summary        string `db:"summary"`
	DetailJSON     string `db:"detail_json"`
	Count          int    `db:"count"`
	FirstSeen      int64  `db:"first_seen"`
	LastSeen       int64  `db:"last_seen"`
	LastWokeAt     int64  `db:"last_woke_at"`
	AckBy          string `db:"ack_by"`
	AckAt          int64  `db:"ack_at"`
	ResolvedBy     string `db:"resolved_by"`
	ResolvedAt     int64  `db:"resolved_at"`
}

func (r incidentRow) out() dropapi.Incident {
	var detail map[string]any
	if strings.TrimSpace(r.DetailJSON) != "" && r.DetailJSON != "{}" {
		_ = json.Unmarshal([]byte(r.DetailJSON), &detail)
	}
	origin := r.Origin
	if origin == "" {
		origin = dropapi.IncidentOriginPlatform
	}
	return dropapi.Incident{
		ID:             r.ID,
		DedupKey:       r.DedupKey,
		Origin:         origin,
		Owner:          r.Owner,
		Kind:           r.Kind,
		Severity:       r.Severity,
		Status:         r.Status,
		App:            r.App,
		AppSlug:        r.AppSlug,
		Product:        r.Product,
		ProductVersion: r.ProductVersion,
		Node:           r.Node,
		NodeName:       r.NodeName,
		Summary:        r.Summary,
		Detail:         detail,
		Count:          r.Count,
		FirstSeen:      unixISO(r.FirstSeen),
		LastSeen:       unixISO(r.LastSeen),
		AckBy:          r.AckBy,
		AckAt:          unixISO(r.AckAt),
		ResolvedBy:     r.ResolvedBy,
		ResolvedAt:     unixISO(r.ResolvedAt),
	}
}

func sanitizeIncidentForDeveloper(inc dropapi.Incident) dropapi.Incident {
	inc.Node = ""
	inc.NodeName = ""
	inc.OwnerEmail = ""
	if len(inc.Detail) > 0 {
		cleaned := make(map[string]any, len(inc.Detail))
		for k, v := range inc.Detail {
			if k == "node" || k == "node_name" {
				continue
			}
			cleaned[k] = v
		}
		inc.Detail = cleaned
	}
	return inc
}

// recordIncident upserts an active incident by dedup_key and rings the admin
// wake doorbell/webhook on new incidents or after the cooldown window.
func recordIncident(app core.App, in incidentInput) {
	if app == nil || strings.TrimSpace(in.DedupKey) == "" || strings.TrimSpace(in.Kind) == "" {
		return
	}
	severity := in.Severity
	if severity != dropapi.IncidentSeverityCritical {
		severity = dropapi.IncidentSeverityWarning
	}
	summary := cleanSingleLine(in.Summary, 300)
	if summary == "" {
		summary = in.Kind
	}
	detailJSON := "{}"
	if len(in.Detail) > 0 {
		if raw, err := json.Marshal(in.Detail); err == nil && len(raw) <= 8192 {
			detailJSON = string(raw)
		}
	}
	origin := strings.TrimSpace(in.Origin)
	owner := strings.TrimSpace(in.Owner)
	appName := strings.TrimSpace(in.AppName)
	if (origin == "" || appName == "") && in.App != "" {
		if appRec, err := app.FindRecordById("apps", in.App); err == nil {
			if origin == "" {
				origin, owner = appIncidentOrigin(appRec)
			}
			if appName == "" {
				appName = strings.TrimSpace(appRec.GetString("name"))
			}
		} else if origin == "" {
			var del struct {
				Owner   string `db:"owner"`
				Private bool   `db:"developer_private"`
			}
			if derr := app.DB().NewQuery("SELECT owner, developer_private FROM drop_app_deletions WHERE app={:app}").
				Bind(dbx.Params{"app": in.App}).One(&del); derr == nil {
				owner = del.Owner
				if del.Private {
					origin = dropapi.IncidentOriginCustom
				} else {
					origin = dropapi.IncidentOriginCatalog
				}
			} else {
				origin = dropapi.IncidentOriginCatalog
			}
		}
	}
	switch origin {
	case dropapi.IncidentOriginPlatform, dropapi.IncidentOriginCatalog, dropapi.IncidentOriginCustom:
	default:
		origin = dropapi.IncidentOriginPlatform
	}
	shouldNotifyAdmin := origin != dropapi.IncidentOriginCustom

	now := time.Now().UTC().Unix()
	var wokeID string
	var wokeEvent string
	var changedID string
	var openedNew bool

	err := app.RunInTransaction(func(tx core.App) error {
		var existing struct {
			ID         string `db:"id"`
			Status     string `db:"status"`
			LastWokeAt int64  `db:"last_woke_at"`
		}
		err := tx.DB().NewQuery("SELECT id, status, last_woke_at FROM drop_incidents WHERE dedup_key={:key} AND status != 'resolved' LIMIT 1").
			Bind(dbx.Params{"key": in.DedupKey}).One(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			id := newDropID()
			initialWoke := int64(0)
			if shouldNotifyAdmin {
				initialWoke = now
			}
			if err := waitExec(tx, `INSERT INTO drop_incidents(
				id, dedup_key, origin, owner, kind, severity, status, app, app_slug, product, product_version,
				node, node_name, summary, detail_json, count, first_seen, last_seen, last_woke_at
			) VALUES (
				{:id}, {:key}, {:origin}, {:owner}, {:kind}, {:sev}, 'open', {:app}, {:slug}, {:product}, {:ver},
				{:node}, {:node_name}, {:summary}, {:detail}, 1, {:now}, {:now}, {:woke}
			)`, dbx.Params{
				"id":        id,
				"key":       in.DedupKey,
				"origin":    origin,
				"owner":     owner,
				"kind":      in.Kind,
				"sev":       severity,
				"app":       in.App,
				"slug":      in.AppSlug,
				"product":   in.Product,
				"ver":       in.ProductVersion,
				"node":      in.Node,
				"node_name": in.NodeName,
				"summary":   summary,
				"detail":    detailJSON,
				"now":       now,
				"woke":      initialWoke,
			}); err != nil {
				return err
			}
			changedID = id
			openedNew = true
			if shouldNotifyAdmin {
				wokeID = id
				wokeEvent = "incident.opened"
			}
			return nil
		}
		if err != nil {
			return err
		}
		changedID = existing.ID
		shouldWake := shouldNotifyAdmin && existing.Status == dropapi.IncidentStatusOpen && now-existing.LastWokeAt >= incidentWakeCooldownSeconds
		nextWoke := existing.LastWokeAt
		if shouldWake {
			nextWoke = now
			wokeID = existing.ID
			wokeEvent = "incident.updated"
		}
		return waitExec(tx, `UPDATE drop_incidents
			SET severity=CASE WHEN severity='critical' OR {:sev}='critical' THEN 'critical' ELSE 'warning' END,
				origin={:origin},
				owner=CASE WHEN {:owner} != '' THEN {:owner} ELSE owner END,
				summary={:summary}, detail_json={:detail}, count=count+1, last_seen={:now}, last_woke_at={:woke}
			WHERE id={:id}`, dbx.Params{
			"sev":     severity,
			"origin":  origin,
			"owner":   owner,
			"summary": summary,
			"detail":  detailJSON,
			"now":     now,
			"woke":    nextWoke,
			"id":      existing.ID,
		})
	})
	if err != nil {
		app.Logger().Error("Failed to record incident", "kind", in.Kind, "error", err.Error())
		return
	}
	if changedID != "" {
		broadcastIncidentChange(app, changedID, origin, owner)
	}
	if wokeID != "" && shouldNotifyAdmin {
		notifyWakeIncident(app, wokeEvent, wokeID, in.Kind+": "+severity)
		if wokeEvent == "incident.opened" {
			notifyPushIncident(app, changedID, in.DedupKey, in.Kind, severity, summary)
		}
	} else if openedNew && origin == dropapi.IncidentOriginCustom && owner != "" {
		pushLabel := appName
		if pushLabel == "" {
			pushLabel = in.AppSlug
		}
		notifyPushDeveloperIncident(app, owner, changedID, pushLabel, in.DedupKey, in.Kind, severity, summary)
	}
}

func resolveIncidentByKey(app core.App, dedupKey, by string) {
	if app == nil || strings.TrimSpace(dedupKey) == "" {
		return
	}
	var existing struct {
		ID     string `db:"id"`
		Origin string `db:"origin"`
		Owner  string `db:"owner"`
	}
	if err := app.DB().NewQuery("SELECT id, origin, owner FROM drop_incidents WHERE dedup_key={:key} AND status != 'resolved' LIMIT 1").
		Bind(dbx.Params{"key": dedupKey}).One(&existing); err != nil {
		return
	}
	now := time.Now().UTC().Unix()
	if err := waitExec(app, `UPDATE drop_incidents
		SET status='resolved', resolved_by={:by}, resolved_at={:now}
		WHERE id={:id} AND status != 'resolved'`, dbx.Params{
		"by":  by,
		"now": now,
		"id":  existing.ID,
	}); err == nil {
		broadcastIncidentChange(app, existing.ID, existing.Origin, existing.Owner)
	}
}

func incidentList(c *Ctx, in *dropapi.IncidentListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	status := strings.TrimSpace(in.Status)
	if status != "" && !slices.Contains(incidentStatuses, status) {
		return nil, Invalid("status", "status must be open, acknowledged, or resolved.")
	}
	originFilter := strings.TrimSpace(in.Origin)
	where := []string{}
	params := dbx.Params{"limit": limit + 1, "offset": offset}
	if c.Admin {
		switch originFilter {
		case "", dropapi.IncidentOriginFilterManaged:
			where = append(where, "origin != 'custom'")
		case dropapi.IncidentOriginFilterCustom:
			where = append(where, "origin = 'custom'")
		case dropapi.IncidentOriginFilterAll:
		case dropapi.IncidentOriginPlatform, dropapi.IncidentOriginCatalog:
			where = append(where, "origin = {:origin}")
			params["origin"] = originFilter
		default:
			return nil, Invalid("origin", "origin must be managed, custom, all, platform, or catalog.")
		}
	} else {
		if strings.TrimSpace(in.Node) != "" {
			return nil, Forbidden("Only admins filter incidents by node.")
		}
		if originFilter != "" && originFilter != dropapi.IncidentOriginCustom {
			return nil, Forbidden("Builders can only inspect incidents for their own custom apps.")
		}
		where = append(where, "origin = 'custom' AND owner = {:owner}")
		params["owner"] = c.Auth.Id
	}
	if status != "" {
		where = append(where, "status={:status}")
		params["status"] = status
	}
	if kind := strings.TrimSpace(in.Kind); kind != "" {
		where = append(where, "kind={:kind}")
		params["kind"] = kind
	}
	if appRef := strings.TrimSpace(in.App); appRef != "" {
		appRec, err := c.findApp(appRef, false)
		if err != nil {
			return nil, err
		}
		where = append(where, "app={:app}")
		params["app"] = appRec.Id
	}
	if c.Admin {
		if nodeRef := strings.TrimSpace(in.Node); nodeRef != "" {
			where = append(where, "(node={:node} OR node_name={:node})")
			params["node"] = nodeRef
		}
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var rows []incidentRow
	q := `SELECT id, dedup_key, origin, owner, kind, severity, status, app, app_slug, product, product_version,
		node, node_name, summary, detail_json, count, first_seen, last_seen, last_woke_at,
		ack_by, ack_at, resolved_by, resolved_at
		FROM drop_incidents` + clause + " ORDER BY CASE status WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END, last_seen DESC, id DESC LIMIT {:limit} OFFSET {:offset}"
	if err := c.App.DB().NewQuery(q).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	emails := map[string]string{}
	appNames := map[string]string{}
	out := make([]dropapi.Incident, 0, len(rows))
	for _, r := range rows {
		inc := r.out()
		if inc.App != "" {
			if name := lookupAppName(c.App, appNames, inc.App); name != "" {
				inc.AppName = name
				inc.Summary = replaceAppSlugInSummary(inc.Summary, inc.AppSlug, name)
			}
		}
		if c.Admin && inc.Owner != "" {
			email, known := emails[inc.Owner]
			if !known {
				if u, err := c.App.FindRecordById("users", inc.Owner); err == nil {
					email = u.Email()
				}
				emails[inc.Owner] = email
			}
			inc.OwnerEmail = email
		} else if !c.Admin {
			inc = sanitizeIncidentForDeveloper(inc)
		}
		out = append(out, inc)
	}

	var summary dropapi.IncidentSummary
	if c.Admin {
		var statusCounts []struct {
			Origin   string `db:"origin"`
			Status   string `db:"status"`
			Severity string `db:"severity"`
			Kind     string `db:"kind"`
			N        int    `db:"n"`
		}
		_ = c.App.DB().NewQuery("SELECT origin, status, severity, kind, COUNT(*) AS n FROM drop_incidents GROUP BY origin, status, severity, kind").All(&statusCounts)
		for _, sc := range statusCounts {
			if sc.Origin == dropapi.IncidentOriginCustom {
				switch sc.Status {
				case dropapi.IncidentStatusOpen:
					summary.CustomOpen += sc.N
					if sc.Severity == dropapi.IncidentSeverityCritical {
						summary.CustomCritical += sc.N
					}
				case dropapi.IncidentStatusAcknowledged:
					summary.CustomAcknowledged += sc.N
				case dropapi.IncidentStatusResolved:
					summary.CustomResolved += sc.N
				}
				continue
			}
			switch sc.Status {
			case dropapi.IncidentStatusOpen:
				summary.Open += sc.N
				if sc.Severity == dropapi.IncidentSeverityCritical {
					summary.Critical += sc.N
				}
				if isStorageAlertKind(sc.Kind) {
					summary.StorageAlerts += sc.N
				}
				if isPlatformAlertKind(sc.Kind) {
					summary.PlatformAlerts += sc.N
				}
			case dropapi.IncidentStatusAcknowledged:
				summary.Acknowledged += sc.N
			case dropapi.IncidentStatusResolved:
				summary.Resolved += sc.N
			}
		}
		// Live counts of offline active/draining nodes and degraded catalog/managed apps.
		state := agentStateOf(c.App)
		now := state.clock()
		if nodes, err := c.App.FindAllRecords(dropapi.NodeCollection); err == nil {
			for _, n := range nodes {
				if n.GetString("state") != dropapi.NodeDisabled && !online(state, n, now) {
					summary.OfflineNodes++
				}
			}
		}
		_ = c.App.DB().NewQuery(`SELECT COUNT(*) FROM node_reports nr
			JOIN apps a ON a.id = nr.app
			WHERE nr.phase IN ('failed','unhealthy','staging_failed','secret_failed') AND NOT a.developer_private`).Row(&summary.DegradedApps)
		since24h := time.Now().UTC().Add(-24 * time.Hour).Unix()
		_ = c.App.DB().NewQuery(`SELECT COALESCE(SUM(m.status_5xx), 0) FROM drop_app_http_metrics m
			JOIN apps a ON a.id = m.app
			WHERE m.hour >= {:since} AND NOT a.developer_private`).
			Bind(dbx.Params{"since": since24h}).Row(&summary.RecentHTTP5xx)
	} else {
		var statusCounts []struct {
			Status   string `db:"status"`
			Severity string `db:"severity"`
			Kind     string `db:"kind"`
			N        int    `db:"n"`
		}
		_ = c.App.DB().NewQuery("SELECT status, severity, kind, COUNT(*) AS n FROM drop_incidents WHERE origin='custom' AND owner={:owner} GROUP BY status, severity, kind").
			Bind(dbx.Params{"owner": c.Auth.Id}).All(&statusCounts)
		for _, sc := range statusCounts {
			switch sc.Status {
			case dropapi.IncidentStatusOpen:
				summary.Open += sc.N
				if sc.Severity == dropapi.IncidentSeverityCritical {
					summary.Critical += sc.N
				}
				if isStorageAlertKind(sc.Kind) {
					summary.StorageAlerts += sc.N
				}
				if isPlatformAlertKind(sc.Kind) {
					summary.PlatformAlerts += sc.N
				}
			case dropapi.IncidentStatusAcknowledged:
				summary.Acknowledged += sc.N
			case dropapi.IncidentStatusResolved:
				summary.Resolved += sc.N
			}
		}
		_ = c.App.DB().NewQuery(`SELECT COUNT(*) FROM node_reports nr
			JOIN apps a ON a.id = nr.app
			WHERE nr.phase IN ('failed','unhealthy','staging_failed','secret_failed') AND a.developer_private = 1 AND a.owner = {:owner}`).
			Bind(dbx.Params{"owner": c.Auth.Id}).Row(&summary.DegradedApps)
		since24h := time.Now().UTC().Add(-24 * time.Hour).Unix()
		_ = c.App.DB().NewQuery(`SELECT COALESCE(SUM(m.status_5xx), 0) FROM drop_app_http_metrics m
			JOIN apps a ON a.id = m.app
			WHERE m.hour >= {:since} AND a.developer_private = 1 AND a.owner = {:owner}`).
			Bind(dbx.Params{"since": since24h, "owner": c.Auth.Id}).Row(&summary.RecentHTTP5xx)
	}

	return dropapi.IncidentListResult{
		Incidents: out,
		HasMore:   hasMore,
		Summary:   summary,
	}, nil
}

func incidentUpdate(c *Ctx, in *dropapi.IncidentUpdateInput) (any, error) {
	id := strings.TrimSpace(in.Incident)
	if !recordID.MatchString(id) {
		return nil, NotFound("Incident")
	}
	status := strings.TrimSpace(in.Status)
	if !slices.Contains(incidentStatuses, status) {
		return nil, Invalid("status", "status must be open, acknowledged, or resolved.")
	}
	var row incidentRow
	err := c.App.DB().NewQuery(`SELECT id, dedup_key, origin, owner, kind, severity, status, app, app_slug, product, product_version,
		node, node_name, summary, detail_json, count, first_seen, last_seen, last_woke_at,
		ack_by, ack_at, resolved_by, resolved_at
		FROM drop_incidents WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Incident")
	}
	if err != nil {
		return nil, err
	}
	if !c.Admin && (row.Origin != dropapi.IncidentOriginCustom || row.Owner != c.Auth.Id) {
		return nil, NotFound("Incident")
	}
	now := time.Now().UTC().Unix()
	ackBy, ackAt := row.AckBy, row.AckAt
	resBy, resAt := row.ResolvedBy, row.ResolvedAt
	switch status {
	case dropapi.IncidentStatusAcknowledged:
		ackBy, ackAt = c.Auth.Email(), now
	case dropapi.IncidentStatusResolved:
		resBy, resAt = c.Auth.Email(), now
	case dropapi.IncidentStatusOpen:
		resBy, resAt = "", 0
	}
	if err := waitExec(c.App, `UPDATE drop_incidents
		SET status={:status}, ack_by={:ack_by}, ack_at={:ack_at}, resolved_by={:res_by}, resolved_at={:res_at}
		WHERE id={:id}`, dbx.Params{
		"status": status,
		"ack_by": ackBy,
		"ack_at": ackAt,
		"res_by": resBy,
		"res_at": resAt,
		"id":     row.ID,
	}); err != nil {
		return nil, err
	}
	eventApp, err := existingEventApp(c.App, row.App)
	if err != nil {
		return nil, err
	}
	c.Event(Event{
		App: eventApp,
		Detail: map[string]any{
			"incident": row.ID,
			"kind":     row.Kind,
			"status":   status,
		},
	})
	incID, incOrigin, incOwner := row.ID, row.Origin, row.Owner
	c.afterCommit = func(app core.App) {
		broadcastIncidentChange(app, incID, incOrigin, incOwner)
	}
	row.Status, row.AckBy, row.AckAt, row.ResolvedBy, row.ResolvedAt = status, ackBy, ackAt, resBy, resAt
	out := row.out()
	if out.App != "" {
		if name := lookupAppName(c.App, nil, out.App); name != "" {
			out.AppName = name
			out.Summary = replaceAppSlugInSummary(out.Summary, out.AppSlug, name)
		}
	}
	if c.Admin && out.Owner != "" {
		if u, err := c.App.FindRecordById("users", out.Owner); err == nil {
			out.OwnerEmail = u.Email()
		}
	} else if !c.Admin {
		out = sanitizeIncidentForDeveloper(out)
	}
	return dropapi.IncidentResult{Incident: out}, nil
}

// httpMetricsTracker keeps monotonic per-app HTTP counters in memory so idle
// apps with zero 5xx errors do not cause extra SQLite writes on every 30s report.
type httpMetricsCursor struct {
	deploymentID string
	seq          int64
	total        int64
	status4xx    int64
	status5xx    int64
	status50234  int64
	flushedAt    time.Time
}

type httpMetricsState struct {
	mu      sync.Mutex
	cursors map[string]*httpMetricsCursor
}

func httpMetricsStateOf(app core.App) *httpMetricsState {
	return app.Store().GetOrSet(httpMetricsStateKey, func() any {
		return &httpMetricsState{cursors: map[string]*httpMetricsCursor{}}
	}).(*httpMetricsState)
}

func observeHTTPMetrics(app core.App, node *core.Record, appRec *core.Record, m *dropapi.AppHTTPMetrics, now time.Time) {
	if m == nil || m.Total == 0 {
		return
	}
	st := httpMetricsStateOf(app)
	st.mu.Lock()
	cur := st.cursors[appRec.Id]
	if cur == nil {
		var stored struct {
			DeploymentID string `db:"deployment_id"`
			Seq          int64  `db:"seq"`
			Total        int64  `db:"total"`
			Status4xx    int64  `db:"status_4xx"`
			Status5xx    int64  `db:"status_5xx"`
			Status50234  int64  `db:"status_502_503_504"`
			Updated      int64  `db:"updated"`
		}
		if err := app.DB().NewQuery(`SELECT deployment_id, seq, total, status_4xx, status_5xx, status_502_503_504, updated
			FROM drop_app_http_cursors WHERE app={:app}`).
			Bind(dbx.Params{"app": appRec.Id}).One(&stored); err == nil {
			cur = &httpMetricsCursor{
				deploymentID: stored.DeploymentID,
				seq:          stored.Seq,
				total:        stored.Total,
				status4xx:    stored.Status4xx,
				status5xx:    stored.Status5xx,
				status50234:  stored.Status50234,
				flushedAt:    time.Unix(stored.Updated, 0).UTC(),
			}
			st.cursors[appRec.Id] = cur
		}
	}
	var dTotal, d4xx, d5xx, d50234 int64
	if cur == nil || cur.deploymentID != m.DeploymentID || m.Seq < cur.seq || m.Total < cur.total {
		dTotal = m.Total
		d4xx = m.Status4xx
		d5xx = m.Status5xx
		d50234 = m.Status502_503_504
		cur = &httpMetricsCursor{deploymentID: m.DeploymentID}
		st.cursors[appRec.Id] = cur
	} else if m.Seq > cur.seq {
		dTotal = max(int64(0), m.Total-cur.total)
		d4xx = max(int64(0), m.Status4xx-cur.status4xx)
		d5xx = max(int64(0), m.Status5xx-cur.status5xx)
		d50234 = max(int64(0), m.Status502_503_504-cur.status50234)
	}
	shouldFlush := d5xx > 0 || (dTotal > 0 && (cur.flushedAt.IsZero() || now.Sub(cur.flushedAt) >= httpMetricsFlushInterval))
	if !shouldFlush {
		st.mu.Unlock()
		return
	}
	cur.seq = m.Seq
	cur.total = m.Total
	cur.status4xx = m.Status4xx
	cur.status5xx = m.Status5xx
	cur.status50234 = m.Status502_503_504
	cur.flushedAt = now
	st.mu.Unlock()

	nowUnix := now.UTC().Unix()
	_ = waitExec(app, `INSERT INTO drop_app_http_cursors(
		app, deployment_id, seq, total, status_4xx, status_5xx, status_502_503_504, updated
	) VALUES (
		{:app}, {:dep}, {:seq}, {:total}, {:s4}, {:s5}, {:s502}, {:now}
	) ON CONFLICT(app) DO UPDATE SET
		deployment_id=excluded.deployment_id,
		seq=excluded.seq,
		total=excluded.total,
		status_4xx=excluded.status_4xx,
		status_5xx=excluded.status_5xx,
		status_502_503_504=excluded.status_502_503_504,
		updated=excluded.updated`, dbx.Params{
		"app":   appRec.Id,
		"dep":   m.DeploymentID,
		"seq":   m.Seq,
		"total": m.Total,
		"s4":    m.Status4xx,
		"s5":    m.Status5xx,
		"s502":  m.Status502_503_504,
		"now":   nowUnix,
	})

	hour := (nowUnix / 3600) * 3600
	product := appRec.GetString("official_product")
	version := appRec.GetString("official_version")
	_ = waitExec(app, `INSERT INTO drop_app_http_metrics(
		app, hour, product, product_version, total, status_4xx, status_5xx, status_502_503_504, updated
	) VALUES (
		{:app}, {:hour}, {:product}, {:ver}, {:total}, {:s4}, {:s5}, {:s502}, {:now}
	) ON CONFLICT(app, hour) DO UPDATE SET
		product=excluded.product,
		product_version=excluded.product_version,
		total=total+excluded.total,
		status_4xx=status_4xx+excluded.status_4xx,
		status_5xx=status_5xx+excluded.status_5xx,
		status_502_503_504=status_502_503_504+excluded.status_502_503_504,
		updated=excluded.updated`, dbx.Params{
		"app":     appRec.Id,
		"hour":    hour,
		"product": product,
		"ver":     version,
		"total":   dTotal,
		"s4":      d4xx,
		"s5":      d5xx,
		"s502":    d50234,
		"now":     now.UTC().Unix(),
	})

	if d5xx > 0 {
		origin, owner := appIncidentOrigin(appRec)
		var hour5xx int64
		_ = app.DB().NewQuery("SELECT COALESCE(status_5xx, 0) FROM drop_app_http_metrics WHERE app={:app} AND hour={:hour}").
			Bind(dbx.Params{"app": appRec.Id, "hour": hour}).Row(&hour5xx)
		sev := dropapi.IncidentSeverityWarning
		if hour5xx >= 10 {
			sev = dropapi.IncidentSeverityCritical
		}
		appLabel := appIncidentLabel(appRec)
		recordIncident(app, incidentInput{
			DedupKey:       "app_http_5xx:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_http_5xx",
			Severity:       sev,
			App:            appRec.Id,
			AppSlug:        appRec.GetString("slug"),
			AppName:        appRec.GetString("name"),
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary:        fmt.Sprintf("App %s returned %d HTTP 5xx responses this hour", appLabel, hour5xx),
			Detail: map[string]any{
				"hour_5xx":          hour5xx,
				"delta_5xx":         d5xx,
				"delta_502_503_504": d50234,
				"deployment_id":     m.DeploymentID,
			},
		})
		// Check for catalog release regression (strictly catalog apps: 2+ distinct apps of the same product+version returning 5xx this hour).
		if !appRec.GetBool("developer_private") && product != "" && version != "" {
			var affectedApps int
			var totalProduct5xx int64
			_ = app.DB().NewQuery("SELECT COUNT(DISTINCT app), COALESCE(SUM(status_5xx),0) FROM drop_app_http_metrics WHERE product={:p} AND product_version={:v} AND hour={:h} AND status_5xx>0").
				Bind(dbx.Params{"p": product, "v": version, "h": hour}).Row(&affectedApps, &totalProduct5xx)
			if affectedApps >= 2 {
				recordIncident(app, incidentInput{
					DedupKey:       "product_http_5xx:" + product + ":" + version,
					Origin:         dropapi.IncidentOriginCatalog,
					Kind:           "product_http_5xx",
					Severity:       dropapi.IncidentSeverityCritical,
					Product:        product,
					ProductVersion: version,
					Summary:        fmt.Sprintf("Catalog regression: %d instances of %s %s returned %d HTTP 5xx this hour", affectedApps, product, version, totalProduct5xx),
					Detail: map[string]any{
						"affected_apps": affectedApps,
						"hour_5xx":      totalProduct5xx,
					},
				})
			}
		}
	}
}

type appIncidentSignal struct {
	app            *core.Record
	phase          string
	message        string
	deploymentID   string
	restartCount   int
	prevRestarts   int
	lastExitCode   *int
	lastHook       *dropapi.HookResult
	prevHook       *dropapi.HookResult
	httpMetrics    *dropapi.AppHTTPMetrics
	memory         *dropapi.AppMemoryTelemetry
	runtimeMetrics *dropapi.AppRuntimeMetrics
	usage          *dropapi.HostUsage
	usageBaseDep   string
	usageBaseSeq   int64
	usageBase      dropapi.UsageCounters
}

type nodeBootChange struct {
	previousBootID string
	newBootID      string
}

func processReportIncidents(app core.App, node *core.Record, report *dropapi.Report, signals []appIncidentSignal, bootChange *nodeBootChange, now time.Time) {
	// Node is reporting now, so resolve any node_offline incident.
	resolveIncidentByKey(app, "node_offline:"+node.Id, "system")
	observeNodeHostServices(app, node, report.HostServices, now)
	observeNodeCapacityAndRefusals(app, node, report.Nibrunner, now)
	if bootChange != nil && bootChange.previousBootID != "" && bootChange.newBootID != "" {
		reportedAt := now.UTC().Format(time.RFC3339)
		if report.Nibrunner != nil && strings.TrimSpace(report.Nibrunner.ReportedAt) != "" {
			reportedAt = report.Nibrunner.ReportedAt
		}
		var failedCount int
		var failedSlugs []string
		for _, sig := range signals {
			if sig.phase == "failed" {
				failedCount++
				if sig.app != nil && !sig.app.GetBool("developer_private") {
					if slug := sig.app.GetString("slug"); slug != "" {
						failedSlugs = append(failedSlugs, slug)
					}
				}
			}
		}
		slices.Sort(failedSlugs)
		if len(failedSlugs) > 20 {
			failedSlugs = failedSlugs[:20]
		}
		detail := map[string]any{
			"previous_boot_id": bootChange.previousBootID,
			"boot_id":          bootChange.newBootID,
			"node_name":        node.GetString("name"),
			"reported_at":      reportedAt,
			"failed_app_count": failedCount,
		}
		if len(failedSlugs) > 0 {
			detail["failed_apps"] = failedSlugs
		}
		summary := fmt.Sprintf("Node %s rebooted unexpectedly", node.GetString("name"))
		if failedCount == 1 {
			summary = fmt.Sprintf("Node %s rebooted unexpectedly (1 app reported failed)", node.GetString("name"))
		} else if failedCount > 1 {
			summary = fmt.Sprintf("Node %s rebooted unexpectedly (%d apps reported failed)", node.GetString("name"), failedCount)
		}
		// Sticky event-based platform incident: never auto-resolved on subsequent
		// healthy heartbeats; requires explicit admin acknowledgement/resolution.
		recordIncident(app, incidentInput{
			DedupKey: "node_rebooted:" + node.Id + ":" + bootChange.newBootID,
			Origin:   dropapi.IncidentOriginPlatform,
			Kind:     "node_rebooted",
			Severity: dropapi.IncidentSeverityWarning,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  summary,
			Detail:   detail,
		})
	}
	if report.Nibrunner != nil && report.Nibrunner.State != "" && report.Nibrunner.State != "ready" {
		recordIncident(app, incidentInput{
			DedupKey: "node_unhealthy:" + node.Id,
			Kind:     "node_unhealthy",
			Severity: dropapi.IncidentSeverityCritical,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Node %s reported host state %q", node.GetString("name"), report.Nibrunner.State),
			Detail: map[string]any{
				"host_state": report.Nibrunner.State,
				"message":    cleanSingleLine(report.Nibrunner.Message, 400),
			},
		})
	} else if report.Nibrunner != nil && report.Nibrunner.State == "ready" {
		resolveIncidentByKey(app, "node_unhealthy:"+node.Id, "system")
	}

	for _, sig := range signals {
		a := sig.app
		slug := a.GetString("slug")
		appName := a.GetString("name")
		appLabel := appIncidentLabel(a)
		product := a.GetString("official_product")
		version := a.GetString("official_version")
		origin, owner := appIncidentOrigin(a)

		if slices.Contains(degradedAppPhases, sig.phase) {
			sev := dropapi.IncidentSeverityWarning
			if sig.phase == "failed" || sig.phase == "secret_failed" {
				sev = dropapi.IncidentSeverityCritical
			}
			recordIncident(app, incidentInput{
				DedupKey:       "app_phase:" + a.Id,
				Origin:         origin,
				Owner:          owner,
				Kind:           "app_phase",
				Severity:       sev,
				App:            a.Id,
				AppSlug:        slug,
				AppName:        appName,
				Product:        product,
				ProductVersion: version,
				Node:           node.Id,
				NodeName:       node.GetString("name"),
				Summary:        fmt.Sprintf("App %s entered phase %s", appLabel, sig.phase),
				Detail: map[string]any{
					"phase":         sig.phase,
					"message":       cleanSingleLine(sig.message, 400),
					"deployment_id": sig.deploymentID,
				},
			})
		} else if sig.phase == "running" || sig.phase == "sleeping" || sig.phase == "stopped" {
			resolveIncidentByKey(app, "app_phase:"+a.Id, "system")
		}

		if sig.restartCount > sig.prevRestarts && sig.restartCount > 0 {
			exitVal := 0
			hasExit := false
			if sig.lastExitCode != nil {
				exitVal = *sig.lastExitCode
				hasExit = true
			}
			sev := dropapi.IncidentSeverityWarning
			if sig.restartCount >= 3 {
				sev = dropapi.IncidentSeverityCritical
			}
			detail := map[string]any{
				"restart_count": sig.restartCount,
				"deployment_id": sig.deploymentID,
			}
			if hasExit {
				detail["last_exit_code"] = exitVal
			}
			recordIncident(app, incidentInput{
				DedupKey:       "app_crash:" + a.Id,
				Origin:         origin,
				Owner:          owner,
				Kind:           "app_crash",
				Severity:       sev,
				App:            a.Id,
				AppSlug:        slug,
				AppName:        appName,
				Product:        product,
				ProductVersion: version,
				Node:           node.Id,
				NodeName:       node.GetString("name"),
				Summary:        fmt.Sprintf("App %s restarted (count=%d)", appLabel, sig.restartCount),
				Detail:         detail,
			})
		}

		if h := sig.lastHook; h != nil {
			if h.Outcome == "ok" {
				markHookObserved(app, a.Id, sig.prevHook, h)
				resolveIncidentByKey(app, "app_hook:"+a.Id+":"+h.Event, "system")
			} else if markHookObserved(app, a.Id, sig.prevHook, h) {
				recordIncident(app, incidentInput{
					DedupKey:       "app_hook:" + a.Id + ":" + h.Event,
					Origin:         origin,
					Owner:          owner,
					Kind:           "app_hook",
					Severity:       dropapi.IncidentSeverityWarning,
					App:            a.Id,
					AppSlug:        slug,
					AppName:        appName,
					Product:        product,
					ProductVersion: version,
					Node:           node.Id,
					NodeName:       node.GetString("name"),
					Summary:        fmt.Sprintf("App %s %s hook %s", appLabel, h.Event, h.Outcome),
					Detail: map[string]any{
						"event":       h.Event,
						"outcome":     h.Outcome,
						"time":        h.Time,
						"duration_ms": h.DurationMs,
					},
				})
			}
		}

		if stopped, _ := appEffectiveStopReason(app, a); stopped {
			resolveIncidentByKey(app, "app_http_5xx:"+a.Id, "system")
		} else if sig.httpMetrics != nil {
			observeHTTPMetrics(app, node, a, sig.httpMetrics, now)
		}
		if sig.memory != nil {
			observeAppMemory(app, node, a, sig.memory, now)
		}
		if sig.usage != nil {
			observeHostS3Errors(app, node, a, sig.usage, sig.usageBaseDep, sig.usageBaseSeq, sig.usageBase, now)
		}
		if sig.runtimeMetrics != nil {
			observeRuntimeMetrics(app, node, a, sig.runtimeMetrics, now)
		}
	}
}

func runIncidentMonitor(ctx context.Context, app core.App) {
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			scanPlatformIncidents(app)
		}
	}
}

func scanPlatformIncidents(app core.App) {
	state := agentStateOf(app)
	now := state.clock()
	if nodes, err := app.FindAllRecords(dropapi.NodeCollection); err == nil {
		for _, n := range nodes {
			if n.GetString("state") == dropapi.NodeDisabled {
				continue
			}
			seen := state.lastSeen(n)
			// Only alert on nodes that have reported at least once before going offline.
			if !seen.IsZero() && !online(state, n, now) {
				recordIncident(app, incidentInput{
					DedupKey: "node_offline:" + n.Id,
					Kind:     "node_offline",
					Severity: dropapi.IncidentSeverityCritical,
					Node:     n.Id,
					NodeName: n.GetString("name"),
					Summary:  fmt.Sprintf("Node %s has not reported for over 90 seconds", n.GetString("name")),
					Detail: map[string]any{
						"last_seen": seen.UTC().Format(time.RFC3339),
						"state":     n.GetString("state"),
					},
				})
			}
		}
	}

	since := time.Now().UTC().Add(-15 * time.Minute).Unix()
	var failedSupportMail int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_support_mail WHERE state='failed' AND created >= {:since}").
		Bind(dbx.Params{"since": since}).Row(&failedSupportMail); err == nil && failedSupportMail > 0 {
		recordIncident(app, incidentInput{
			DedupKey: "mail_failed:support",
			Kind:     "mail_failed",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("%d support notification email(s) failed delivery", failedSupportMail),
			Detail:   map[string]any{"queue": "support", "failed_count": failedSupportMail},
		})
	}
	var failedWaitMail int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_waitlist_mail WHERE state='failed' AND due >= {:since}").
		Bind(dbx.Params{"since": since}).Row(&failedWaitMail); err == nil && failedWaitMail > 0 {
		recordIncident(app, incidentInput{
			DedupKey: "mail_failed:waitlist",
			Kind:     "mail_failed",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("%d waitlist/invite email(s) failed delivery", failedWaitMail),
			Detail:   map[string]any{"queue": "waitlist", "failed_count": failedWaitMail},
		})
	}

	// Failed backup jobs in the last 15 minutes.
	var failedBackups []struct {
		App   string `db:"app"`
		Error string `db:"error"`
	}
	if err := app.DB().NewQuery("SELECT app, error FROM drop_backup_jobs WHERE state='failed' AND updated >= {:since} LIMIT 20").
		Bind(dbx.Params{"since": since}).All(&failedBackups); err == nil {
		for _, fb := range failedBackups {
			slug := fb.App
			appName := ""
			appLabel := fb.App
			origin, owner := "", ""
			if a, err := app.FindRecordById("apps", fb.App); err == nil {
				slug = a.GetString("slug")
				appName = a.GetString("name")
				appLabel = appIncidentLabel(a)
				origin, owner = appIncidentOrigin(a)
			}
			recordIncident(app, incidentInput{
				DedupKey: "backup_failed:" + fb.App,
				Origin:   origin,
				Owner:    owner,
				Kind:     "backup_failed",
				Severity: dropapi.IncidentSeverityWarning,
				App:      fb.App,
				AppSlug:  slug,
				AppName:  appName,
				Summary:  fmt.Sprintf("Backup job failed for %s", appLabel),
				Detail:   map[string]any{"error": cleanSingleLine(fb.Error, 300)},
			})
		}
	}

	// Extended platform checks (cleanup queues, wake webhook, repeated cron failures).
	scanExtendedPlatformIncidents(app, now)

	// Prune old HTTP metrics and stale cursors older than 30 days.
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour).Unix()
	_ = waitExec(app, "DELETE FROM drop_app_http_metrics WHERE hour < {:cutoff}", dbx.Params{"cutoff": cutoff})
	_ = waitExec(app, "DELETE FROM drop_app_http_cursors WHERE updated < {:cutoff}", dbx.Params{"cutoff": cutoff})
	pruneAppMemoryData(app, now)
}
