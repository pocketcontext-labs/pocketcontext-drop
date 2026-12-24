package dropserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	inboxSyncWaitTimeout = 6 * time.Second
	inboxActWaitTimeout  = 10 * time.Second
)

func init() {
	register("inbox.list", inboxList)
	register("inbox.sync", inboxSync)
	register("inbox.act", inboxAct)
}

// inboxWaiterHub wakes waiting inbox.sync / inbox.act HTTP calls immediately
// when POST /api/drop/agent/jobs/{job}/result commits.
var inboxWaiters = struct {
	mu      sync.Mutex
	waiters map[string][]chan struct{}
}{
	waiters: map[string][]chan struct{}{},
}

func watchInboxJob(jobID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	inboxWaiters.mu.Lock()
	inboxWaiters.waiters[jobID] = append(inboxWaiters.waiters[jobID], ch)
	inboxWaiters.mu.Unlock()
	return ch, func() {
		inboxWaiters.mu.Lock()
		list := inboxWaiters.waiters[jobID]
		for i, c := range list {
			if c == ch {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(inboxWaiters.waiters, jobID)
		} else {
			inboxWaiters.waiters[jobID] = list
		}
		inboxWaiters.mu.Unlock()
	}
}

func notifyInboxJob(jobID string) {
	inboxWaiters.mu.Lock()
	list := inboxWaiters.waiters[jobID]
	delete(inboxWaiters.waiters, jobID)
	inboxWaiters.mu.Unlock()
	for _, ch := range list {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func actionInboxSupported(app core.App, a *core.Record) error {
	if a.GetBool("archived") || a.GetBool("deleting") {
		return Conflict("inbox_unsupported", "Choose an active app that supports action_inbox_v1.")
	}
	m, _, err := appRuntimeManifest(app, a)
	if err != nil || m.HookPort == 0 || !manifestSupportsActionInbox(m) {
		return Conflict("inbox_unsupported", "This app release does not declare action_inbox_v1.")
	}
	return nil
}

func boundInboxText(s string, maxBytes int) string {
	s = strings.Map(func(r rune) rune {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return s[:maxBytes]
	}
	cut := s[:maxBytes-1]
	for !utf8.ValidString(cut) && len(cut) > 0 {
		cut = cut[:len(cut)-1]
	}
	return cut + "…"
}

func sanitizeDeepLinkPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || len(p) > 512 || strings.ContainsAny(p, " \t\r\n\\\x00") {
		return "/"
	}
	return p
}

// validateInboxSnapshot parses and strictly bounds an untrusted drop.inbox/v1
// snapshot coming from a guest VM via a node agent.
func validateInboxSnapshot(raw []byte) (dropapi.InboxSnapshot, error) {
	var snap dropapi.InboxSnapshot
	if len(raw) == 0 || len(raw) > dropapi.MaxInboxSnapshotBytes {
		return snap, Invalid("inbox_snapshot", "Inbox snapshot exceeds size bounds.")
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return snap, Invalid("inbox_snapshot", "Invalid inbox snapshot JSON.")
	}
	if snap.Schema != dropapi.InboxSnapshotSchema {
		return snap, Invalid("inbox_snapshot", "Unsupported inbox snapshot schema.")
	}
	if len(snap.Items) > dropapi.MaxInboxItems {
		snap.Items = snap.Items[:dropapi.MaxInboxItems]
	}
	snap.App = boundInboxText(snap.App, 64)
	snap.AppName = boundInboxText(snap.AppName, 120)
	snap.Revision = boundInboxText(snap.Revision, 128)
	snap.GeneratedAt = boundInboxText(snap.GeneratedAt, 64)

	seen := make(map[string]bool, len(snap.Items))
	clean := make([]dropapi.InboxGuestItem, 0, len(snap.Items))
	var counts dropapi.InboxCounts
	for _, it := range snap.Items {
		id := boundInboxText(it.ItemID, 128)
		if id == "" || seen[id] {
			continue
		}
		if it.Kind != "approval" && it.Kind != "needs_attention" && it.Kind != "failed_run" {
			continue
		}
		status := it.Status
		switch it.Kind {
		case "approval":
			if status != "pending" && status != "resolving" && status != "resolved" {
				status = "pending"
			}
			counts.Approvals++
		case "needs_attention":
			if status != "needs_attention" && status != "resolving" && status != "resolved" {
				status = "needs_attention"
			}
			counts.NeedsAttention++
		case "failed_run":
			if status != "failed" && status != "resolving" && status != "resolved" {
				status = "failed"
			}
			counts.Failed++
		}
		seen[id] = true

		var cleanActions []string
		for _, a := range it.Actions {
			if slices.Contains([]string{"approve", "reject", "replay", "cancel"}, a) && !slices.Contains(cleanActions, a) {
				cleanActions = append(cleanActions, a)
			}
		}
		if len(cleanActions) == 0 {
			switch it.Kind {
			case "approval":
				cleanActions = []string{"approve", "reject"}
			case "needs_attention":
				cleanActions = []string{"replay", "cancel"}
			case "failed_run":
				cleanActions = []string{"replay"}
			}
		}

		var summary json.RawMessage
		if trimmed := bytes.TrimSpace(it.Summary); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && len(trimmed) <= dropapi.MaxInboxSummaryBytes && json.Valid(trimmed) {
			summary = trimmed
		}

		clean = append(clean, dropapi.InboxGuestItem{
			ItemID:       id,
			Kind:         it.Kind,
			Status:       status,
			Title:        boundInboxText(it.Title, dropapi.MaxInboxTitleBytes),
			Description:  boundInboxText(it.Description, dropapi.MaxInboxDescBytes),
			RunID:        boundInboxText(it.RunID, 128),
			StepID:       boundInboxText(it.StepID, 128),
			StepLabel:    boundInboxText(it.StepLabel, dropapi.MaxInboxStepLabel),
			CreatedAt:    boundInboxText(it.CreatedAt, 64),
			UpdatedAt:    boundInboxText(it.UpdatedAt, 64),
			Summary:      summary,
			ApproveText:  boundInboxText(it.ApproveText, 80),
			RejectText:   boundInboxText(it.RejectText, 80),
			ErrorMessage: boundInboxText(it.ErrorMessage, dropapi.MaxInboxErrBytes),
			DeepLinkPath: sanitizeDeepLinkPath(it.DeepLinkPath),
			Actions:      cleanActions,
		})
	}
	counts.Total = len(clean)
	snap.Items = clean
	snap.Counts = counts
	return snap, nil
}

// reconcileInboxSnapshot atomically reconciles the cached inbox_items for one
// app using PocketBase record Save/Delete so Realtime SSE broadcasts every
// create, update, and delete directly to the app owner's subscribed browsers.
// It returns newly inserted active approval/needs_attention items for push delivery.
func reconcileInboxSnapshot(tx core.App, a *core.Record, snap dropapi.InboxSnapshot, now int64) ([]dropapi.InboxGuestItem, error) {
	col, err := tx.FindCachedCollectionByNameOrId("inbox_items")
	if err != nil {
		return nil, err
	}
	owner := a.GetString("owner")
	slug := a.GetString("slug")
	name := a.GetString("name")
	host := appHostname(a, servicesOf(tx).AppDomain)

	existingRows, err := tx.FindRecordsByFilter("inbox_items", "app = {:a}", "", 500, 0, dbx.Params{"a": a.Id})
	if err != nil {
		return nil, err
	}
	existingByItem := make(map[string]*core.Record, len(existingRows))
	for _, row := range existingRows {
		itemID := row.GetString("item_id")
		if _, dup := existingByItem[itemID]; dup {
			if err := tx.Delete(row); err != nil {
				return nil, err
			}
			continue
		}
		existingByItem[itemID] = row
	}

	var newPushItems []dropapi.InboxGuestItem
	for _, it := range snap.Items {
		actionsRaw, _ := json.Marshal(it.Actions)
		actionsStr := string(actionsRaw)
		summaryStr := string(it.Summary)

		rec, found := existingByItem[it.ItemID]
		if found {
			delete(existingByItem, it.ItemID)
			unchanged := rec.GetString("owner") == owner &&
				rec.GetString("app_slug") == slug &&
				rec.GetString("app_name") == name &&
				rec.GetString("app_hostname") == host &&
				rec.GetString("kind") == it.Kind &&
				rec.GetString("status") == it.Status &&
				rec.GetString("title") == it.Title &&
				rec.GetString("description") == it.Description &&
				rec.GetString("summary_json") == summaryStr &&
				rec.GetString("run_id") == it.RunID &&
				rec.GetString("step_id") == it.StepID &&
				rec.GetString("step_label") == it.StepLabel &&
				rec.GetString("error_message") == it.ErrorMessage &&
				rec.GetString("approve_text") == it.ApproveText &&
				rec.GetString("reject_text") == it.RejectText &&
				rec.GetString("deep_link_path") == it.DeepLinkPath &&
				rec.GetString("actions_json") == actionsStr &&
				rec.GetString("item_created_at") == it.CreatedAt &&
				rec.GetString("item_updated_at") == it.UpdatedAt
			if unchanged {
				continue
			}
		} else {
			rec = core.NewRecord(col)
			rec.Set("app", a.Id)
			rec.Set("item_id", it.ItemID)
			if (it.Kind == "approval" && it.Status == "pending") || (it.Kind == "needs_attention" && it.Status == "needs_attention") {
				newPushItems = append(newPushItems, it)
			}
		}
		rec.Set("owner", owner)
		rec.Set("app_slug", slug)
		rec.Set("app_name", name)
		rec.Set("app_hostname", host)
		rec.Set("kind", it.Kind)
		rec.Set("status", it.Status)
		rec.Set("title", it.Title)
		rec.Set("description", it.Description)
		rec.Set("summary_json", summaryStr)
		rec.Set("run_id", it.RunID)
		rec.Set("step_id", it.StepID)
		rec.Set("step_label", it.StepLabel)
		rec.Set("error_message", it.ErrorMessage)
		rec.Set("approve_text", it.ApproveText)
		rec.Set("reject_text", it.RejectText)
		rec.Set("deep_link_path", it.DeepLinkPath)
		rec.Set("actions_json", actionsStr)
		rec.Set("item_created_at", it.CreatedAt)
		rec.Set("item_updated_at", it.UpdatedAt)
		rec.Set("synced_at", now)
		if err := tx.Save(rec); err != nil {
			return nil, err
		}
	}
	for _, stale := range existingByItem {
		if err := tx.Delete(stale); err != nil {
			return nil, err
		}
	}
	if err := waitExec(tx, `INSERT INTO drop_inbox_sync_state(app,owner,last_synced_at,last_revision,last_error,pending_count,attention_count,failed_count,updated)
		VALUES({:a},{:o},{:now},{:rev},'',{:pc},{:ac},{:fc},{:now})
		ON CONFLICT(app) DO UPDATE SET
			owner=excluded.owner,
			last_synced_at=excluded.last_synced_at,
			last_revision=excluded.last_revision,
			last_error='',
			pending_count=excluded.pending_count,
			attention_count=excluded.attention_count,
			failed_count=excluded.failed_count,
			updated=excluded.updated`, dbx.Params{
		"a":   a.Id,
		"o":   owner,
		"now": now,
		"rev": snap.Revision,
		"pc":  snap.Counts.Approvals,
		"ac":  snap.Counts.NeedsAttention,
		"fc":  snap.Counts.Failed,
	}); err != nil {
		return nil, err
	}
	return newPushItems, nil
}

func checkReportInboxSnapshots(snaps []dropapi.InboxReportSnapshot) error {
	if len(snaps) > dropapi.MaxReportInboxSnapshots {
		return reportInvalid("inboxSnapshots", "Too many inbox snapshots in one report.")
	}
	seen := make(map[string]bool, len(snaps))
	totalBytes := 0
	for _, s := range snaps {
		if !appspec.AppIDPattern.MatchString(s.AppID) || seen[s.AppID] {
			return reportInvalid("inboxSnapshots", "Each inbox snapshot must name a unique Drop app ID.")
		}
		seen[s.AppID] = true
		if !appspec.DeploymentIDOK(s.AppID, s.DeploymentID) {
			return reportInvalid("inboxSnapshots", "Invalid inbox snapshot deployment ID.")
		}
		if len(s.Revision) > 128 {
			return reportInvalid("inboxSnapshots", "Invalid inbox snapshot revision.")
		}
		if len(s.Snapshot) == 0 || len(s.Snapshot) > dropapi.MaxInboxSnapshotBytes {
			return reportInvalid("inboxSnapshots", "Inbox snapshot exceeds size bounds.")
		}
		totalBytes += len(s.Snapshot)
		if totalBytes > dropapi.MaxReportInboxBytes {
			return reportInvalid("inboxSnapshots", "Inbox snapshots exceed report budget.")
		}
	}
	return nil
}

func ingestInboxSnapshots(tx core.App, nodeID string, snaps []dropapi.InboxReportSnapshot, now int64) ([]string, []inboxPushNotice, error) {
	if len(snaps) == 0 {
		return nil, nil, nil
	}
	placements, err := tx.FindRecordsByFilter("placements", "node = {:node}", "", 0, 0, dbx.Params{"node": nodeID})
	if err != nil {
		return nil, nil, err
	}
	placedByNib := make(map[string]*core.Record, len(placements))
	for _, p := range placements {
		if a, err := tx.FindRecordById("apps", p.GetString("app")); err == nil && !a.GetBool("archived") && !a.GetBool("deleting") {
			placedByNib[a.GetString("nib_app_id")] = a
		}
	}
	accepted := make([]string, 0, len(snaps))
	var notices []inboxPushNotice
	for _, pushed := range snaps {
		accepted = append(accepted, pushed.AppID)
		appRec := placedByNib[pushed.AppID]
		if appRec == nil {
			continue
		}
		if deploymentID(appRec) != pushed.DeploymentID {
			continue
		}
		if actionInboxSupported(tx, appRec) != nil {
			continue
		}
		snap, verr := validateInboxSnapshot(pushed.Snapshot)
		if verr != nil {
			continue
		}
		newItems, err := reconcileInboxSnapshot(tx, appRec, snap, now)
		if err != nil {
			return nil, nil, err
		}
		if len(newItems) > 0 {
			notices = append(notices, inboxPushNotice{
				Owner:    appRec.GetString("owner"),
				AppID:    appRec.Id,
				AppSlug:  appRec.GetString("slug"),
				AppName:  appRec.GetString("name"),
				NewItems: newItems,
			})
		}
	}
	return accepted, notices, nil
}

func recordInboxSyncError(tx core.App, a *core.Record, errMsg string, now int64) error {
	cleanErr := sanitizeJobError(errMsg)
	if cleanErr == "" {
		cleanErr = "sync_failed"
	}
	return waitExec(tx, `INSERT INTO drop_inbox_sync_state(app,owner,last_synced_at,last_revision,last_error,pending_count,attention_count,failed_count,updated)
		VALUES({:a},{:o},0,'',{:err},0,0,0,{:now})
		ON CONFLICT(app) DO UPDATE SET last_error=excluded.last_error, updated=excluded.updated`, dbx.Params{
		"a":   a.Id,
		"o":   a.GetString("owner"),
		"err": cleanErr,
		"now": now,
	})
}

func (c *Ctx) loadOwnedAppByRef(ref string) (*core.Record, error) {
	ref = strings.TrimSpace(ref)
	if id := normalizeAppRecordID(ref); recordID.MatchString(id) {
		if r, err := c.App.FindRecordById("apps", id); err == nil && !r.GetBool("deleting") && r.GetString("owner") == c.Auth.Id {
			return r, nil
		}
	}
	if slugPattern.MatchString(ref) {
		if r, err := c.App.FindFirstRecordByData("apps", "slug", ref); err == nil && !r.GetBool("deleting") && r.GetString("owner") == c.Auth.Id {
			return r, nil
		}
	}
	return nil, NotFound("App")
}

// buildInboxView reads ONLY cached tables (inbox_items, drop_inbox_sync_state,
// node_reports) and NEVER wakes sleeping microVMs.
func buildInboxView(c *Ctx, appFilterID, kindFilter string, limit, offset int) (dropapi.InboxListResult, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	domain := servicesOf(c.App).AppDomain

	// Load caller's active action_inbox_v1 apps.
	ownedApps, err := c.App.FindRecordsByFilter("apps", "owner = {:o} && archived = false && deleting = false", "name", 500, 0, dbx.Params{"o": c.Auth.Id})
	if err != nil {
		return dropapi.InboxListResult{}, err
	}
	type syncRow struct {
		App            string `db:"app"`
		LastSyncedAt   int64  `db:"last_synced_at"`
		LastRevision   string `db:"last_revision"`
		LastError      string `db:"last_error"`
		PendingCount   int    `db:"pending_count"`
		AttentionCount int    `db:"attention_count"`
		FailedCount    int    `db:"failed_count"`
	}
	var syncRows []syncRow
	_ = c.App.DB().NewQuery(`SELECT app,last_synced_at,last_revision,last_error,pending_count,attention_count,failed_count
		FROM drop_inbox_sync_state WHERE owner={:o}`).Bind(dbx.Params{"o": c.Auth.Id}).All(&syncRows)
	syncByApp := make(map[string]syncRow, len(syncRows))
	for _, sr := range syncRows {
		syncByApp[sr.App] = sr
	}

	type phaseRow struct {
		App   string `db:"app"`
		Phase string `db:"phase"`
	}
	var phaseRows []phaseRow
	_ = c.App.DB().NewQuery(`SELECT nr.app, nr.phase FROM node_reports nr JOIN apps a ON a.id=nr.app WHERE a.owner={:o}`).
		Bind(dbx.Params{"o": c.Auth.Id}).All(&phaseRows)
	phaseByApp := make(map[string]string, len(phaseRows))
	for _, pr := range phaseRows {
		phaseByApp[pr.App] = pr.Phase
	}

	eligibleApps := make([]dropapi.InboxAppSummary, 0)
	appInfoByID := make(map[string]dropapi.InboxAppSummary)
	for _, a := range ownedApps {
		if actionInboxSupported(c.App, a) != nil {
			continue
		}
		sr := syncByApp[a.Id]
		phase := phaseByApp[a.Id]
		if phase == "" {
			if a.GetString("desired_state") == "stopped" {
				phase = "stopped"
			} else {
				phase = "pending"
			}
		}
		summary := dropapi.InboxAppSummary{
			ID:             a.Id,
			Slug:           a.GetString("slug"),
			Name:           a.GetString("name"),
			Hostname:       appHostname(a, domain),
			Phase:          phase,
			LastSyncedAt:   sr.LastSyncedAt,
			LastRevision:   sr.LastRevision,
			SyncError:      sr.LastError,
			PendingCount:   sr.PendingCount,
			AttentionCount: sr.AttentionCount,
			FailedCount:    sr.FailedCount,
		}
		eligibleApps = append(eligibleApps, summary)
		appInfoByID[a.Id] = summary
	}

	// Query cached inbox_items for caller (scoped strictly to owner and active apps).
	p := dbx.Params{"o": c.Auth.Id}
	where := "i.owner={:o} AND NOT a.archived AND NOT a.deleting"
	if appFilterID != "" {
		where += " AND i.app={:a}"
		p["a"] = appFilterID
	}

	// Counts reflect all kinds for the selected app scope (so filter pills always show accurate totals).
	var countRows []struct {
		Kind string `db:"kind"`
		N    int    `db:"n"`
	}
	if err := c.App.DB().NewQuery(`SELECT i.kind, COUNT(*) AS n FROM inbox_items i JOIN apps a ON a.id=i.app WHERE ` + where + ` GROUP BY i.kind`).
		Bind(p).All(&countRows); err != nil {
		return dropapi.InboxListResult{}, err
	}
	var counts dropapi.InboxCounts
	for _, cr := range countRows {
		switch cr.Kind {
		case "approval":
			counts.Approvals = cr.N
		case "needs_attention":
			counts.NeedsAttention = cr.N
		case "failed_run":
			counts.Failed = cr.N
		}
		counts.Total += cr.N
	}

	itemWhere := where
	if kindFilter != "" && kindFilter != "all" {
		itemWhere += " AND i.kind={:k}"
		p["k"] = kindFilter
	}
	p["lim"] = limit + 1
	p["off"] = offset

	var rows []struct {
		App           string `db:"app"`
		AppSlug       string `db:"app_slug"`
		AppName       string `db:"app_name"`
		AppHostname   string `db:"app_hostname"`
		ItemID        string `db:"item_id"`
		Kind          string `db:"kind"`
		Status        string `db:"status"`
		Title         string `db:"title"`
		Description   string `db:"description"`
		SummaryJSON   string `db:"summary_json"`
		RunID         string `db:"run_id"`
		StepID        string `db:"step_id"`
		StepLabel     string `db:"step_label"`
		ErrorMessage  string `db:"error_message"`
		ApproveText   string `db:"approve_text"`
		RejectText    string `db:"reject_text"`
		DeepLinkPath  string `db:"deep_link_path"`
		ActionsJSON   string `db:"actions_json"`
		ItemCreatedAt string `db:"item_created_at"`
		ItemUpdatedAt string `db:"item_updated_at"`
		SyncedAt      int64  `db:"synced_at"`
	}
	if err := c.App.DB().NewQuery(`SELECT i.app, a.slug AS app_slug, a.name AS app_name, i.app_hostname,
		i.item_id, i.kind, i.status, i.title, i.description, i.summary_json,
		i.run_id, i.step_id, i.step_label, i.error_message, i.approve_text, i.reject_text,
		i.deep_link_path, i.actions_json, i.item_created_at, i.item_updated_at, i.synced_at
		FROM inbox_items i JOIN apps a ON a.id=i.app
		WHERE ` + itemWhere + `
		ORDER BY CASE i.kind WHEN 'approval' THEN 0 WHEN 'needs_attention' THEN 1 ELSE 2 END, i.item_updated_at DESC, i.item_id DESC
		LIMIT {:lim} OFFSET {:off}`).Bind(p).All(&rows); err != nil {
		return dropapi.InboxListResult{}, err
	}

	hasMore := false
	if len(rows) > limit {
		hasMore = true
		rows = rows[:limit]
	}

	items := make([]dropapi.InboxItem, 0, len(rows))
	for _, r := range rows {
		host := r.AppHostname
		if info, ok := appInfoByID[r.App]; ok && info.Hostname != "" {
			host = info.Hostname
		}
		deepPath := sanitizeDeepLinkPath(r.DeepLinkPath)
		deepURL := ""
		if host != "" {
			deepURL = "https://" + host + deepPath
		}
		var actions []string
		_ = json.Unmarshal([]byte(r.ActionsJSON), &actions)
		if actions == nil {
			actions = []string{}
		}
		var summary json.RawMessage
		if trimmed := strings.TrimSpace(r.SummaryJSON); trimmed != "" && trimmed != "null" && json.Valid([]byte(trimmed)) {
			summary = json.RawMessage(trimmed)
		}
		items = append(items, dropapi.InboxItem{
			AppID:         r.App,
			AppSlug:       r.AppSlug,
			AppName:       r.AppName,
			AppHostname:   host,
			ItemID:        r.ItemID,
			Kind:          r.Kind,
			Status:        r.Status,
			Title:         r.Title,
			Description:   r.Description,
			Summary:       summary,
			RunID:         r.RunID,
			StepID:        r.StepID,
			StepLabel:     r.StepLabel,
			ErrorMessage:  r.ErrorMessage,
			ApproveText:   r.ApproveText,
			RejectText:    r.RejectText,
			DeepLinkPath:  deepPath,
			DeepLinkURL:   deepURL,
			Actions:       actions,
			ItemCreatedAt: r.ItemCreatedAt,
			ItemUpdatedAt: r.ItemUpdatedAt,
			SyncedAt:      r.SyncedAt,
		})
	}

	return dropapi.InboxListResult{
		Counts:  counts,
		Items:   items,
		Apps:    eligibleApps,
		HasMore: hasMore,
	}, nil
}

func inboxList(c *Ctx, in *dropapi.InboxListInput) (any, error) {
	if in == nil {
		in = &dropapi.InboxListInput{}
	}
	if in.Kind != "" && !slices.Contains([]string{"all", "approval", "needs_attention", "failed_run"}, in.Kind) {
		return nil, Invalid("kind", "kind must be all, approval, needs_attention, or failed_run.")
	}
	if in.Limit < 0 || in.Limit > 500 {
		return nil, Invalid("limit", "limit must be 1-500.")
	}
	if in.Offset < 0 || in.Offset > 10000 {
		return nil, Invalid("offset", "offset must be 0-10000.")
	}
	appID := ""
	if strings.TrimSpace(in.App) != "" {
		a, err := c.loadOwnedAppByRef(in.App)
		if err != nil {
			return nil, err
		}
		appID = a.Id
	}
	return buildInboxView(c, appID, in.Kind, in.Limit, in.Offset)
}

func queueInboxJob(tx core.App, a *core.Record, kind, payloadJSON string) (string, error) {
	if err := actionInboxSupported(tx, a); err != nil {
		return "", err
	}
	p, err := placementOf(tx, a.Id)
	if err != nil {
		return "", err
	}
	if p == nil || moving(p) || a.GetString("desired_state") == "stopped" || a.GetBool("admin_suspended") {
		return "", Conflict("inbox_app_unavailable", "This app must be active and placed on a node.")
	}
	if !isMeteredBilling(tx) {
		var held int
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_holds WHERE app={:a}").Bind(dbx.Params{"a": a.Id}).Row(&held); err != nil {
			return "", err
		}
		if held > 0 {
			return "", Conflict("credit_hold", "This app is paused due to a credit hold.")
		}
		var blocked int
		if err := tx.DB().NewQuery("SELECT COALESCE(blocked, 0) FROM drop_credit_accounts WHERE owner={:o}").Bind(dbx.Params{"o": a.GetString("owner")}).Row(&blocked); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if blocked != 0 {
			return "", Conflict("credit_hold", "This account is blocked due to insufficient credits.")
		}
	}
	if payloadJSON == "" {
		payloadJSON = "{}"
	}
	jobID := core.GenerateDefaultRandomId()
	if err := waitExec(tx, `INSERT INTO drop_inbox_jobs(id,kind,owner,app,node,instance_id,payload_json,state,created)
		VALUES({:id},{:k},{:o},{:a},{:n},{:dep},{:p},'pending',unixepoch())`, dbx.Params{
		"id":  jobID,
		"k":   kind,
		"o":   a.GetString("owner"),
		"a":   a.Id,
		"n":   p.GetString("node"),
		"dep": deploymentID(a),
		"p":   payloadJSON,
	}); err != nil {
		return "", err
	}
	_ = bumpNodeJobSeq(tx, p.GetString("node"))
	return jobID, nil
}

func waitForInboxJobs(ctx context.Context, app core.App, jobIDs []string, timeout time.Duration) []string {
	if len(jobIDs) == 0 {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	chs := make([]<-chan struct{}, len(jobIDs))
	cancels := make([]func(), len(jobIDs))
	for i, id := range jobIDs {
		chs[i], cancels[i] = watchInboxJob(id)
	}
	defer func() {
		for _, fn := range cancels {
			fn()
		}
	}()

	checkPending := func() []string {
		var pending []string
		for _, id := range jobIDs {
			var st string
			if err := app.DB().NewQuery("SELECT state FROM drop_inbox_jobs WHERE id={:id}").Bind(dbx.Params{"id": id}).Row(&st); err == nil && st == "pending" {
				pending = append(pending, id)
			}
		}
		return pending
	}

	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	// Also merge notifications into one channel so we wake up immediately.
	anyNotify := make(chan struct{}, len(jobIDs))
	for _, ch := range chs {
		go func(c <-chan struct{}) {
			select {
			case <-c:
				select {
				case anyNotify <- struct{}{}:
				default:
				}
			case <-waitCtx.Done():
			}
		}(ch)
	}

	for {
		pending := checkPending()
		if len(pending) == 0 {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return checkPending()
		case <-anyNotify:
		case <-ticker.C:
		}
	}
}

func inboxSync(c *Ctx, in *dropapi.InboxSyncInput) (any, error) {
	if in == nil {
		in = &dropapi.InboxSyncInput{}
	}
	var targets []*core.Record
	filterAppID := ""
	if strings.TrimSpace(in.App) != "" {
		a, err := c.loadOwnedAppByRef(in.App)
		if err != nil {
			return nil, err
		}
		if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
			return nil, Forbidden("Only developer accounts can manage custom apps.")
		}
		if err := actionInboxSupported(c.App, a); err != nil {
			return nil, err
		}
		targets = []*core.Record{a}
		filterAppID = a.Id
	} else {
		allApps, err := c.App.FindRecordsByFilter("apps", "owner = {:o} && archived = false && deleting = false", "name", 500, 0, dbx.Params{"o": c.Auth.Id})
		if err != nil {
			return nil, err
		}
		for _, a := range allApps {
			if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
				continue
			}
			if actionInboxSupported(c.App, a) == nil {
				targets = append(targets, a)
			}
		}
	}

	jobIDs := make([]string, 0, len(targets))
	if len(targets) > 0 {
		err := c.App.RunInTransaction(func(tx core.App) error {
			for _, a := range targets {
				id, qerr := queueInboxJob(tx, a, "inbox_sync", "{}")
				if qerr != nil {
					if len(targets) == 1 {
						return qerr
					}
					// Multi-app sync skips stopped/unplaced apps cleanly and records note.
					_ = recordInboxSyncError(tx, a, qerr.Error(), agentStateOf(tx).clock().Unix())
					continue
				}
				jobIDs = append(jobIDs, id)
			}
			eventApp := ""
			if len(targets) == 1 {
				eventApp = targets[0].Id
			}
			return WriteEvent(tx, EventRecord{
				Actor:  c.Auth.Id,
				App:    eventApp,
				Action: "inbox.sync",
				Detail: map[string]any{"app_count": len(targets), "job_count": len(jobIDs)},
			})
		})
		if err != nil {
			return nil, err
		}
	}

	pending := waitForInboxJobs(c.Request.Context(), c.App, jobIDs, inboxSyncWaitTimeout)
	view, err := buildInboxView(c, filterAppID, "", 500, 0)
	if err != nil {
		return nil, err
	}
	return dropapi.InboxSyncResult{
		Counts:  view.Counts,
		Items:   view.Items,
		Apps:    view.Apps,
		HasMore: view.HasMore,
		JobIDs:  jobIDs,
		Pending: pending,
	}, nil
}

func inboxAct(c *Ctx, in *dropapi.InboxActInput) (any, error) {
	if in == nil {
		return nil, Invalid("app", "Choose an app.")
	}
	in.App = strings.TrimSpace(in.App)
	in.ItemID = strings.TrimSpace(in.ItemID)
	in.Kind = strings.TrimSpace(in.Kind)
	in.Action = strings.TrimSpace(in.Action)
	in.Comment = boundInboxText(in.Comment, dropapi.MaxInboxCommentBytes)

	if in.App == "" {
		return nil, Invalid("app", "Choose an app.")
	}
	if in.ItemID == "" || len(in.ItemID) > 128 {
		return nil, Invalid("item_id", "Provide a valid item_id.")
	}
	switch in.Kind {
	case "approval":
		if in.Action != "approve" && in.Action != "reject" {
			return nil, Invalid("action", "Approval actions must be approve or reject.")
		}
	case "needs_attention":
		if in.Action != "replay" && in.Action != "cancel" {
			return nil, Invalid("action", "Needs-attention actions must be replay or cancel.")
		}
	case "failed_run":
		if in.Action != "replay" {
			return nil, Invalid("action", "Failed-run action must be replay.")
		}
	default:
		return nil, Invalid("kind", "kind must be approval, needs_attention, or failed_run.")
	}

	// Ownership check first: another account's app is always 404.
	a, err := c.loadOwnedAppByRef(in.App)
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	if err := actionInboxSupported(c.App, a); err != nil {
		return nil, err
	}

	// Idempotency key handling (same contract as non-standalone ops).
	var key *opKey
	if c.IdempotencyKey != "" {
		if !dropapi.IdempotencyKeyPattern.MatchString(c.IdempotencyKey) {
			return nil, &dropapi.Error{Status: 400, Code: dropapi.CodeInvalidIdempotencyKey, Message: "An idempotency key is 1-128 letters, digits, '.', '_', ':' or '-'."}
		}
		canonical, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		key = newOpKey(c.Auth.Id, c.IdempotencyKey, "inbox.act", canonical)
		if c.idempKeys != nil {
			unlock, err := key.lock(c.Request.Context(), c.idempKeys)
			if err != nil {
				return nil, err
			}
			defer unlock()
		}
		if stored, found, err := key.lookup(c.App); err != nil {
			return nil, err
		} else if found {
			c.replayed = true
			return stored, nil
		}
	}

	guestIdempKey := c.IdempotencyKey
	if guestIdempKey == "" {
		guestIdempKey = core.GenerateDefaultRandomId()
	}
	// Server always supplies actor_email from the authenticated caller (never client input).
	guestReq := dropapi.InboxActionRequest{
		ItemID:         in.ItemID,
		Kind:           in.Kind,
		Action:         in.Action,
		Comment:        in.Comment,
		ActorEmail:     c.Auth.Email(),
		IdempotencyKey: guestIdempKey,
	}
	payloadBytes, err := json.Marshal(guestReq)
	if err != nil {
		return nil, err
	}

	var jobID string
	err = c.App.RunInTransaction(func(tx core.App) error {
		id, qerr := queueInboxJob(tx, a, "inbox_action", string(payloadBytes))
		if qerr != nil {
			return qerr
		}
		jobID = id
		// Mark cached item as resolving optimistically (non-fatal if item wasn't cached yet).
		_ = waitExec(tx, "UPDATE inbox_items SET status='resolving' WHERE app={:a} AND item_id={:id}", dbx.Params{"a": a.Id, "id": in.ItemID})
		return WriteEvent(tx, EventRecord{
			Actor:  c.Auth.Id,
			App:    a.Id,
			Action: "inbox.act",
			Detail: map[string]any{
				"item_id":        in.ItemID,
				"kind":           in.Kind,
				"action":         in.Action,
				"job_id":         jobID,
				"comment_length": len(in.Comment),
			},
		})
	})
	if err != nil {
		return nil, err
	}

	pending := waitForInboxJobs(c.Request.Context(), c.App, []string{jobID}, inboxActWaitTimeout)

	var jobRow struct {
		State      string `db:"state"`
		StatusCode int    `db:"status_code"`
		ResultJSON string `db:"result_json"`
		Error      string `db:"error"`
	}
	if err := c.App.DB().NewQuery("SELECT state,status_code,result_json,error FROM drop_inbox_jobs WHERE id={:id}").
		Bind(dbx.Params{"id": jobID}).One(&jobRow); err != nil {
		return nil, err
	}
	if jobRow.State == "failed" {
		// Revert optimistic resolving status back if the guest refused.
		_ = waitExec(c.App, `UPDATE inbox_items SET status=CASE kind WHEN 'approval' THEN 'pending' WHEN 'needs_attention' THEN 'needs_attention' ELSE 'failed' END
			WHERE app={:a} AND item_id={:id} AND status='resolving'`, dbx.Params{"a": a.Id, "id": in.ItemID})
		if jobRow.StatusCode == 404 {
			return nil, NotFound("Inbox item")
		}
		if jobRow.StatusCode == 409 {
			msg := jobRow.Error
			if msg == "" {
				msg = "This inbox item was already decided."
			}
			return nil, Conflict("inbox_action_conflict", msg)
		}
		msg := jobRow.Error
		if msg == "" {
			msg = "The app could not apply this inbox action."
		}
		return nil, Conflict("inbox_action_failed", msg)
	}

	view, err := buildInboxView(c, "", "", 500, 0)
	if err != nil {
		return nil, err
	}
	var actionRes json.RawMessage
	if trimmed := strings.TrimSpace(jobRow.ResultJSON); trimmed != "" && json.Valid([]byte(trimmed)) {
		actionRes = json.RawMessage(trimmed)
	}
	out := dropapi.InboxActResult{
		OK:      true,
		Pending: len(pending) > 0,
		JobID:   jobID,
		AppID:   a.Id,
		ItemID:  in.ItemID,
		Kind:    in.Kind,
		Action:  in.Action,
		Result:  actionRes,
		Counts:  view.Counts,
		Items:   view.Items,
		Apps:    view.Apps,
		HasMore: view.HasMore,
	}
	if key != nil && !out.Pending {
		if encoded, merr := json.Marshal(out); merr == nil {
			_ = key.store(c.App, encoded, true)
		}
	}
	return out, nil
}

func maintainInboxJobs(app core.App, now time.Time) error {
	p := dbx.Params{"now": now.Unix(), "expiry": now.Add(-2 * time.Minute).Unix()}
	if err := waitExec(app, `UPDATE drop_inbox_jobs SET state='failed',error='timeout',finished_at={:now}
		WHERE state='pending' AND created < {:expiry}`, p); err != nil {
		return err
	}
	return waitExec(app, "DELETE FROM drop_inbox_jobs WHERE state!='pending' AND created < {:cut}", dbx.Params{"cut": now.Add(-24 * time.Hour).Unix()})
}
