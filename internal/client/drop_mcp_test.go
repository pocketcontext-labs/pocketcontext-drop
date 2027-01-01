package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/logger"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

// The operations the M6 ticket (decision 11) puts in drop_write, by role.
// Those not registered yet (releases in M5b, nodes and placements in M7) are
// expected once they are: TestMCPWriteOpsFollowTicket then asks for MCP: true
// on their specs.
var (
	ticketUserWrites  = []string{"backup.configure", "backup.create", "backup.restore", "backup.job_cancel", "backup.delete", "backup.import_begin", "backup.import_apply", "backup.download_link", "schedule.create", "schedule.update", "schedule.delete", "schedule.run", "inbox.sync", "inbox.act", "app.delete", "catalog.install", "app.rename", "app.upgrade", "app.set", "app.start", "app.stop", "secret.set", "secret.delete", "custom_domain.set", "custom_domain.check", "custom_domain.delete", "support.create", "support.reply", "support.update", "push.subscribe", "push.unsubscribe", "push.test", "demo.set_role"}
	ticketAdminWrites = []string{"app.delete", "app.suspend", "billing.adjust", "billing.reconcile_polar", "billing.configure", "catalog.upload", "catalog.publish", "catalog.listing_set", "catalog.listings_import", "catalog.archive", "catalog.upgrade_app", "catalog.approve", "catalog.revoke", "invite.create", "invite.revoke", "user.set", "waitlist.configure", "waitlist.invite", "waitlist.resend", "waitlist.revoke", "node.create", "node.rotate_secret", "node.set_state", "node.delete", "node.evacuate", "placement.set", "placement.clear", "support.reply", "support.update", "incident.update", "push.subscribe", "push.unsubscribe", "push.test", "demo.set_role"}
	ticketUserReads   = []string{"me", "apps", "app", "releases", "secrets", "status", "deletions", "usage", "events", "backups", "custom_domain", "schedules", "inbox", "credits", "catalog", "catalog_apps", "support_tickets", "support_ticket", "support_diagnostics", "push"} // usage: owner decision 6 of S3 metering (Phase 1)
	ticketAdminReads  = []string{"users", "app_directory", "invites", "waitlist", "nodes", "control_plane", "catalog_releases", "catalog_submissions", "billing_accounts", "waitlist_settings", "incidents", "wake_status", "wake_webhook"}
)

// mcpTool is one entry of tools/list.
type mcpTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	} `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    bool  `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
	} `json:"annotations"`
}

func listTools(t *testing.T, h *droptest.Hosted, bearer string) []mcpTool {
	t.Helper()
	w := h.MCP(bearer, "tools/list", map[string]any{})
	var out struct {
		Result struct {
			Tools []mcpTool `json:"tools"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Error != nil {
		t.Fatalf("tools/list: %d %s", w.Code, w.Body)
	}
	return out.Result.Tools
}

// toolAnswer is one tools/call answer: the raw body, whether the tool failed
// and the decoded text content.
type toolAnswer struct {
	Raw     string
	IsError bool
	Data    map[string]any
}

func (a toolAnswer) err() map[string]any {
	e, _ := a.Data["error"].(map[string]any)
	return e
}

func callTool(t *testing.T, h *droptest.Hosted, bearer, name string, args any) toolAnswer {
	t.Helper()
	w := h.MCP(bearer, "tools/call", map[string]any{"name": name, "arguments": args})
	answer := toolAnswer{Raw: w.Body.String()}
	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("tools/call %s: %d %s", name, w.Code, w.Body)
	}
	if out.Error != nil {
		answer.IsError = true
		return answer
	}
	answer.IsError = out.Result.IsError
	if len(out.Result.Content) == 1 {
		_ = json.Unmarshal([]byte(out.Result.Content[0].Text), &answer.Data)
	}
	return answer
}

// mustTool fails unless the tool succeeds and returns its data.
func mustTool(t *testing.T, h *droptest.Hosted, bearer, name string, args any) map[string]any {
	t.Helper()
	a := callTool(t, h, bearer, name, args)
	if a.IsError || a.Data == nil {
		t.Fatalf("%s %v: %s", name, args, a.Raw)
	}
	return a.Data
}

// wantToolError fails unless the tool answers an error with this status and code.
func wantToolError(t *testing.T, a toolAnswer, status int, code string) {
	t.Helper()
	e := a.err()
	if !a.IsError || e == nil || e["code"] != code || (status != 0 && e["status"] != float64(status)) {
		t.Errorf("want %d %s, got %s", status, code, a.Raw)
	}
}

func hostedMCP(t *testing.T) *droptest.Hosted {
	h := droptest.NewHosted(t, droptest.Options{MCPHandler: newMCPHandler, ProbeSocket: droptest.StartManifestProbe(t)})
	_, _, nodeToken := h.Node("mcp-node", "host-mcp")
	reportBody, _ := json.Marshal(map[string]any{
		"schema":           dropapi.ReportSchema,
		"hostId":           "host-mcp",
		"agentVersion":     "0.1.0",
		"desiredSeq":       0,
		"acceptedRevision": "",
		"nibrunner": map[string]any{
			"state":       "ready",
			"reportedAt":  "2026-11-20T10:00:00Z",
			"capacity":    map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 256 << 30},
			"allocatable": map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 256 << 30},
			"versions":    map[string]any{"agent": "0.1", dropapi.CustomPublicIngress: true, "cpuQuarterQuota": true},
		},
		"apps": []any{},
	})
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(reportBody)); w.Code != http.StatusOK {
		t.Fatalf("mcp node report: %d %s", w.Code, w.Body)
	}
	return h
}

func mcpCreateCustomApp(t *testing.T, h *droptest.Hosted, bearer, name string, seed byte, key ...string) (map[string]any, string) {
	t.Helper()
	link := mustTool(t, h, bearer, "drop_write", map[string]any{"op": "builder.build_upload", "input": map[string]any{}})
	path, _ := dig(link, "result", "path").(string)
	if !strings.HasPrefix(path, dropapi.UploadRoutePrefix) {
		t.Fatalf("builder.build_upload: %v", link)
	}
	res := h.Upload(path, droptest.ELF(4096, seed))
	if res.Code != http.StatusOK {
		t.Fatalf("build upload: %d %s", res.Code, res.Body)
	}
	var info struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &info); err != nil || info.SHA256 == "" {
		t.Fatalf("build upload body: %s", res.Body)
	}
	args := map[string]any{
		"op":    "builder.build_create",
		"input": map[string]any{"sha256": info.SHA256, "name": name, "multiplier": 1},
	}
	if len(key) > 0 {
		args["idempotency_key"] = key[0]
	}
	return mustTool(t, h, bearer, "drop_write", args), info.SHA256
}

func registeredOnly(names []string) []string {
	var out []string
	for _, n := range names {
		if _, ok := dropapi.Lookup(n); ok {
			out = append(out, n)
		}
	}
	return out
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// TestMCPToolsByRole: tools/list shows each role exactly drop_read and
// drop_write, with that role's enums and the read-only and destructive hints.
func TestMCPToolsByRole(t *testing.T) {
	h := hostedMCP(t)
	_, user := h.User("user@example.test", "user")
	_, dev := h.User("dev@example.test", "builder")
	_, admin := h.User("admin@example.test", "admin")
	enums := map[string][2][]string{}
	for name, session := range map[string]string{"user": user, "builder": dev, "admin": admin, "owner": h.Token(h.Owner())} {
		role := dropapi.RoleUser
		if name == "builder" {
			role = dropapi.RoleBuilder
		} else if name != "user" {
			role = dropapi.RoleAdmin
		}
		tools := listTools(t, h, h.OAuthToken(session))
		if len(tools) != 2 || tools[0].Name != "drop_read" || tools[1].Name != "drop_write" {
			t.Fatalf("%s tools: %+v", name, tools)
		}
		read, write := tools[0], tools[1]
		var whats []string
		for _, r := range dropReadsFor(role) {
			whats = append(whats, r.What)
		}
		if got := read.InputSchema.Properties["what"].Enum; !slices.Equal(got, whats) {
			t.Errorf("%s what enum %v, want %v", name, got, whats)
		}
		wantOps := mcpWriteNames(role)
		if got := write.InputSchema.Properties["op"].Enum; !slices.Equal(got, wantOps) {
			t.Errorf("%s op enum %v, want %v", name, got, wantOps)
		}
		if !read.Annotations.ReadOnlyHint || read.Annotations.DestructiveHint == nil || *read.Annotations.DestructiveHint {
			t.Errorf("%s drop_read hints %+v", name, read.Annotations)
		}
		if write.Annotations.ReadOnlyHint || write.Annotations.DestructiveHint == nil || !*write.Annotations.DestructiveHint {
			t.Errorf("%s drop_write hints %+v", name, write.Annotations)
		}
		wantWriteDesc := dropWriteDescription(wantOps, role != dropapi.RoleAdmin)
		if role == dropapi.RoleUser {
			wantWriteDesc = userWriteDescription + "\nBackup operations:\n" + userWriteTable(userBackupWrites) + "\nSchedule operations:\n" + userWriteTable(userScheduleWrites) + "\nAction Inbox operations:\n" + userWriteTable(userInboxWrites) + "\nCustom domain operations:\n" + userWriteTable(userCustomDomainWrites) + "\nSupport operations:\n" + userWriteTable(userSupportWrites) + "\nPush notification operations:\n" + userWriteTable(userPushWrites)
		} else if role != dropapi.RoleAdmin {
			wantWriteDesc = "Official apps suspend automatically and wake on HTTP requests. Read the catalog before creating or upgrading one. " + wantWriteDesc
		}
		if write.Description != wantWriteDesc || read.Description != dropReadDescription(role) {
			t.Errorf("%s descriptions differ from the generated ones", name)
		}
		if role == dropapi.RoleUser && strings.Contains(write.Description, "multiplier") {
			t.Errorf("user drop_write description leaked multiplier: %s", write.Description)
		}
		if role == dropapi.RoleBuilder && (!strings.Contains(write.Description, "backup.restore") || !strings.Contains(write.Description, "multiplier")) {
			t.Errorf("developer drop_write description missing backup/multiplier controls: %s", write.Description)
		}
		if role == dropapi.RoleBuilder && (!strings.Contains(write.Description, "passes through this conversation") || !strings.Contains(write.Description, "reader")) {
			t.Errorf("%s drop_write lacks the secret warning", name)
		}
		if role == dropapi.RoleAdmin && strings.Contains(write.Description, "passes through this conversation") {
			t.Errorf("%s drop_write should not include the secret warning", name)
		}
		if role == dropapi.RoleBuilder {
			if _, hasAll := read.InputSchema.Properties["all"]; hasAll {
				t.Errorf("developer drop_read schema should not expose admin-only 'all' property")
			}
		}
		enums[name] = [2][]string{read.InputSchema.Properties["what"].Enum, write.InputSchema.Properties["op"].Enum}
	}
	if reflect.DeepEqual(enums["user"], enums["admin"]) || !reflect.DeepEqual(enums["admin"], enums["owner"]) {
		t.Errorf("enums by role: %v", enums)
	}
	for _, op := range []string{"invite.create", "user.set", "catalog.upload", "catalog.publish", "catalog.archive", "catalog.upgrade_app", "catalog.approve", "catalog.revoke", "waitlist.invite", "waitlist.resend", "waitlist.revoke", "billing.adjust", "billing.reconcile_polar", "node.delete", "node.evacuate"} {
		if slices.Contains(enums["user"][1], op) || slices.Contains(enums["builder"][1], op) || !slices.Contains(enums["admin"][1], op) {
			t.Errorf("%s in the wrong enums", op)
		}
	}
	for _, op := range []string{"app.rename", "backup.delete", "backup.job_cancel", "backup.download_link"} {
		if !slices.Contains(enums["user"][1], op) || !slices.Contains(enums["builder"][1], op) || slices.Contains(enums["admin"][1], op) {
			t.Errorf("%s in the wrong enums: user=%v dev=%v admin=%v", op, enums["user"][1], enums["builder"][1], enums["admin"][1])
		}
	}
	for _, role := range []dropapi.Role{dropapi.RoleUser, dropapi.RoleBuilder} {
		inst := dropInstructions(role)
		for _, needle := range []string{"backup.download_link", "curl", "sha256"} {
			if !strings.Contains(inst, needle) {
				t.Errorf("%s instructions missing %q: %s", role, needle, inst)
			}
		}
	}
	adminInstructions := dropInstructions(dropapi.RoleAdmin)
	for _, needle := range []string{"catalog.upload", "catalog.publish", "catalog.archive", "catalog.upgrade_app", "curl -fsS -T FILE URL"} {
		if !strings.Contains(adminInstructions, needle) {
			t.Errorf("admin instructions missing %q: %s", needle, adminInstructions)
		}
	}
	for _, what := range []string{"users", "invites"} {
		if slices.Contains(enums["user"][0], what) || !slices.Contains(enums["admin"][0], what) {
			t.Errorf("what=%s in the wrong enums", what)
		}
	}
	// An unlisted tool is refused.
	if a := callTool(t, h, h.OAuthToken(user), "query", map[string]any{"sql": "SELECT 1"}); !a.IsError {
		t.Errorf("an unlisted tool answered: %s", a.Raw)
	}
}

// TestMCPWriteTableMatchesRegistry: drop_write's op enum and op table are
// exactly the registered operations with MCP set that the role may call,
// each row generated from its spec, and nothing else.
func TestMCPWriteTableMatchesRegistry(t *testing.T) {
	for _, role := range []dropapi.Role{dropapi.RoleUser, dropapi.RoleBuilder, dropapi.RoleAdmin} {
		var want []string
		for _, s := range dropapi.Specs() {
			if s.MCP && s.Allows(role) {
				if s.Read {
					t.Errorf("%s is a read with MCP set", s.Name)
				}
				want = append(want, s.Name)
			}
		}
		if got := dropapi.MCPWriteNames(role); !slices.Equal(got, want) || len(got) == 0 {
			t.Fatalf("%s enum %v, want %v", role, got, want)
		}
		description := dropWriteDescription(dropapi.MCPWriteNames(role), role != dropapi.RoleAdmin)
		table := description[strings.Index(description, "\nOperations:\n")+len("\nOperations:\n"):]
		var rows []string
		for _, line := range strings.Split(table, "\n") {
			rows = append(rows, strings.Fields(strings.TrimPrefix(line, "- "))[0])
		}
		if !slices.Equal(rows, want) {
			t.Errorf("%s table rows %v, want %v", role, rows, want)
		}
		for _, name := range want {
			spec, _ := dropapi.Lookup(name)
			if !strings.Contains(table, opTableRow(spec)) || !strings.Contains(opTableRow(spec), spec.Summary) {
				t.Errorf("%s: row for %s is not generated from its spec", role, name)
			}
		}
		for _, s := range dropapi.Specs() {
			if !slices.Contains(want, s.Name) && strings.Contains(table, "- "+s.Name+" ") {
				t.Errorf("%s table lists %s", role, s.Name)
			}
		}
	}
	if slices.Equal(dropapi.MCPWriteNames(dropapi.RoleUser), dropapi.MCPWriteNames(dropapi.RoleAdmin)) {
		t.Error("the op enums do not differ by role")
	}
	// The generated signature follows the input type.
	spec, _ := dropapi.Lookup("app.set")
	if got := opInputSignature(spec); !strings.HasPrefix(got, "{app, name?,") || !strings.Contains(got, "env?: {set?, unset?}") {
		t.Errorf("app.set signature %s", got)
	}
}

// TestMCPWriteOpsFollowTicket: drop_write offers exactly the ticket's
// operations that are registered. An operation from the list registered
// without MCP: true (or one added with it) fails here.
func TestMCPWriteOpsFollowTicket(t *testing.T) {
	user := registeredOnly(ticketUserWrites)
	admin := registeredOnly(ticketAdminWrites)
	if got := dropapi.MCPWriteNames(dropapi.RoleUser); !slices.Equal(sortedCopy(got), sortedCopy(user)) {
		t.Errorf("user ops %v, want %v (set MCP: true on the spec)", got, user)
	}
	if got := dropapi.MCPWriteNames(dropapi.RoleAdmin); !slices.Equal(sortedCopy(got), sortedCopy(admin)) {
		t.Errorf("admin ops %v, want %v (set MCP: true on the spec)", got, admin)
	}
	var user2, admin2 []string
	for _, r := range dropReadsFor(dropapi.RoleUser) {
		user2 = append(user2, r.What)
	}
	for _, r := range dropReadsFor(dropapi.RoleAdmin) {
		admin2 = append(admin2, r.What)
	}
	if !slices.Equal(user2, []string{"me", "apps", "app", "status", "deletions", "backups", "custom_domain", "schedules", "inbox", "credits", "catalog", "support_tickets", "support_ticket", "support_diagnostics", "push"}) || !slices.Equal(admin2, append(append([]string(nil), ticketUserReads...), ticketAdminReads...)) {
		t.Errorf("what values %v / %v", user2, admin2)
	}
}

// TestDropReadTable: every registered operation behind a `what` is a read of
// the listed role; the others answer "not available yet".
func TestDropReadTable(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range dropReads {
		if seen[r.What] {
			t.Errorf("what=%s twice", r.What)
		}
		seen[r.What] = true
		spec, registered := dropapi.Lookup(r.Op)
		if !registered {
			if !strings.Contains(dropReadDescription(dropapi.RoleAdmin), "- "+r.What+": "+r.Help) || !strings.Contains(dropReadDescription(dropapi.RoleAdmin), r.Help+" (not available yet)") && !strings.Contains(dropReadDescription(dropapi.RoleAdmin), r.Help+" (admin) (not available yet)") {
				t.Errorf("what=%s is not marked unavailable", r.What)
			}
			continue
		}
		if !spec.Read || spec.Role != r.Role {
			t.Errorf("what=%s: %s is read=%v role=%s, want a read of role %s", r.What, r.Op, spec.Read, spec.Role, r.Role)
		}
	}
	for _, op := range []string{"me", "app.list", "app.get", "secret.list", "event.list", "user.list", "invite.list"} {
		found := false
		for _, r := range dropReads {
			found = found || r.Op == op
		}
		if _, ok := dropapi.Lookup(op); !ok || !found {
			t.Errorf("read %s is not behind a what", op)
		}
	}
	if !slices.Equal(droppolicy.Observe.Tools, []string{"drop_read", "drop_write"}) || !slices.Equal(droppolicy.Observe.APIRoutes, []string{dropapi.Route}) {
		t.Errorf("observe policy %+v", droppolicy.Observe)
	}
}

// TestMCPReadsAndWrites: the user flow through both tools.
func TestMCPReadsAndWrites(t *testing.T) {
	h := hostedMCP(t)
	_, session := h.User("user@example.test", "builder")
	bearer := h.OAuthToken(session)
	me := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "me"})
	if me["email"] != "user@example.test" || me["admin"] != false {
		t.Fatalf("me %v", me)
	}
	created, sha256Val := mcpCreateCustomApp(t, h, bearer, "Hello", 1, "create-1")
	slug, _ := dig(created, "result", "app", "slug").(string)
	if created["op"] != "builder.build_create" || !strings.HasPrefix(slug, "dev-") {
		t.Fatalf("builder.build_create %v", created)
	}
	renamed := mustTool(t, h, bearer, "drop_write", map[string]any{"op": "app.rename", "input": map[string]any{"app": slug, "name": "Hello Renamed"}})
	if dig(renamed, "result", "app", "name") != "Hello Renamed" || dig(renamed, "result", "app", "slug") != slug {
		t.Fatalf("developer app.rename %v", renamed)
	}
	replay := mustTool(t, h, bearer, "drop_write", map[string]any{"op": "builder.build_create", "input": map[string]any{"sha256": sha256Val, "name": "Hello", "multiplier": 1}, "idempotency_key": "create-1"})
	if replay["replayed"] != true {
		t.Errorf("replay %v", replay)
	}
	resized := mustTool(t, h, bearer, "drop_write", map[string]any{"op": "app.resize", "input": map[string]any{"app": slug, "multiplier": 2}})
	if dig(resized, "result", "app", "memory_mib") != float64(512) {
		t.Errorf("app.resize %v", resized)
	}
	apps := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "apps", "limit": 10})
	if list, _ := apps["apps"].([]any); len(list) != 1 {
		t.Fatalf("apps %v", apps)
	}
	app := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "app", "app": slug})
	if dig(app, "app", "memory_mib") != float64(512) {
		t.Errorf("app %v", app)
	}
	events := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "events", "app": slug})
	if list, _ := events["events"].([]any); len(list) < 2 || dig(list[0], "action") != "app.resize" || dig(list[0], "actor_email") != "user@example.test" {
		t.Errorf("events %v", events)
	}
	mustTool(t, h, bearer, "drop_write", map[string]any{"op": "app.stop", "input": map[string]any{"app": slug}})

	// Argument checks answer without reaching the server.
	for args, code := range map[string]string{
		`{"what":"apps","app":"` + slug + `"}`: "invalid_arguments", // app.list takes no app
		`{"what":"secrets"}`:                   "invalid_arguments", // secret.list needs app
		`{"what":"nope"}`:                      "invalid_arguments",
		`{"what":"me","extra":1}`:              "invalid_arguments",
	} {
		var a map[string]any
		_ = json.Unmarshal([]byte(args), &a)
		wantToolError(t, callTool(t, h, bearer, "drop_read", a), 0, code)
	}
	for _, r := range dropReads {
		if _, ok := r.readSpec(); !ok && r.Role == dropapi.RoleUser {
			wantToolError(t, callTool(t, h, bearer, "drop_read", map[string]any{"what": r.What, "app": slug}), 0, "not_available")
		}
	}
	for _, args := range []map[string]any{
		{"op": "app.list"}, // a read
		{"op": "app.archive", "input": map[string]any{"app": slug}}, // not offered through MCP
		{"op": "nope"},
		{"op": "app.stop", "input": slug},
		{"op": "app.stop", "input": map[string]any{"app": slug}, "idempotency_key": "has space"},
	} {
		wantToolError(t, callTool(t, h, bearer, "drop_write", args), 0, "invalid_arguments")
	}
	// The server's own refusals come back with their status and code.
	wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": "builder.build_create", "input": map[string]any{"sha256": "bad", "name": "Bad", "multiplier": 1}}), 400, "invalid_input")
	wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": "app.set", "input": map[string]any{"app": slug, "bogus": 1}}), 400, "invalid_input")
}

// TestMCPAdminOpAsUserForbidden: a user who forces an admin operation or an
// admin read past the user server's enums gets 403 from the server.
func TestMCPAdminOpAsUserForbidden(t *testing.T) {
	h := hostedMCP(t)
	_, session := h.User("user@example.test", "user")
	bearer := h.OAuthToken(session)
	invite := h.Invite("someone@example.test", "user")
	for op, input := range map[string]map[string]any{
		"invite.create":       {"email": "new@example.test"},
		"invite.revoke":       {"invite": invite},
		"user.set":            {"user": "user@example.test", "role": "admin"},
		"billing.configure":   {"overdraft_limit": 200},
		"waitlist.configure":  {"enabled": false},
		"catalog.upload":      {"product": "demo", "version": "1.0.0", "commit_url": "https://github.com/example/demo/commit/" + strings.Repeat("a", 40)},
		"catalog.publish":     {"sha256": strings.Repeat("a", 64), "prefix": "demo"},
		"catalog.archive":     {"sha256": strings.Repeat("a", 64)},
		"catalog.upgrade_app": {"app": "missing"},
	} {
		wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": op, "input": input}), 403, "forbidden")
	}
	for _, args := range []map[string]any{{"what": "users"}, {"what": "invites"}, {"what": "billing_accounts"}, {"what": "waitlist_settings"}, {"what": "apps", "all": true}, {"what": "events", "all": true}} {
		wantToolError(t, callTool(t, h, bearer, "drop_read", args), 403, "forbidden")
	}
	// Developers are also refused admin billing/waitlist/catalog controls.
	_, devSession := h.User("dev-forbidden@example.test", "builder")
	devBearer := h.OAuthToken(devSession)
	wantToolError(t, callTool(t, h, devBearer, "drop_read", map[string]any{"what": "billing_accounts"}), 403, "forbidden")
	wantToolError(t, callTool(t, h, devBearer, "drop_read", map[string]any{"what": "waitlist_settings"}), 403, "forbidden")
	for op, input := range map[string]map[string]any{
		"billing.configure":   {"overdraft_limit": 200},
		"waitlist.configure":  {"enabled": false},
		"catalog.upload":      {"product": "demo", "version": "1.0.0", "commit_url": "https://github.com/example/demo/commit/" + strings.Repeat("a", 40)},
		"catalog.publish":     {"sha256": strings.Repeat("a", 64), "prefix": "demo"},
		"catalog.archive":     {"sha256": strings.Repeat("a", 64)},
		"catalog.upgrade_app": {"app": "missing"},
	} {
		wantToolError(t, callTool(t, h, devBearer, "drop_write", map[string]any{"op": op, "input": input}), 403, "forbidden")
	}
	if me := h.MustOp(session, "me", nil); me["role"] != "user" {
		t.Fatalf("the user became %v", me["role"])
	}
	if n, _ := h.App.CountRecords("invites", dbx.HashExp{"email_lower": "new@example.test"}); n != 0 {
		t.Fatal("a user created an invite")
	}
	// The same calls work for an admin.
	owner := h.OAuthToken(h.Token(h.Owner()))
	created := mustTool(t, h, owner, "drop_write", map[string]any{"op": "invite.create", "input": map[string]any{"email": "new@example.test"}})
	if url, _ := dig(created, "result", "sign_in_url").(string); url == "" {
		t.Errorf("invite.create %v", created)
	}
	if users := mustTool(t, h, owner, "drop_read", map[string]any{"what": "users"}); len(users["users"].([]any)) != 3 {
		t.Errorf("users %v", users)
	}
	// Admin can read and adjust negative credit allowance (overdraft_limit), default app limits, personal app limits, and waitlist mode via MCP.
	billingBefore := mustTool(t, h, owner, "drop_read", map[string]any{"what": "billing_accounts"})
	if got := dig(billingBefore, "settings", "overdraft_limit"); got != float64(50) {
		t.Fatalf("billing_accounts initial overdraft_limit = %v, want 50", got)
	}
	if got := dig(billingBefore, "settings", "default_unfunded_app_limit"); got != float64(2) {
		t.Fatalf("billing_accounts initial default_unfunded_app_limit = %v, want 2", got)
	}
	if got := dig(billingBefore, "settings", "default_funded_app_limit"); got != float64(10) {
		t.Fatalf("billing_accounts initial default_funded_app_limit = %v, want 10", got)
	}
	billingUpdated := mustTool(t, h, owner, "drop_write", map[string]any{
		"op": "billing.configure",
		"input": map[string]any{
			"overdraft_limit":            125,
			"default_unfunded_app_limit": 4,
			"default_funded_app_limit":   12,
		},
	})
	if got := dig(billingUpdated, "result", "overdraft_limit"); got != float64(125) {
		t.Fatalf("billing.configure overdraft_limit = %v, want 125", got)
	}
	if got := dig(billingUpdated, "result", "default_unfunded_app_limit"); got != float64(4) {
		t.Fatalf("billing.configure default_unfunded_app_limit = %v, want 4", got)
	}
	if got := dig(billingUpdated, "result", "default_funded_app_limit"); got != float64(12) {
		t.Fatalf("billing.configure default_funded_app_limit = %v, want 12", got)
	}
	if got := dig(billingUpdated, "result", "pack"); got != float64(500) {
		t.Fatalf("billing.configure clobbered pack = %v, want 500", got)
	}
	userUpdated := mustTool(t, h, owner, "drop_write", map[string]any{
		"op": "user.set",
		"input": map[string]any{
			"user":               "user@example.test",
			"unfunded_app_limit": 5,
			"funded_app_limit":   25,
		},
	})
	if got := dig(userUpdated, "result", "user", "unfunded_app_limit"); got != float64(5) {
		t.Fatalf("user.set unfunded_app_limit = %v, want 5", got)
	}
	if got := dig(userUpdated, "result", "user", "funded_app_limit"); got != float64(25) {
		t.Fatalf("user.set funded_app_limit = %v, want 25", got)
	}
	// Customer MCP drop_read(what="me") and drop_read(what="credits") surface aligned soft-limit guidance early.
	mustTool(t, h, owner, "drop_write", map[string]any{
		"op":    "user.set",
		"input": map[string]any{"user": "user@example.test", "unfunded_app_limit": 0, "funded_app_limit": 25},
	})
	userMe := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "me"})
	userCredits := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits"})
	if dig(userMe, "credits", "app_limit_reached") != true || dig(userMe, "credits", "app_limit_next_step") != "add_credits" {
		t.Fatalf("MCP drop_read(me) missing soft-limit guidance: %+v", userMe)
	}
	if dig(userCredits, "state", "app_limit_reached") != true || dig(userCredits, "state", "app_limit_message") != dig(userMe, "credits", "app_limit_message") {
		t.Fatalf("MCP drop_read(credits) drifted from drop_read(me): credits=%+v me=%+v", userCredits, userMe)
	}
	mustTool(t, h, owner, "drop_write", map[string]any{
		"op":    "user.set",
		"input": map[string]any{"user": "user@example.test", "unfunded_app_limit": 5, "funded_app_limit": 25},
	})
	wsBefore := mustTool(t, h, owner, "drop_read", map[string]any{"what": "waitlist_settings"})
	if wsBefore["enabled"] != true {
		t.Fatalf("waitlist_settings initial = %v, want enabled=true", wsBefore)
	}
	wsUpdated := mustTool(t, h, owner, "drop_write", map[string]any{
		"op":    "waitlist.configure",
		"input": map[string]any{"enabled": false},
	})
	if got := dig(wsUpdated, "result", "enabled"); got != false {
		t.Fatalf("waitlist.configure result = %v, want enabled=false", wsUpdated)
	}
	wsAfter := mustTool(t, h, owner, "drop_read", map[string]any{"what": "waitlist_settings"})
	if wsAfter["enabled"] != false {
		t.Fatalf("waitlist_settings after = %v, want enabled=false", wsAfter)
	}
}

// TestMCPIsolation (plan section 9, MCP): users A and B and the owner O, an
// admin, through OAuth grants. Each account reads and changes only its own
// apps, secrets and events through the tools; another account's app is a 404;
// admins read everything and change only their own.
func TestMCPIsolation(t *testing.T) {
	h := hostedMCP(t)
	_, sessionA := h.User("a@example.test", "builder")
	_, sessionB := h.User("b@example.test", "builder")
	a, b, o := h.OAuthToken(sessionA), h.OAuthToken(sessionB), h.OAuthToken(h.Token(h.Owner()))
	createdA, _ := mcpCreateCustomApp(t, h, a, "A", 11)
	createdB, _ := mcpCreateCustomApp(t, h, b, "B", 12)
	appA, slugA := dig(createdA, "result", "app", "id").(string), dig(createdA, "result", "app", "slug").(string)
	appB, slugB := dig(createdB, "result", "app", "id").(string), dig(createdB, "result", "app", "slug").(string)
	mustTool(t, h, a, "drop_write", map[string]any{"op": "secret.set", "input": map[string]any{"app": appA, "name": "TOKEN", "value": "synthetic"}})
	mustTool(t, h, b, "drop_write", map[string]any{"op": "secret.set", "input": map[string]any{"app": appB, "name": "TOKEN", "value": "synthetic"}})

	// Lists: own apps and events for each developer; admins see all apps and events (metadata only).
	for bearer, want := range map[string]string{a: appA, b: appB} {
		apps := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "apps"})["apps"].([]any)
		if len(apps) != 1 || dig(apps[0], "id") != want {
			t.Errorf("apps %v, want only %s", apps, want)
		}
		events := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "events"})["events"].([]any)
		if len(events) != 2 {
			t.Errorf("events %v", events)
		}
		for _, e := range events {
			if dig(e, "app") != want {
				t.Errorf("another account's event: %v", e)
			}
		}
	}
	if all := mustTool(t, h, o, "drop_read", map[string]any{"what": "apps", "all": true})["apps"].([]any); len(all) != 2 {
		t.Errorf("admin should see both custom apps, got %v", all)
	}
	var sawAdminCustomEvent bool
	for _, ev := range mustTool(t, h, o, "drop_read", map[string]any{"what": "events", "all": true})["events"].([]any) {
		if appID := dig(ev, "app"); appID == appA || appID == appB {
			sawAdminCustomEvent = true
		}
	}
	if !sawAdminCustomEvent {
		t.Error("admin should see custom app events in all=true")
	}

	// Account archive ownership is independent of ordinary administrative app visibility.
	_, err := h.App.DB().NewQuery(`INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created)
	  SELECT 'bbbbbbbbbbbbbbb',owner,id,nib_app_id,name,'synthetic-digest',1,'pending',unixepoch() FROM apps WHERE id={:a}`).Bind(dbx.Params{"a": appB}).Execute()
	if err != nil {
		t.Fatal(err)
	}
	for bearer, want := range map[string]int{a: 0, b: 1, o: 0} {
		copies := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "backups"})["backups"].([]any)
		if len(copies) != want {
			t.Fatalf("visible backups %v, want %d", copies, want)
		}
	}
	// Every read and write on B's app, by id and by slug: 404 for A.
	for _, ref := range []string{appB, slugB} {
		for _, what := range []string{"app", "secrets", "events", "usage"} {
			wantToolError(t, callTool(t, h, a, "drop_read", map[string]any{"what": what, "app": ref}), 404, "not_found")
		}
		for op, input := range map[string]map[string]any{
			"app.rename": {"name": "Hijacked"}, "app.set": {"name": "Hijacked"}, "app.start": {}, "app.stop": {}, "backup.create": {}, "backup.configure": {"enabled": true},
			"secret.set": {"name": "TOKEN", "value": "x"}, "secret.delete": {"name": "TOKEN"},
		} {
			input["app"] = ref
			wantToolError(t, callTool(t, h, a, "drop_write", map[string]any{"op": op, "input": input}), 404, "not_found")
		}
	}
	// Usage, app, secrets metadata: A reads its own; admins can read A's custom app (never secret values)
	// while owner-only writes stay forbidden for admins.
	if got := mustTool(t, h, a, "drop_read", map[string]any{"what": "usage", "app": slugA}); dig(got, "app") != appA {
		t.Errorf("own usage %v", got)
	}
	if got := mustTool(t, h, o, "drop_read", map[string]any{"what": "usage", "app": appA}); dig(got, "app") != appA {
		t.Errorf("admin custom usage %v", got)
	}
	if got := mustTool(t, h, o, "drop_read", map[string]any{"what": "app", "app": appA}); dig(got, "app", "id") != appA {
		t.Errorf("admin custom app %v", got)
	}
	secList := mustTool(t, h, o, "drop_read", map[string]any{"what": "secrets", "app": appA})["secrets"].([]any)
	if len(secList) != 1 || dig(secList[0], "name") != "TOKEN" || dig(secList[0], "value") != nil {
		t.Errorf("admin custom secrets metadata %v", secList)
	}
	wantToolError(t, callTool(t, h, a, "drop_write", map[string]any{"op": "app.suspend", "input": map[string]any{"app": appA, "suspended": true}}), 403, "forbidden")
	mustTool(t, h, o, "drop_write", map[string]any{"op": "app.suspend", "input": map[string]any{"app": appA, "suspended": true, "reason": "abuse"}})
	mustTool(t, h, o, "drop_write", map[string]any{"op": "app.suspend", "input": map[string]any{"app": appA, "suspended": false}})
	// Developers can read their own custom incidents (and cannot pass admin-only origin/node filters).
	if got := mustTool(t, h, a, "drop_read", map[string]any{"what": "incidents"}); got["incidents"] == nil {
		t.Errorf("developer incidents %v", got)
	}
	wantToolError(t, callTool(t, h, o, "drop_write", map[string]any{"op": "app.rename", "input": map[string]any{"app": appA, "name": "Admin was here"}}), 403, "forbidden")
	wantToolError(t, callTool(t, h, o, "drop_write", map[string]any{"op": "app.set", "input": map[string]any{"app": appA, "name": "Admin was here"}}), 403, "forbidden")
	wantToolError(t, callTool(t, h, o, "drop_write", map[string]any{"op": "secret.delete", "input": map[string]any{"app": appA, "name": "TOKEN"}}), 403, "forbidden")
	for _, id := range []string{appA, appB} {
		record, _ := h.App.FindRecordById("apps", id)
		if name := record.GetString("name"); name != "A" && name != "B" || record.GetString("desired_state") != "on-request" {
			t.Errorf("app %s changed: %s %s", id, name, record.GetString("desired_state"))
		}
	}
	if n, _ := h.App.CountRecords("app_secret_names"); n != 2 {
		t.Errorf("%d secret names", n)
	}
	// Releases, status, upload links and deploys on B's app: 404 for A.
	link := mustTool(t, h, b, "drop_write", map[string]any{"op": "builder.upload_link", "input": map[string]any{"app": appB}})
	path, _ := dig(link, "result", "path").(string)
	if w := h.Upload(path, droptest.ELF(4096, 3)); w.Code != http.StatusOK {
		t.Fatalf("B's upload: %d %s", w.Code, w.Body)
	}
	releasesB := mustTool(t, h, b, "drop_read", map[string]any{"what": "releases", "app": appB})["releases"].([]any)
	releaseB := dig(releasesB[0], "id").(string)
	for _, ref := range []string{appB, slugB} {
		for _, what := range []string{"releases", "status"} {
			wantToolError(t, callTool(t, h, a, "drop_read", map[string]any{"what": what, "app": ref}), 404, "not_found")
		}
		for op, input := range map[string]map[string]any{
			"builder.upload_link": {}, "builder.deploy": {"release": releaseB},
		} {
			input["app"] = ref
			wantToolError(t, callTool(t, h, a, "drop_write", map[string]any{"op": op, "input": input}), 404, "not_found")
		}
	}
	wantToolError(t, callTool(t, h, a, "drop_write", map[string]any{"op": "builder.deploy", "input": map[string]any{"app": appA, "release": releaseB}}), 404, "not_found")
	// Nodes and placements are admins' only.
	n1, _, nodeToken := h.Node("node-one", "host-mcp-0001")
	wantToolError(t, callTool(t, h, a, "drop_read", map[string]any{"what": "nodes"}), 403, "forbidden")
	beforePlacements, _ := h.App.CountRecords("placements")
	for op, input := range map[string]map[string]any{
		"node.create": {"name": "mine", "host_id": "h-2"}, "node.rotate_secret": {"node": n1},
		"node.set_state": {"node": n1, "state": "disabled"}, "node.evacuate": {"node": n1, "dry_run": true}, "placement.set": {"app": appA, "node": n1}, "placement.clear": {"app": appA},
	} {
		wantToolError(t, callTool(t, h, a, "drop_write", map[string]any{"op": op, "input": input}), 403, "forbidden")
	}
	if n, _ := h.App.CountRecords("placements"); n != beforePlacements {
		t.Errorf("placements changed from %d to %d", beforePlacements, n)
	}
	// A node token is not an OAuth grant: /mcp refuses it.
	if w := h.MCP("Bearer "+nodeToken, "tools/list", map[string]any{}); w.Code != http.StatusUnauthorized {
		t.Errorf("node token on /mcp: %d %s", w.Code, w.Body)
	}
	// One grant is one account: A's token never acts as B or O.
	if me := mustTool(t, h, a, "drop_read", map[string]any{"what": "me"}); me["email"] != "a@example.test" {
		t.Errorf("A's token is %v", me["email"])
	}
}

func TestSuspensionRevokesMCPGrant(t *testing.T) {
	h := hostedMCP(t)
	user, session := h.User("mcp@example.test", "user")
	bearer := h.OAuthToken(session)
	admin := h.Token(h.Owner())
	for _, suspended := range []bool{true, false} {
		h.MustOp(admin, "user.set", map[string]any{"user": user.Id, "suspended": suspended})
		if w := h.MCP(bearer, "tools/list", map[string]any{}); w.Code != http.StatusUnauthorized {
			t.Fatalf("prior MCP grant after suspended=%t: %d", suspended, w.Code)
		}
	}
}

// echoingStore refuses every call with an error that echoes the value.
type echoingStore struct{}

func (echoingStore) Put(_ context.Context, name, value string) (int64, error) {
	return 0, fmt.Errorf("store refused %s = %s", name, value)
}
func (echoingStore) Delete(context.Context, string) error { return fmt.Errorf("store refused delete") }

func dumpDB(t *testing.T, db dbx.Builder) string {
	t.Helper()
	var tables []string
	if err := db.NewQuery("SELECT name FROM sqlite_master WHERE type = 'table'").Column(&tables); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, table := range tables {
		rows, err := db.NewQuery("SELECT * FROM `" + table + "`").Rows()
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			for _, v := range values {
				if b, ok := v.([]byte); ok {
					out.Write(b)
				} else {
					fmt.Fprint(&out, v)
				}
				out.WriteByte('\n')
			}
		}
		rows.Close()
	}
	return out.String()
}

// TestMCPSecretSentinel (decision 9): a secret value set through drop_write
// reaches the secret store, marked set_via mcp, and nothing else: no MCP
// answer (success, refusals, argument errors, a failing store), no observe
// diagnostic, no log line, no database record.
func TestMCPSecretSentinel(t *testing.T) {
	// Diagnostics go to standard error; capture it for the whole test.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = writer
	captured := make(chan string)
	go func() {
		data, _ := io.ReadAll(reader)
		captured <- string(data)
	}()
	restored := false
	restore := func() string {
		if restored {
			return ""
		}
		restored = true
		os.Stderr = stderr
		writer.Close()
		return <-captured
	}
	defer restore()
	var std bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&std)
	defer log.SetOutput(previous)

	h := hostedMCP(t)
	handler, ok := h.App.Logger().Handler().(*logger.BatchHandler)
	if !ok {
		t.Fatalf("logger handler %T", h.App.Logger().Handler())
	}
	handler.SetLevel(slog.Level(-99999))
	random := make([]byte, 12)
	_, _ = rand.Read(random)
	sentinel := "SENTINEL-" + hex.EncodeToString(random)

	_, session := h.User("user@example.test", "builder")
	_, otherSession := h.User("other@example.test", "builder")
	bearer, other := h.OAuthToken(session), h.OAuthToken(otherSession)
	var answers []string
	call := func(bearer, tool string, args any) toolAnswer {
		a := callTool(t, h, bearer, tool, args)
		answers = append(answers, a.Raw)
		return a
	}
	write := func(bearer string, args map[string]any) toolAnswer { return call(bearer, "drop_write", args) }
	createdSentinel, _ := mcpCreateCustomApp(t, h, bearer, "Sentinel", 21)
	sentinelApp := dig(createdSentinel, "result", "app", "slug").(string)
	setInput := func(name, value string) map[string]any {
		return map[string]any{"app": sentinelApp, "name": name, "value": value}
	}
	set := write(bearer, map[string]any{"op": "secret.set", "input": setInput("FROM_MCP", sentinel), "idempotency_key": "set-1"})
	if set.IsError {
		t.Fatal(set.Raw)
	}
	secret, _ := dig(set.Data, "result", "secret").(map[string]any)
	if secret["set_via"] != "mcp" || secret["name"] != "FROM_MCP" || secret["length"] != float64(len(sentinel)) {
		t.Fatalf("secret.set result %v", set.Data)
	}
	if keys := slices.Sorted(func(yield func(string) bool) {
		for k := range secret {
			if !yield(k) {
				return
			}
		}
	}); !slices.Equal(keys, []string{"length", "name", "set_via", "updated"}) {
		t.Errorf("secret.set returns %v", keys)
	}
	// Refusals, by the server and by the tool's own argument checks.
	for _, a := range []toolAnswer{
		write(bearer, map[string]any{"op": "secret.set", "input": setInput("lower", sentinel)}),
		write(bearer, map[string]any{"op": "secret.set", "input": setInput("HOME", sentinel)}),
		write(bearer, map[string]any{"op": "secret.set", "input": setInput("TOO_LONG", sentinel+strings.Repeat("x", 4096))}),
		write(bearer, map[string]any{"op": "secret.set", "input": map[string]any{"app": sentinelApp, "name": "X", "value": sentinel, "extra": sentinel}}),
		write(other, map[string]any{"op": "secret.set", "input": setInput("FROM_MCP", sentinel)}),
		write(bearer, map[string]any{"op": sentinel, "input": setInput("FROM_MCP", sentinel)}),
		write(bearer, map[string]any{"op": "secret.set", "input": sentinel}),
		write(bearer, map[string]any{"op": "secret.set", "input": setInput("FROM_MCP", sentinel), "idempotency_key": sentinel + " !"}),
		write(bearer, map[string]any{"op": "secret.set", "input": setInput("FROM_MCP", sentinel), sentinel: sentinel}),
		write(bearer, map[string]any{"op": "invite.create", "input": map[string]any{"email": sentinel}}),
		call(bearer, "drop_read", map[string]any{"what": sentinel}),
		call(bearer, "drop_read", map[string]any{"what": "secrets", "app": sentinel}),
		call(bearer, "drop_read", map[string]any{"what": "me", "value": sentinel}),
		call(bearer, sentinel, map[string]any{"value": sentinel}),
	} {
		if !a.IsError {
			t.Fatalf("accepted: %s", a.Raw)
		}
	}
	// A failing store whose error echoes the value: a generic answer.
	dropserver.SetServices(h.App, dropserver.Services{Secrets: echoingStore{}})
	if a := write(bearer, map[string]any{"op": "secret.set", "input": setInput("FROM_MCP", sentinel)}); a.err()["code"] != dropapi.CodeSecretStoreFailed {
		t.Fatalf("failing store: %s", a.Raw)
	}
	dropserver.SetServices(h.App, dropserver.Services{Secrets: h.Secrets})
	// Every read.
	for _, what := range []string{"secrets", "app", "events"} {
		a := call(bearer, "drop_read", map[string]any{"what": what, "app": sentinelApp})
		if a.IsError {
			t.Fatalf("%s: %s", what, a.Raw)
		}
		if what == "secrets" {
			s := a.Data["secrets"].([]any)[0].(map[string]any)
			if _, has := s["version"]; has || s["set_via"] != "mcp" {
				t.Errorf("what=secrets returns %v", s)
			}
		}
	}
	call(bearer, "drop_read", map[string]any{"what": "apps"})

	// The control: the store holds the value.
	nib := h.MustOp(session, "app.get", map[string]any{"app": sentinelApp})["app"].(map[string]any)["nib_app_id"].(string)
	if v, err := h.Secrets.Get(context.Background(), "/drop/apps/"+nib[2:]+"/FROM_MCP", 1); err != nil || v != sentinel {
		t.Fatalf("the store does not hold the value: %v", err)
	}
	for i, answer := range answers {
		if strings.Contains(answer, sentinel) {
			t.Errorf("answer %d holds the secret: %s", i, answer)
		}
	}
	if records := dumpDB(t, h.App.DB()); strings.Contains(records, sentinel) {
		t.Error("a database record holds the secret")
	} else if !strings.Contains(records, "FROM_MCP") {
		t.Error("the records dump misses the secret name")
	}
	if err := handler.WriteAll(context.WithValue(context.Background(), logger.BlockKey, true)); err != nil {
		t.Fatal(err)
	}
	if logs := dumpDB(t, h.App.AuxDB()); strings.Contains(logs, sentinel) {
		t.Error("a log line holds the secret")
	} else if !strings.Contains(logs, "Drop secret store failed") {
		t.Error("the store failure was not logged")
	}
	if strings.Contains(std.String(), sentinel) {
		t.Error("the standard log holds the secret")
	}
	diagnostics := restore()
	if strings.Contains(diagnostics, sentinel) {
		t.Error("a diagnostic holds the secret")
	}
	for _, want := range []string{`"event":"mcp_complete"`, `"tool":"drop_write"`, `"api_route":"/api/drop/op"`, `"tool":"unknown"`} {
		if !strings.Contains(diagnostics, want) {
			t.Errorf("diagnostics lack %s", want)
		}
	}
	// The same with internal/leakscan: encoded copies and the raw data files.
	sources := []leakscan.Source{leakscan.DB("database", h.App.DB()), leakscan.DB("log database", h.App.AuxDB()),
		leakscan.Path(h.App.DataDir()), leakscan.Text("standard log", std.String()), leakscan.Text("MCP diagnostics", diagnostics)}
	for i, answer := range answers {
		sources = append(sources, leakscan.Text(fmt.Sprintf("MCP answer %d", i), answer))
	}
	leakscan.Require(t, []leakscan.Sentinel{{Label: "secret value", Value: sentinel}}, sources...)
}

// The same OAuth grant must gain and lose private operations as the account
// changes, including on catalog-only installations and for an administrator.
func TestMCPDeveloperAccess(t *testing.T) {
	h := hostedMCP(t)
	admin := h.Token(h.Owner())
	_, testerSession := h.User("preview@sample.test", "user")
	testerToken := h.OAuthToken(testerSession)
	for _, role := range []string{"admin", "user"} {
		account, session := h.User(role+"-developer@example.test", role)
		token := h.OAuthToken(session)
		uploadWrite := map[string]any{"op": "builder.build_upload", "input": map[string]any{}}
		roles := []string{"user", "builder", "user"}
		if role == "admin" {
			roles = []string{"admin"}
		}
		for _, assigned := range roles {
			enabled := assigned == "builder"
			h.MustOp(admin, "user.set", map[string]any{"user": account.Id, "role": assigned})
			tools := listTools(t, h, token)
			if len(tools) != 2 || slices.Contains(tools[0].InputSchema.Properties["what"].Enum, "shared") {
				t.Fatalf("%s unexpected tools: %+v", role, tools)
			}
			readWhats := tools[0].InputSchema.Properties["what"].Enum
			if slices.Contains(readWhats, "private_build") != enabled {
				t.Errorf("%s wrong exposure of what=private_build (developer %t): %v", role, enabled, readWhats)
			}
			names := tools[1].InputSchema.Properties["op"].Enum
			for _, name := range []string{"builder.build_upload", "builder.build_complete", "builder.build_create", "builder.upload_link", "builder.upload_complete", "builder.deploy"} {
				if slices.Contains(names, name) != enabled || strings.Contains(tools[1].Description, "- "+name+" ") != enabled {
					t.Errorf("%s wrong exposure of %s (developer %t): %v", role, name, enabled, names)
				}
			}
			if slices.Contains(names, "node.create") != (role == "admin") || slices.Contains(names, "catalog.install") != (role == "user") {
				t.Errorf("%s lost its ordinary schema: %v", role, names)
			}
			if self := mustTool(t, h, token, "drop_read", map[string]any{"what": "me"}); (self["role"] == "builder") != enabled {
				t.Fatalf("me did not reflect the grant: %v", self)
			}
			if !enabled {
				wantToolError(t, callTool(t, h, token, "drop_write", uploadWrite), 403, "forbidden")
				wantToolError(t, callTool(t, h, token, "drop_read", map[string]any{"what": "private_build"}), 403, "forbidden")
				continue
			}
			if status := mustTool(t, h, token, "drop_read", map[string]any{"what": "private_build"}); status["pending_upload"] != false {
				t.Fatalf("unexpected initial private_build status: %v", status)
			}
			result, _ := mcpCreateCustomApp(t, h, token, "Private build", 31, "create-build")
			app := result["result"].(map[string]any)["app"].(map[string]any)
			if app["owner"] != account.Id || !strings.HasPrefix(app["slug"].(string), "dev-") {
				t.Fatalf("%s created an unexpected app: %v", role, app)
			}
			upload := mustTool(t, h, token, "drop_write", map[string]any{"op": "builder.upload_link", "input": map[string]any{"app": app["id"]}})
			if path, _ := dig(upload, "result", "path").(string); !strings.HasPrefix(path, dropapi.UploadRoutePrefix) {
				t.Fatalf("missing one-time upload path for %s", role)
			}
			wantToolError(t, callTool(t, h, testerToken, "drop_read", map[string]any{"what": "app", "app": app["id"]}), 404, "not_found")
		}
	}
}

func TestOfficialUserAppControls(t *testing.T) {
	h := hostedMCP(t)
	_, session := h.User("catalog-user@example.test", "user")
	bearer := h.OAuthToken(session)
	if names := mcpWriteNames(dropapi.RoleUser); !slices.Equal(names, []string{"catalog.install", "app.rename", "app.upgrade", "app.delete", "backup.configure", "backup.create", "backup.restore", "backup.job_cancel", "backup.delete", "backup.import_begin", "backup.import_apply", "backup.download_link", "schedule.create", "schedule.update", "schedule.delete", "schedule.run", "inbox.sync", "inbox.act", "custom_domain.set", "custom_domain.check", "custom_domain.delete", "support.create", "support.reply", "support.update", "push.subscribe", "push.unsubscribe", "push.test"}) {
		t.Fatalf("official user writes: %v", names)
	}
	wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": "app.resize"}), 403, "forbidden")
	creditsRead := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits"})
	if _, ok := creditsRead["state"].(map[string]any); !ok {
		t.Fatalf("user what=credits: %v", creditsRead)
	}
	for _, what := range []string{"releases", "secrets", "events", "usage"} {
		wantToolError(t, callTool(t, h, bearer, "drop_read", map[string]any{"what": what}), 403, "forbidden")
	}
	for key, value := range map[string]any{"sha256": "digest", "multiplier": 1, "allow_archived": true} {
		input := map[string]any{"product": "crew", "name": "My Crew", key: value}
		wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": "catalog.install", "input": input}), 0, "invalid_arguments")
	}
	// Standard users cannot pass explicit multiplier on backup restore or import operations.
	for op, input := range map[string]map[string]any{
		"backup.restore":       {"backup": "b1", "new_name": "Clone", "multiplier": 4},
		"backup.import_begin":  {"product": "crew", "bytes": 100, "multiplier": 4},
		"backup.import_apply":  {"backup": "b1", "new_name": "Imported", "multiplier": 4},
		"backup.download_link": {"backup": "b1", "extra": true},
	} {
		wantToolError(t, callTool(t, h, bearer, "drop_write", map[string]any{"op": op, "input": input}), 0, "invalid_arguments")
	}
	backupsRead := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "backups"})
	if prods, ok := backupsRead["import_products"].([]any); ok {
		for _, item := range prods {
			if _, has := item.(map[string]any)["minimum_multiplier"]; has {
				t.Fatalf("user what=backups leaked minimum_multiplier: %v", item)
			}
		}
	}
	catalog := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "catalog"})
	if _, ok := catalog["products"].([]any); !ok || catalog["apps"] == nil || len(catalog) != 2 {
		t.Fatalf("official user catalog: %v", catalog)
	}
	admin := h.Token(h.Owner())
	link := h.MustOp(admin, "catalog.upload", map[string]any{
		"product": "demo", "version": "1.0.0",
		"commit_url": "https://github.com/example/demo/commit/" + strings.Repeat("a", 40),
	})
	upload := h.Upload(link["path"].(string), droptest.ELF(4096, 51))
	if upload.Code != http.StatusOK {
		t.Fatalf("catalog fixture upload: %d %s", upload.Code, upload.Body)
	}
	var candidate struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal(upload.Body.Bytes(), &candidate); err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": candidate.SHA256, "prefix": "demo"})
	installed := mustTool(t, h, bearer, "drop_write", map[string]any{
		"op": "catalog.install", "input": map[string]any{"product": "demo", "name": "Manifest default"},
	})
	id, ok := dig(installed, "result", "app", "id").(string)
	if !ok {
		t.Fatalf("installed app: %v", installed)
	}
	app := h.MustOp(session, "app.get", map[string]any{"app": id})["app"]
	if dig(app, "memory_mib") != float64(256) || dig(app, "disk_mib") != float64(2048) {
		t.Fatalf("MCP installation did not use the release manifest: %v", app)
	}
}

func TestMCPAppIDWithOptionalDPrefixAndIsolation(t *testing.T) {
	h := hostedMCP(t)

	admin := h.Token(h.Owner())
	userA, sessionA := h.User("sites-a@example.test", "user")
	bearerA := h.OAuthToken(sessionA)
	_, sessionB := h.User("sites-b@example.test", "user")
	bearerB := h.OAuthToken(sessionB)

	// Fund user A with positive credits so custom_domain.set succeeds.
	if r := h.Op(admin, "billing.adjust", map[string]any{
		"account": userA.Id, "microcredits": int64(500_000_000),
	}, "topup-a-dprefix"); r.Status != http.StatusOK {
		t.Fatalf("billing.adjust = %d %s", r.Status, r.Raw)
	}

	// Publish a catalog release supporting custom_domain_v1 and install as user A.
	link := h.MustOp(admin, "catalog.upload", map[string]any{
		"product": "demo", "version": "1.0.0",
		"commit_url": "https://github.com/example/demo/commit/" + strings.Repeat("b", 40),
	})
	upload := h.Upload(link["path"].(string), droptest.ELF(4096, 77))
	if upload.Code != http.StatusOK {
		t.Fatalf("catalog upload: %d %s", upload.Code, upload.Body)
	}
	var candidate struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal(upload.Body.Bytes(), &candidate); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.DB().NewQuery(`UPDATE drop_beta_probes SET manifest={:m} WHERE digest={:d}`).
		Bind(dbx.Params{
			"d": candidate.SHA256,
			"m": `{"schema":"drop.manifest/v1","app":"demo","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"optional":["custom_domain_v1"],"minimum":{"cpu_quarters":1,"memory_mib":256,"disk_mib":1024}}`,
		}).Execute(); err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": candidate.SHA256, "prefix": "demo"})

	installed := mustTool(t, h, bearerA, "drop_write", map[string]any{
		"op": "catalog.install", "input": map[string]any{"product": "demo", "name": "My Site"},
	})
	id := dig(installed, "result", "app", "id").(string)
	prefixedID := "d-" + id

	dropserver.SetServices(h.App, dropserver.Services{
		Secrets:         h.Secrets,
		Releases:        h.Releases,
		AppDomain:       droptest.AppDomain,
		CustomHostnames: dnsx.NewFakeCustomHostnames(true),
	})

	// drop_read accepts both canonical <id> and NibRunner d-<id>.
	for _, ref := range []string{id, prefixedID} {
		gotApp := mustTool(t, h, bearerA, "drop_read", map[string]any{"what": "app", "app": ref})
		if dig(gotApp, "app", "id") != id {
			t.Fatalf("what=app ref=%q: got %v", ref, gotApp)
		}
		gotStatus := mustTool(t, h, bearerA, "drop_read", map[string]any{"what": "status", "app": ref})
		if dig(gotStatus, "app") != id {
			t.Fatalf("what=status ref=%q: got %v", ref, gotStatus)
		}
		gotCD := mustTool(t, h, bearerA, "drop_read", map[string]any{"what": "custom_domain", "app": ref})
		if supported, _ := gotCD["supported"].(bool); !supported {
			t.Fatalf("what=custom_domain ref=%q: expected supported=true, got %v", ref, gotCD)
		}
		gotSched := mustTool(t, h, bearerA, "drop_read", map[string]any{"what": "schedules", "app": ref})
		if _, ok := gotSched["schedules"].([]any); !ok {
			t.Fatalf("what=schedules ref=%q: got %v", ref, gotSched)
		}
	}
	// what=backups works cleanly for user A alongside custom_domain operations.
	gotBackups := mustTool(t, h, bearerA, "drop_read", map[string]any{"what": "backups"})
	if _, ok := gotBackups["backups"].([]any); !ok {
		t.Fatalf("what=backups: got %v", gotBackups)
	}

	// drop_write custom_domain.set / check / delete accept d-<id> and <id> interchangeably.
	setRes := mustTool(t, h, bearerA, "drop_write", map[string]any{
		"op":    "custom_domain.set",
		"input": map[string]any{"app": prefixedID, "hostname": "www.user-a.example"},
	})
	if dig(setRes, "result", "domain", "hostname") != "www.user-a.example" {
		t.Fatalf("custom_domain.set with d-<id>: %v", setRes)
	}
	checkPrefixed := mustTool(t, h, bearerA, "drop_write", map[string]any{
		"op":    "custom_domain.check",
		"input": map[string]any{"app": prefixedID},
	})
	if dig(checkPrefixed, "result", "domain", "hostname") != "www.user-a.example" {
		t.Fatalf("custom_domain.check with d-<id>: %v", checkPrefixed)
	}
	checkCanonical := mustTool(t, h, bearerA, "drop_write", map[string]any{
		"op":    "custom_domain.check",
		"input": map[string]any{"app": id},
	})
	if dig(checkCanonical, "result", "domain", "hostname") != "www.user-a.example" {
		t.Fatalf("custom_domain.check with <id>: %v", checkCanonical)
	}

	// Tenant isolation: user B cannot access user A's app using d-<id> or <id>.
	for _, ref := range []string{id, prefixedID} {
		for _, what := range []string{"app", "status", "custom_domain", "schedules"} {
			wantToolError(t, callTool(t, h, bearerB, "drop_read", map[string]any{"what": what, "app": ref}), 404, "not_found")
		}
		wantToolError(t, callTool(t, h, bearerB, "drop_write", map[string]any{
			"op": "custom_domain.set", "input": map[string]any{"app": ref, "hostname": "steal.example"},
		}), 404, "not_found")
		wantToolError(t, callTool(t, h, bearerB, "drop_write", map[string]any{
			"op": "custom_domain.check", "input": map[string]any{"app": ref},
		}), 404, "not_found")
		wantToolError(t, callTool(t, h, bearerB, "drop_write", map[string]any{
			"op": "custom_domain.delete", "input": map[string]any{"app": ref},
		}), 404, "not_found")
	}

	// User A can remove the custom domain using d-<id>.
	delRes := mustTool(t, h, bearerA, "drop_write", map[string]any{
		"op":    "custom_domain.delete",
		"input": map[string]any{"app": prefixedID},
	})
	if dig(delRes, "result", "deleted") != true {
		t.Fatalf("custom_domain.delete with d-<id>: %v", delRes)
	}
}

func TestMCPReadLimitOffsetContract(t *testing.T) {
	for _, r := range dropReads {
		spec, ok := r.readSpec()
		if !ok {
			continue
		}
		hasLimit, hasOffset := false, false
		for _, f := range inputFields(reflect.TypeOf(spec.Input)) {
			if f.name == "limit" {
				hasLimit = true
			}
			if f.name == "offset" {
				hasOffset = true
			}
		}
		if hasLimit && !hasOffset {
			t.Errorf("drop_read what=%q (%s) accepts limit but does not accept offset", r.What, r.Op)
		}
	}
}

func TestMCPCreditsPaging(t *testing.T) {
	h := hostedMCP(t)

	for _, tc := range []struct {
		email string
		role  string
	}{
		{"credits-paging-user@example.test", "user"},
		{"credits-paging-dev@example.test", "builder"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			rec, session := h.User(tc.email, tc.role)
			bearer := h.OAuthToken(session)

			const total = 125
			baseTime := int64(1797000000)
			for i := 0; i < total; i++ {
				if _, err := h.App.DB().Insert("drop_credit_ledger", dbx.Params{
					"owner":   rec.Id,
					"app":     "app-" + tc.role,
					"kind":    "compute",
					"source":  fmt.Sprintf("mcp-paging-%s-%03d", tc.role, i),
					"delta":   int64(-500),
					"created": baseTime + int64(i)*3600,
				}).Execute(); err != nil {
					t.Fatalf("seed ledger %d: %v", i, err)
				}
			}

			idsOf := func(m map[string]any) []int64 {
				raw := m["entries"].([]any)
				out := make([]int64, len(raw))
				for i, item := range raw {
					out[i] = int64(item.(map[string]any)["id"].(float64))
				}
				return out
			}

			// Default call returns 100 entries with has_more: true.
			def := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits"})
			defIDs := idsOf(def)
			if len(defIDs) != 100 || def["has_more"] != true {
				t.Fatalf("default credits: len=%d has_more=%v, want 100/true", len(defIDs), def["has_more"])
			}

			// Schema max limit=500 works; limit=101 works; limit=501 is rejected with 400 invalid_input on limit.
			maxRes := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "limit": dropapi.MaxListLimit})
			maxIDs := idsOf(maxRes)
			if len(maxIDs) != total || maxRes["has_more"] != false {
				t.Fatalf("limit=500: len=%d has_more=%v, want %d/false", len(maxIDs), maxRes["has_more"], total)
			}
			r101 := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "limit": 101})
			if len(idsOf(r101)) != 101 || r101["has_more"] != true {
				t.Fatalf("limit=101: len=%d has_more=%v, want 101/true", len(idsOf(r101)), r101["has_more"])
			}
			ans501 := callTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "limit": dropapi.MaxListLimit + 1})
			wantToolError(t, ans501, 400, "invalid_input")
			if got := ans501.err()["field"]; got != "limit" {
				t.Fatalf("limit=501 field = %v, want limit", got)
			}

			// offset=100 returns the older 25 entries; limit=50, offset=50 returns exact slice [50:100].
			tail := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "offset": 100})
			tailIDs := idsOf(tail)
			if len(tailIDs) != 25 || tail["has_more"] != false || !slices.Equal(tailIDs, maxIDs[100:]) {
				t.Fatalf("offset=100: len=%d has_more=%v match=%v", len(tailIDs), tail["has_more"], slices.Equal(tailIDs, maxIDs[100:]))
			}
			mid := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "limit": 50, "offset": 50})
			midIDs := idsOf(mid)
			if len(midIDs) != 50 || mid["has_more"] != true || !slices.Equal(midIDs, maxIDs[50:100]) {
				t.Fatalf("limit=50 offset=50: len=%d has_more=%v match=%v", len(midIDs), mid["has_more"], slices.Equal(midIDs, maxIDs[50:100]))
			}

			// Walk full ledger via offset until has_more is false.
			var walked []int64
			for offset := 0; ; offset += 40 {
				pageRes := mustTool(t, h, bearer, "drop_read", map[string]any{"what": "credits", "limit": 40, "offset": offset})
				walked = append(walked, idsOf(pageRes)...)
				if pageRes["has_more"] != true {
					break
				}
			}
			if !slices.Equal(walked, maxIDs) {
				t.Fatalf("walked %d entries did not match full %d entries", len(walked), len(maxIDs))
			}
		})
	}
}

func TestMCPAdminCatalogReleaseLifecycle(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	h := droptest.NewHosted(t, droptest.Options{MCPHandler: newMCPHandler, ProbeSocket: sock})
	adminSession := h.Token(h.Owner())
	adminBearer := h.OAuthToken(adminSession)
	_, userSession := h.User("catalog-mcp-user@example.test", "user")
	userBearer := h.OAuthToken(userSession)
	_, devSession := h.User("catalog-mcp-dev@example.test", "builder")
	devBearer := h.OAuthToken(devSession)

	_, _, nodeToken := h.Node("mcp-cat-node", "host-mcp-cat")
	reportBody, _ := json.Marshal(map[string]any{
		"schema":           dropapi.ReportSchema,
		"hostId":           "host-mcp-cat",
		"agentVersion":     "0.1.0",
		"desiredSeq":       0,
		"acceptedRevision": "",
		"nibrunner": map[string]any{
			"state":       "ready",
			"reportedAt":  "2026-11-20T10:00:00Z",
			"capacity":    map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 256 << 30},
			"allocatable": map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 256 << 30},
			"versions":    map[string]any{"agent": "0.1", dropapi.CustomPublicIngress: true, "cpuQuarterQuota": true},
		},
		"apps": []any{},
	})
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(reportBody)); w.Code != http.StatusOK {
		t.Fatalf("node report: %d %s", w.Code, w.Body)
	}

	// Verify role isolation in tools/list.
	catalogAdminOps := []string{"catalog.upload", "catalog.publish", "catalog.archive", "catalog.upgrade_app"}
	adminOps := listTools(t, h, adminBearer)[1].InputSchema.Properties["op"].Enum
	userOps := listTools(t, h, userBearer)[1].InputSchema.Properties["op"].Enum
	devOps := listTools(t, h, devBearer)[1].InputSchema.Properties["op"].Enum
	for _, op := range catalogAdminOps {
		if !slices.Contains(adminOps, op) {
			t.Fatalf("admin drop_write enum missing %s: %v", op, adminOps)
		}
		if slices.Contains(userOps, op) {
			t.Fatalf("user drop_write enum unexpectedly contains %s: %v", op, userOps)
		}
		if slices.Contains(devOps, op) {
			t.Fatalf("developer drop_write enum unexpectedly contains %s: %v", op, devOps)
		}
	}

	serveProbe := func(version string, expectedSize int) chan error {
		ch := make(chan error, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				ch <- err
				return
			}
			defer c.Close()
			r := bufio.NewReader(c)
			if _, err = r.ReadString('\n'); err == nil {
				_, err = io.CopyN(io.Discard, r, int64(expectedSize))
			}
			if err == nil {
				manifest := fmt.Sprintf(`{"schema":"drop.manifest/v1","app":"demo","version":%q,"http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"minimum":{"cpu_quarters":1,"memory_mib":256,"disk_mib":1024}}`, version)
				err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(manifest)})
			}
			ch <- err
		}()
		return ch
	}

	stageViaMCP := func(version string, seed byte, idempKey string) (string, string) {
		t.Helper()
		commit := "https://github.com/example/demo/commit/" + strings.Repeat(fmt.Sprintf("%x", seed%16), 40)
		args := map[string]any{
			"op": "catalog.upload",
			"input": map[string]any{
				"product":    "demo",
				"version":    version,
				"commit_url": commit,
			},
		}
		if idempKey != "" {
			args["idempotency_key"] = idempKey
		}
		resp := mustTool(t, h, adminBearer, "drop_write", args)
		if resp["op"] != "catalog.upload" {
			t.Fatalf("catalog.upload op = %v", resp["op"])
		}
		res, _ := resp["result"].(map[string]any)
		path, _ := res["path"].(string)
		url, _ := res["url"].(string)
		method, _ := res["method"].(string)
		maxBytes, _ := res["max_bytes"].(float64)
		expiresAt, _ := res["expires_at"].(string)
		example, _ := res["example"].(string)

		if !strings.HasPrefix(path, dropapi.UploadRoutePrefix) {
			t.Fatalf("catalog.upload invalid path: %+v", res)
		}
		token := strings.TrimPrefix(path, dropapi.UploadRoutePrefix)
		if !dropapi.UploadTokenPattern.MatchString(token) {
			t.Fatalf("catalog.upload invalid token %q", token)
		}
		wantURL := "https://" + droptest.Domain + path
		if url != wantURL {
			t.Fatalf("catalog.upload url = %q, want %q", url, wantURL)
		}
		if method != http.MethodPut {
			t.Fatalf("catalog.upload method = %q, want PUT", method)
		}
		if int64(maxBytes) != dropapi.MaxReleaseBytes {
			t.Fatalf("catalog.upload max_bytes = %v, want %d", maxBytes, dropapi.MaxReleaseBytes)
		}
		if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
			t.Fatalf("catalog.upload expires_at %q: %v", expiresAt, err)
		}
		if !strings.Contains(example, "curl -fsS -T FILE '"+wantURL+"'") {
			t.Fatalf("catalog.upload example = %q, want curl command with %q", example, wantURL)
		}
		if idempKey != "" {
			wantToolError(t, callTool(t, h, adminBearer, "drop_write", args), http.StatusConflict, dropapi.CodeIdempotencyNoResult)
		}

		body := droptest.ELF(4096, seed)
		probeCh := serveProbe(version, len(body))
		up := h.Upload(path, body)
		if up.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", path, up.Code, up.Body)
		}
		if err := <-probeCh; err != nil {
			t.Fatal(err)
		}
		var staged struct {
			SHA256 string `json:"sha256"`
		}
		if err := json.Unmarshal(up.Body.Bytes(), &staged); err != nil || staged.SHA256 == "" {
			t.Fatalf("upload body: %s", up.Body)
		}
		return staged.SHA256, token
	}

	// Stage and publish 1.0.0 end-to-end via admin MCP.
	sha1, tok1 := stageViaMCP("1.0.0", 61, "cat-upload-1")
	pub1 := mustTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "catalog.publish",
		"input": map[string]any{"sha256": sha1, "prefix": "demo"},
	})
	if dig(pub1, "result", "published") != true {
		t.Fatalf("catalog.publish 1.0.0: %+v", pub1)
	}

	// Verify upload token never lands in audit events.
	evs := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "events", "all": true})
	rawEvs, _ := json.Marshal(evs)
	if strings.Contains(string(rawEvs), tok1) {
		t.Fatalf("catalog.upload token leaked into events: %s", rawEvs)
	}

	// Standard user installs the published app and can rename it via MCP without bumping deployment.
	installed := mustTool(t, h, userBearer, "drop_write", map[string]any{
		"op":    "catalog.install",
		"input": map[string]any{"product": "demo", "name": "Demo App"},
	})
	appID := dig(installed, "result", "app", "id").(string)
	appSlug := dig(installed, "result", "app", "slug").(string)
	renamed := mustTool(t, h, userBearer, "drop_write", map[string]any{
		"op":    "app.rename",
		"input": map[string]any{"app": appID, "name": "Renamed Demo App"},
	})
	if dig(renamed, "result", "app", "name") != "Renamed Demo App" || dig(renamed, "result", "app", "slug") != appSlug {
		t.Fatalf("user app.rename via MCP: %+v", renamed)
	}
	// Admin cannot rename a customer's app, and can inspect catalog_apps, catalog_releases, catalog_submissions and credits(account).
	wantToolError(t, callTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "app.rename",
		"input": map[string]any{"app": appID, "name": "Admin Hijack"},
	}), http.StatusForbidden, "forbidden")
	catApps := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "catalog_apps"})
	if list, _ := catApps["apps"].([]any); len(list) == 0 {
		t.Fatalf("admin catalog_apps via MCP: %+v", catApps)
	}
	catRels := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "catalog_releases", "product": "demo"})
	if list, _ := catRels["releases"].([]any); len(list) == 0 {
		t.Fatalf("admin catalog_releases via MCP: %+v", catRels)
	}
	catSubs := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "catalog_submissions"})
	if _, ok := catSubs["submissions"].([]any); !ok {
		t.Fatalf("admin catalog_submissions via MCP: %+v", catSubs)
	}
	// Admin can read a customer's credits via what=credits with account, and adjust balance via billing.adjust.
	userMe := mustTool(t, h, userBearer, "drop_read", map[string]any{"what": "me"})
	userID := userMe["id"].(string)
	custCredits := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "credits", "account": userID})
	if custCredits["account"] != userID {
		t.Fatalf("admin credits(account) via MCP: %+v", custCredits)
	}
	wantToolError(t, callTool(t, h, userBearer, "drop_read", map[string]any{"what": "credits", "account": userID}), http.StatusForbidden, "forbidden")
	adj := mustTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":              "billing.adjust",
		"input":           map[string]any{"account": userID, "microcredits": 1000000},
		"idempotency_key": "mcp-adj-1",
	})
	if dig(adj, "result", "balance") == nil {
		t.Fatalf("admin billing.adjust via MCP: %+v", adj)
	}
	// Admin can read waitlist and non-admins are refused admin catalog/waitlist reads.
	wl := mustTool(t, h, adminBearer, "drop_read", map[string]any{"what": "waitlist"})
	if _, ok := wl["entries"].([]any); !ok {
		t.Fatalf("admin waitlist via MCP: %+v", wl)
	}
	for _, what := range []string{"catalog_releases", "catalog_submissions", "waitlist"} {
		wantToolError(t, callTool(t, h, userBearer, "drop_read", map[string]any{"what": what}), http.StatusForbidden, "forbidden")
		wantToolError(t, callTool(t, h, devBearer, "drop_read", map[string]any{"what": what}), http.StatusForbidden, "forbidden")
	}
	// Standard user can read own deletion receipts and support diagnostics.
	dels := mustTool(t, h, userBearer, "drop_read", map[string]any{"what": "deletions"})
	if _, ok := dels["deletions"].([]any); !ok {
		t.Fatalf("user deletions via MCP: %+v", dels)
	}
	diags := mustTool(t, h, userBearer, "drop_read", map[string]any{"what": "support_diagnostics", "app": appID})
	if diags["app"] != appID {
		t.Fatalf("user support_diagnostics via MCP: %+v", diags)
	}

	sha2, _ := stageViaMCP("1.1.0", 62, "")
	pub2 := mustTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "catalog.publish",
		"input": map[string]any{"sha256": sha2},
	})
	if dig(pub2, "result", "published") != true {
		t.Fatalf("catalog.publish 1.1.0: %+v", pub2)
	}

	// Non-admins still cannot call catalog.upgrade_app or catalog.archive on real targets.
	for _, nonAdmin := range []string{userBearer, devBearer} {
		wantToolError(t, callTool(t, h, nonAdmin, "drop_write", map[string]any{
			"op":    "catalog.upgrade_app",
			"input": map[string]any{"app": appID, "sha256": sha2},
		}), http.StatusForbidden, "forbidden")
		wantToolError(t, callTool(t, h, nonAdmin, "drop_write", map[string]any{
			"op":    "catalog.archive",
			"input": map[string]any{"sha256": sha2},
		}), http.StatusForbidden, "forbidden")
	}

	upgraded := mustTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "catalog.upgrade_app",
		"input": map[string]any{"app": appID, "sha256": sha2},
	})
	if dig(upgraded, "result", "app", "target_sha256") != sha2 {
		t.Fatalf("catalog.upgrade_app via MCP: %+v", upgraded)
	}

	// Admin retires 1.1.0 via MCP catalog.archive; re-publishing an archived release is refused.
	archived := mustTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "catalog.archive",
		"input": map[string]any{"sha256": sha2},
	})
	if dig(archived, "result", "archived") != true {
		t.Fatalf("catalog.archive via MCP: %+v", archived)
	}
	wantToolError(t, callTool(t, h, adminBearer, "drop_write", map[string]any{
		"op":    "catalog.publish",
		"input": map[string]any{"sha256": sha2},
	}), http.StatusConflict, "release_archived")
}

// TestMCPMemoryTelemetryRoleVisibility checks UI/API/MCP parity for per-app
// memory telemetry and rightsizing: standard users never see memory telemetry
// in drop_read (app, status, usage), while developers and admins do on apps
// they are allowed to view.
func TestMCPMemoryTelemetryRoleVisibility(t *testing.T) {
	h := hostedMCP(t)
	adminSession := h.Token(h.Owner())
	adminTok := h.OAuthToken(adminSession)
	_, devSession := h.User("dev-mem-mcp@example.test", "builder")
	devTok := h.OAuthToken(devSession)
	userRec, userSession := h.User("user-mem-mcp@example.test", "user")
	userTok := h.OAuthToken(userSession)

	// Rotate mcp-node's secret so this test can post signed agent reports for apps placed on mcp-node.
	rot := h.MustOp(adminSession, "node.rotate_secret", map[string]any{"node": "mcp-node"})
	nodePass := rot["password"].(string)
	wAuth := h.Request(http.MethodPost, "/api/collections/nodes/auth-with-password", "",
		fmt.Sprintf(`{"identity":"mcp-node","password":%q}`, nodePass))
	if wAuth.Code != http.StatusOK {
		t.Fatalf("node auth: %d %s", wAuth.Code, wAuth.Body)
	}
	var authRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(wAuth.Body.Bytes(), &authRes)

	// Developer-private custom app (auto-placed on mcp-node at 1x tier).
	devCreated, _ := mcpCreateCustomApp(t, h, devTok, "Dev Mem", 81)
	devAppID := dig(devCreated, "result", "app", "id").(string)

	// Non-private user app (placed on mcp-node at 1x tier).
	userCreated, _ := mcpCreateCustomApp(t, h, devTok, "User Mem", 82)
	userAppID := dig(userCreated, "result", "app", "id").(string)
	rec, err := h.App.FindRecordById("apps", userAppID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Set("owner", userRec.Id)
	rec.Set("developer_private", false)
	rec.Set("memory_mib", 256)
	rec.Set("disk_mib", 2048)
	if err := h.App.Save(rec); err != nil {
		t.Fatal(err)
	}

	devRecFresh, _ := h.App.FindRecordById("apps", devAppID)
	userRecFresh, _ := h.App.FindRecordById("apps", userAppID)
	now := time.Now().UTC().Truncate(time.Second)

	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           "host-mcp",
		AgentVersion:     "0.44.0",
		DesiredSeq:       4,
		AcceptedRevision: "drop-4-abcdef123456",
		Apps: []dropapi.AppReport{
			{
				AppID:        "d-" + devAppID,
				DeploymentID: fmt.Sprintf("d-%s-dep-%d", devAppID, devRecFresh.GetInt("deployment_seq")),
				Phase:        "running",
				Memory: &dropapi.AppMemoryTelemetry{
					DeploymentID:        fmt.Sprintf("d-%s-dep-%d", devAppID, devRecFresh.GetInt("deployment_seq")),
					Source:              dropapi.MemorySourceCgroupV2,
					CurrentMiB:          180,
					PeakMiB:             205,
					LimitMiB:            213,
					OOMKills:            1,
					ActiveSampleSeconds: 600,
					MeasuredAt:          now.Format(time.RFC3339),
				},
			},
			{
				AppID:        "d-" + userAppID,
				DeploymentID: fmt.Sprintf("d-%s-dep-%d", userAppID, userRecFresh.GetInt("deployment_seq")),
				Phase:        "running",
				Memory: &dropapi.AppMemoryTelemetry{
					DeploymentID:        fmt.Sprintf("d-%s-dep-%d", userAppID, userRecFresh.GetInt("deployment_seq")),
					Source:              dropapi.MemorySourceCgroupV2,
					CurrentMiB:          190,
					PeakMiB:             210,
					LimitMiB:            213,
					OOMKills:            2,
					ActiveSampleSeconds: 900,
					MeasuredAt:          now.Format(time.RFC3339),
				},
			},
		},
	}
	rawRep, _ := json.Marshal(rep)
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, authRes.Token, string(rawRep)); w.Code != http.StatusOK {
		t.Fatalf("agent report: %d %s", w.Code, w.Body)
	}

	// Standard user sees ZERO memory telemetry across app and status, and is
	// forbidden from reading low-level usage via MCP.
	for _, what := range []string{"app", "status"} {
		out := mustTool(t, h, userTok, "drop_read", map[string]any{"what": what, "app": userAppID})
		if _, has := out["memory"]; has {
			t.Fatalf("user drop_read what=%s unexpectedly exposed memory: %+v", what, out["memory"])
		}
	}
	wantToolError(t, callTool(t, h, userTok, "drop_read", map[string]any{"what": "usage", "app": userAppID}), http.StatusForbidden, "forbidden")

	// Developer sees memory + upsize recommendation across app, status, and usage.
	for _, what := range []string{"app", "status", "usage"} {
		out := mustTool(t, h, devTok, "drop_read", map[string]any{"what": what, "app": devAppID})
		if dig(out, "memory", "recommendation", "status") != dropapi.MemoryStatusUpsize {
			t.Fatalf("developer drop_read what=%s memory=%+v, want upsize", what, out["memory"])
		}
	}

	// Admin sees memory + upsize recommendation on BOTH catalog and custom apps,
	// and can also inspect custom app incidents via origin="custom" while user gets 403.
	for _, what := range []string{"app", "status", "usage"} {
		for _, target := range []string{userAppID, devAppID} {
			out := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": what, "app": target})
			if dig(out, "memory", "recommendation", "status") != dropapi.MemoryStatusUpsize {
				t.Fatalf("admin drop_read what=%s app=%s memory=%+v, want upsize", what, target, out["memory"])
			}
		}
	}
	// Standard user is forbidden from incidents; developer sees own custom incident (no node/node_name) and can update it.
	wantToolError(t, callTool(t, h, userTok, "drop_read", map[string]any{"what": "incidents"}), http.StatusForbidden, "forbidden")
	wantToolError(t, callTool(t, h, userTok, "drop_write", map[string]any{"op": "incident.update", "input": map[string]any{"incident": "000000000000000", "status": "resolved"}}), http.StatusForbidden, "forbidden")
	devInc := mustTool(t, h, devTok, "drop_read", map[string]any{"what": "incidents", "status": "open"})
	devIncList := devInc["incidents"].([]any)
	if len(devIncList) != 1 || dig(devIncList[0], "app") != devAppID || dig(devIncList[0], "node") != nil || dig(devIncList[0], "node_name") != nil {
		t.Fatalf("developer incidents via MCP: %+v", devInc)
	}
	incID := dig(devIncList[0], "id").(string)
	mustTool(t, h, devTok, "drop_write", map[string]any{"op": "incident.update", "input": map[string]any{"incident": incID, "status": "acknowledged"}})
	adminCustomInc := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "incidents", "origin": "custom", "status": "acknowledged"})
	adminCustomList := adminCustomInc["incidents"].([]any)
	if len(adminCustomList) != 1 || dig(adminCustomList[0], "id") != incID {
		t.Fatalf("admin did not see developer-acknowledged custom incident: %+v", adminCustomInc)
	}

	// Node boot_id persistence + sticky node_rebooted incident parity over MCP.
	postBoot := func(bootID string) {
		t.Helper()
		bRep := dropapi.Report{
			Schema:           dropapi.ReportSchema,
			HostID:           "host-mcp",
			AgentVersion:     "0.49.0",
			DesiredSeq:       4,
			AcceptedRevision: "drop-4-abcdef123456",
			BootID:           bootID,
			Nibrunner: &dropapi.HostReport{
				State:      "ready",
				ReportedAt: time.Now().UTC().Format(time.RFC3339),
			},
			Apps: []dropapi.AppReport{},
		}
		raw, _ := json.Marshal(bRep)
		if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, authRes.Token, string(raw)); w.Code != http.StatusOK {
			t.Fatalf("agent boot report (%s): %d %s", bootID, w.Code, w.Body)
		}
	}
	postBoot("boot-mcp-1")
	nodes1 := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "nodes"})
	nodesArr1 := nodes1["nodes"].([]any)
	if len(nodesArr1) != 1 || dig(nodesArr1[0], "boot_id") != "boot-mcp-1" {
		t.Fatalf("MCP nodes missing boot_id after first report: %+v", nodes1)
	}
	noReboot := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "incidents", "origin": "platform", "kind": "node_rebooted", "status": "open"})
	if len(noReboot["incidents"].([]any)) != 0 {
		t.Fatalf("unexpected node_rebooted incident on first boot_id: %+v", noReboot)
	}

	postBoot("boot-mcp-2")
	nodes2 := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "nodes"})
	nodesArr2 := nodes2["nodes"].([]any)
	if dig(nodesArr2[0], "boot_id") != "boot-mcp-2" || dig(nodesArr2[0], "last_boot_changed_at") == nil {
		t.Fatalf("MCP nodes did not reflect boot_id change: %+v", nodes2)
	}
	rebootInc := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "incidents", "origin": "platform", "kind": "node_rebooted", "status": "open"})
	rebootList := rebootInc["incidents"].([]any)
	if len(rebootList) != 1 || dig(rebootList[0], "detail", "previous_boot_id") != "boot-mcp-1" || dig(rebootList[0], "detail", "boot_id") != "boot-mcp-2" {
		t.Fatalf("MCP node_rebooted incident mismatch: %+v", rebootInc)
	}
	rebootID := dig(rebootList[0], "id").(string)
	// Developers never see platform node_rebooted incidents and cannot resolve them.
	devNoPlatform := mustTool(t, h, devTok, "drop_read", map[string]any{"what": "incidents", "kind": "node_rebooted"})
	if len(devNoPlatform["incidents"].([]any)) != 0 {
		t.Fatalf("developer saw platform node_rebooted incident: %+v", devNoPlatform)
	}
	wantToolError(t, callTool(t, h, devTok, "drop_write", map[string]any{"op": "incident.update", "input": map[string]any{"incident": rebootID, "status": "resolved"}}), http.StatusNotFound, "not_found")
	// Admin explicitly resolves the sticky incident via MCP.
	mustTool(t, h, adminTok, "drop_write", map[string]any{"op": "incident.update", "input": map[string]any{"incident": rebootID, "status": "resolved"}})
	afterResolve := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "incidents", "origin": "platform", "kind": "node_rebooted", "status": "open"})
	if len(afterResolve["incidents"].([]any)) != 0 {
		t.Fatalf("expected 0 open node_rebooted incidents after resolve, got %+v", afterResolve)
	}
}

func TestMCPEnterpriseDemoRoleSwitchAndGuardrails(t *testing.T) {
	// 1. Demo Mode OFF: demo.set_role is NOT advertised in MCP tools/list and is refused.
	hOff := hostedMCP(t)
	_, devSessionOff := hOff.User("alice@zalando.de", "builder")
	devTokOff := hOff.OAuthToken(devSessionOff)
	for _, tool := range listTools(t, hOff, devTokOff) {
		if tool.Name == "drop_write" && slices.Contains(tool.InputSchema.Properties["op"].Enum, "demo.set_role") {
			t.Fatal("demo.set_role should not appear in MCP drop_write enum when Demo Mode is off")
		}
	}
	wantToolError(t, callTool(t, hOff, devTokOff, "drop_write", map[string]any{
		"op":    "demo.set_role",
		"input": map[string]any{"role": "admin"},
	}), http.StatusForbidden, "forbidden")

	// 2. Demo Mode ON: JIT corporate user gets demo.set_role across user/developer/admin,
	// demo_admin hides and blocks owner-only infra ops, and owner stays full admin.
	h := droptest.NewHosted(t, droptest.Options{
		MCPHandler: newMCPHandler,
		EnterpriseDemo: dropserver.EnterpriseDemoConfig{
			Enabled:         true,
			JITDomains:      []string{"zalando.de"},
			StartingCredits: 5000,
			AppLimit:        20,
			OrgName:         "Zalando",
		},
	})
	aliceSession := h.SignIn("alice@zalando.de").Token
	aliceTok := h.OAuthToken(aliceSession)
	ownerTok := h.OAuthToken(h.Token(h.Owner()))

	writeEnum := func(tok string) []string {
		for _, tool := range listTools(t, h, tok) {
			if tool.Name == "drop_write" {
				return tool.InputSchema.Properties["op"].Enum
			}
		}
		t.Fatal("drop_write tool missing")
		return nil
	}

	// Initially developer: demo.set_role is listed.
	if !slices.Contains(writeEnum(aliceTok), "demo.set_role") {
		t.Fatalf("developer MCP enum missing demo.set_role: %v", writeEnum(aliceTok))
	}

	// Switch developer -> admin over MCP without invalidating OAuth token.
	swAdmin := mustTool(t, h, aliceTok, "drop_write", map[string]any{
		"op":    "demo.set_role",
		"input": map[string]any{"role": "admin"},
	})
	if dig(swAdmin, "result", "role") != "admin" {
		t.Fatalf("demo.set_role admin result = %+v", swAdmin)
	}
	demoAdminOps := writeEnum(aliceTok)
	if !slices.Contains(demoAdminOps, "demo.set_role") || !slices.Contains(demoAdminOps, "app.suspend") {
		t.Fatalf("demo_admin MCP enum missing expected governance ops: %v", demoAdminOps)
	}
	for _, blocked := range []string{"node.create", "node.delete", "node.evacuate", "node.rotate_secret", "node.set_state", "waitlist.configure", "billing.configure", "billing.reconcile_polar", "billing.adjust"} {
		if slices.Contains(demoAdminOps, blocked) {
			t.Errorf("demo_admin MCP enum should hide blocked op %s", blocked)
		}
	}
	// Direct MCP call to blocked op returns 403 forbidden.
	wantToolError(t, callTool(t, h, aliceTok, "drop_write", map[string]any{
		"op":    "node.create",
		"input": map[string]any{"name": "rogue", "host_id": "rogue-1"},
	}), http.StatusForbidden, "forbidden")

	// Switch admin -> user over MCP: same token still works and exposes user ops + demo.set_role.
	swUser := mustTool(t, h, aliceTok, "drop_write", map[string]any{
		"op":    "demo.set_role",
		"input": map[string]any{"role": "user"},
	})
	if dig(swUser, "result", "role") != "user" {
		t.Fatalf("demo.set_role user result = %+v", swUser)
	}
	userOps := writeEnum(aliceTok)
	if !slices.Contains(userOps, "demo.set_role") || slices.Contains(userOps, "app.suspend") {
		t.Fatalf("demo user MCP enum unexpected: %v", userOps)
	}
	meOut := mustTool(t, h, aliceTok, "drop_read", map[string]any{"what": "me"})
	if meOut["role"] != "user" || meOut["billing_mode"] != "metered" || dig(meOut, "credits", "app_limit") != float64(20) {
		t.Fatalf("demo user me after switch = %+v", meOut)
	}

	// Owner retains full admin MCP enum (including node.create), never sees demo.set_role,
	// and hides prepaid wallet ops in metered Enterprise mode.
	ownerOps := writeEnum(ownerTok)
	if !slices.Contains(ownerOps, "node.create") || slices.Contains(ownerOps, "demo.set_role") || slices.Contains(ownerOps, "billing.adjust") {
		t.Fatalf("owner MCP enum unexpected: %v", ownerOps)
	}
}

func TestActionInboxMCPParityAcrossRoles(t *testing.T) {
	h := hostedMCP(t)

	adminTok := h.OAuthToken(h.Token(h.Owner()))
	_, userSession := h.User("inbox-user@example.test", "user")
	userTok := h.OAuthToken(userSession)
	_, devSession := h.User("inbox-dev@example.test", "builder")
	devTok := h.OAuthToken(devSession)

	toolsOf := func(tok string) (readWhats []string, writeOps []string) {
		for _, tool := range listTools(t, h, tok) {
			if tool.Name == "drop_read" {
				readWhats = tool.InputSchema.Properties["what"].Enum
			}
			if tool.Name == "drop_write" {
				writeOps = tool.InputSchema.Properties["op"].Enum
			}
		}
		return readWhats, writeOps
	}

	// 1. User role: has what=inbox, inbox.sync, inbox.act.
	uReads, uWrites := toolsOf(userTok)
	if !slices.Contains(uReads, "inbox") || !slices.Contains(uWrites, "inbox.sync") || !slices.Contains(uWrites, "inbox.act") {
		t.Fatalf("user role missing Action Inbox MCP tools: reads=%v writes=%v", uReads, uWrites)
	}
	uInbox := mustTool(t, h, userTok, "drop_read", map[string]any{"what": "inbox", "kind": "approval", "limit": 10, "offset": 0})
	if dig(uInbox, "counts", "total") != float64(0) {
		t.Fatalf("expected empty user inbox, got %+v", uInbox)
	}

	// 2. Developer role: has what=inbox, inbox.sync, inbox.act.
	dReads, dWrites := toolsOf(devTok)
	if !slices.Contains(dReads, "inbox") || !slices.Contains(dWrites, "inbox.sync") || !slices.Contains(dWrites, "inbox.act") {
		t.Fatalf("developer role missing Action Inbox MCP tools: reads=%v writes=%v", dReads, dWrites)
	}
	dInbox := mustTool(t, h, devTok, "drop_read", map[string]any{"what": "inbox", "limit": 5, "offset": 0})
	if dig(dInbox, "counts", "total") != float64(0) {
		t.Fatalf("expected empty developer inbox, got %+v", dInbox)
	}

	// 3. Admin role: has read-only what=inbox (own apps only), never inbox.sync/inbox.act in writes,
	// and direct drop_write inbox.act is refused with 403 forbidden.
	aReads, aWrites := toolsOf(adminTok)
	if !slices.Contains(aReads, "inbox") {
		t.Fatalf("admin role missing what=inbox read: %v", aReads)
	}
	if slices.Contains(aWrites, "inbox.sync") || slices.Contains(aWrites, "inbox.act") {
		t.Fatalf("admin role must not offer customer inbox writes: %v", aWrites)
	}
	aInbox := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "inbox"})
	if dig(aInbox, "counts", "total") != float64(0) {
		t.Fatalf("expected empty admin inbox, got %+v", aInbox)
	}
	wantToolError(t, callTool(t, h, adminTok, "drop_write", map[string]any{
		"op":    "inbox.act",
		"input": map[string]any{"app": "missing-app", "item_id": "apr_1", "kind": "approval", "action": "approve"},
	}), http.StatusForbidden, "forbidden")

	// 4. Non-existent / foreign app returns 404 not_found for user and developer.
	wantToolError(t, callTool(t, h, userTok, "drop_read", map[string]any{
		"what": "inbox", "app": "foreign-app",
	}), http.StatusNotFound, "not_found")
	wantToolError(t, callTool(t, h, devTok, "drop_write", map[string]any{
		"op":    "inbox.act",
		"input": map[string]any{"app": "foreign-app", "item_id": "apr_1", "kind": "approval", "action": "approve"},
	}), http.StatusNotFound, "not_found")

	// 5. userReadResult preserves action_inbox_supported and inbox_open_count on RoleUser app reads.
	filtered := userReadResult("app", map[string]any{
		"app": map[string]any{
			"id":                     "app000000000001",
			"name":                   "Lead Triage",
			"slug":                   "flow-demo",
			"product":                "lead-triage",
			"hostname":               "flow-demo.example.test",
			"action_inbox_supported": true,
			"inbox_open_count":       3,
			"memory_mib":             256,
		},
	})
	if dig(filtered, "app", "action_inbox_supported") != true || dig(filtered, "app", "inbox_open_count") != 3 {
		t.Fatalf("userReadResult dropped inbox fields: %+v", filtered)
	}
	if dig(filtered, "app", "memory_mib") != nil {
		t.Fatalf("userReadResult leaked memory_mib: %+v", filtered)
	}
}

func TestMCPPushParityAndIsolation(t *testing.T) {
	vapidPub, vapidPriv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	vapidCfg, err := webpush.ParseConfig(vapidPub, vapidPriv, "mailto:drop@example.test")
	if err != nil {
		t.Fatal(err)
	}
	h := droptest.NewHosted(t, droptest.Options{
		MCPHandler: newMCPHandler,
		WebPush:    vapidCfg,
	})
	adminTok := h.OAuthToken(h.Token(h.Owner()))
	_, userSess := h.User("mcp-push-user@example.test", "user")
	userTok := h.OAuthToken(userSess)

	// Both roles can read what=push and get enabled=true, public_key, never private_key.
	for _, tok := range []string{userTok, adminTok} {
		st := mustTool(t, h, tok, "drop_read", map[string]any{"what": "push"})
		if st["enabled"] != true || st["public_key"] != vapidPub {
			t.Fatalf("drop_read what=push: %+v", st)
		}
		raw, _ := json.Marshal(st)
		leakscan.Require(t, []leakscan.Sentinel{{Label: "vapid_private_key", Value: vapidPriv}}, leakscan.Bytes("mcp push status", raw))
	}

	// Non-admin cannot subscribe to admin-only incidents via MCP.
	uaPub, _, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	authB64 := "MDEyMzQ1Njc4OWFiY2RlZg" // 16 bytes
	wantToolError(t, callTool(t, h, userTok, "drop_write", map[string]any{
		"op": "push.subscribe",
		"input": map[string]any{
			"endpoint": "https://web.push.apple.com/MCPUserSecretToken123456",
			"p256dh":   uaPub,
			"auth":     authB64,
			"topics":   []string{"incidents"},
		},
	}), http.StatusForbidden, "forbidden")

	// Admin subscribes to incidents via MCP; secrets never appear in readback.
	adminEndpoint := "https://web.push.apple.com/MCPAdminSecretToken987654"
	subRes := mustTool(t, h, adminTok, "drop_write", map[string]any{
		"op": "push.subscribe",
		"input": map[string]any{
			"endpoint": adminEndpoint,
			"p256dh":   uaPub,
			"auth":     authB64,
			"label":    "Admin iPhone",
			"topics":   []string{"incidents", "support"},
		},
	})
	subID, _ := dig(subRes, "result", "subscription", "id").(string)
	if subID == "" {
		t.Fatalf("missing subscription id: %+v", subRes)
	}
	adminStatus := mustTool(t, h, adminTok, "drop_read", map[string]any{"what": "push"})
	rawStatus, _ := json.Marshal(adminStatus)
	leakscan.Require(t, []leakscan.Sentinel{
		{Label: "admin_endpoint", Value: adminEndpoint},
		{Label: "ua_p256dh", Value: uaPub},
		{Label: "ua_auth", Value: authB64},
	}, leakscan.Bytes("mcp admin push status", rawStatus))

	// User cannot unsubscribe admin's subscription (404).
	wantToolError(t, callTool(t, h, userTok, "drop_write", map[string]any{
		"op":    "push.unsubscribe",
		"input": map[string]any{"id": subID},
	}), http.StatusNotFound, "not_found")

	// Admin unsubscribes cleanly.
	unsub := mustTool(t, h, adminTok, "drop_write", map[string]any{
		"op":    "push.unsubscribe",
		"input": map[string]any{"id": subID},
	})
	if dig(unsub, "result", "deleted") != true {
		t.Fatalf("push.unsubscribe failed: %+v", unsub)
	}
}

func TestMCPProfileAliases(t *testing.T) {
	h := hostedMCP(t)
	adminSession := h.Token(h.Owner())
	_, devSession := h.User("dev-alias@example.test", "builder")

	for _, label := range []string{"admin", "dev-1"} {
		prm := h.Request("GET", "/.well-known/oauth-protected-resource/mcp/"+label, "", "")
		if prm.Code != http.StatusOK {
			t.Fatalf("PRM %s: %d %s", label, prm.Code, prm.Body)
		}
		var meta map[string]any
		if err := json.Unmarshal(prm.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		wantResource := "https://" + droptest.Domain + "/mcp/" + label
		if meta["resource"] != wantResource {
			t.Fatalf("PRM %s resource = %v, want %s", label, meta["resource"], wantResource)
		}
		probe := h.MCPPath("/mcp/"+label, "", "tools/list", map[string]any{})
		if probe.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated /mcp/%s = %d, want 401", label, probe.Code)
		}
		wantHeader := `resource_metadata="https://` + droptest.Domain + `/.well-known/oauth-protected-resource/mcp/` + label + `"`
		if !strings.Contains(probe.Header().Get("WWW-Authenticate"), wantHeader) {
			t.Fatalf("/mcp/%s WWW-Authenticate = %q, want substring %q", label, probe.Header().Get("WWW-Authenticate"), wantHeader)
		}
	}

	adminTok := h.OAuthTokenForResource(adminSession, "https://"+droptest.Domain+"/mcp/admin")
	devTok := h.OAuthTokenForResource(devSession, "https://"+droptest.Domain+"/mcp/dev-1")

	callAt := func(path, bearer, tool string, args map[string]any) toolAnswer {
		t.Helper()
		w := h.MCPPath(path, bearer, "tools/call", map[string]any{"name": tool, "arguments": args})
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s HTTP %d: %s", path, tool, w.Code, w.Body)
		}
		var rpc struct {
			Result struct {
				Content []struct{ Text string } `json:"content"`
				IsError bool                    `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rpc); err != nil || len(rpc.Result.Content) == 0 {
			t.Fatalf("%s decode failed: %v %s", path, err, w.Body)
		}
		var data map[string]any
		_ = json.Unmarshal([]byte(rpc.Result.Content[0].Text), &data)
		return toolAnswer{Raw: rpc.Result.Content[0].Text, Data: data, IsError: rpc.Result.IsError}
	}

	adminMe := callAt("/mcp/admin", adminTok, "drop_read", map[string]any{"what": "me"})
	if adminMe.IsError || adminMe.Data["role"] != "admin" || adminMe.Data["admin"] != true {
		t.Fatalf("admin /mcp/admin me = %+v", adminMe)
	}
	devMe := callAt("/mcp/dev-1", devTok, "drop_read", map[string]any{"what": "me"})
	if devMe.IsError || devMe.Data["role"] != "builder" || devMe.Data["admin"] != false {
		t.Fatalf("developer /mcp/dev-1 me = %+v", devMe)
	}
	// The URL label is purely an opaque slot and never grants privileges.
	wantToolError(t, callAt("/mcp/admin", devTok, "drop_read", map[string]any{"what": "users"}), http.StatusForbidden, "forbidden")

	// Invalid profile labels stay 404.
	for _, bad := range []string{"BAD", "a/b", "-lead", "under_score"} {
		if w := h.MCPPath("/mcp/"+bad, adminTok, "tools/list", map[string]any{}); w.Code != http.StatusNotFound {
			t.Fatalf("/mcp/%s = %d, want 404", bad, w.Code)
		}
		if w := h.Request("GET", "/.well-known/oauth-protected-resource/mcp/"+bad, "", ""); w.Code != http.StatusNotFound {
			t.Fatalf("PRM /mcp/%s = %d, want 404", bad, w.Code)
		}
	}
}

func TestMCPBackupDownloadLink(t *testing.T) {
	backupStore := awsx.NewMemBlobStore()
	h := droptest.NewHosted(t, droptest.Options{MCPHandler: newMCPHandler, Backups: backupStore})
	ownerTok := h.OAuthToken(h.Token(h.Owner()))
	userRec, userSess := h.User("mcp-dl-user@example.test", "user")
	builderRec, builderSess := h.User("mcp-dl-builder@example.test", "builder")
	userTok := h.OAuthToken(userSess)
	builderTok := h.OAuthToken(builderSess)

	seedReadyBackup := func(ownerID, backupID string, payload []byte) string {
		t.Helper()
		sum := sha256.Sum256(payload)
		digest := hex.EncodeToString(sum[:])
		if _, err := backupStore.PutIfAbsent(context.Background(), "backups/"+ownerID+"/"+backupID, bytes.NewReader(payload), int64(len(payload)), digest); err != nil {
			t.Fatal(err)
		}
		if _, err := h.App.DB().NewQuery(`INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created,sha256,bytes,product,origin)
			VALUES({:id},{:o},'','d-source000000001','Test Backup',{:d},1,'ready',unixepoch(),{:d},{:n},'crew','capture')`).
			Bind(dbx.Params{"id": backupID, "o": ownerID, "d": digest, "n": len(payload)}).Execute(); err != nil {
			t.Fatal(err)
		}
		return digest
	}

	userPayload := []byte("PK\x03\x04mcp-user-backup-archive")
	userBackupID := "mcpuserbak00001"
	userSHA := seedReadyBackup(userRec.Id, userBackupID, userPayload)

	builderPayload := []byte("PK\x03\x04mcp-builder-backup-archive")
	builderBackupID := "mcpbldrbak00001"
	builderSHA := seedReadyBackup(builderRec.Id, builderBackupID, builderPayload)

	// RoleUser and RoleBuilder can both call backup.download_link via drop_write and fetch exact archive bytes.
	for _, tc := range []struct {
		name    string
		token   string
		id      string
		payload []byte
		sha     string
	}{
		{"user", userTok, userBackupID, userPayload, userSHA},
		{"builder", builderTok, builderBackupID, builderPayload, builderSHA},
	} {
		out := mustTool(t, h, tc.token, "drop_write", map[string]any{
			"op":    "backup.download_link",
			"input": map[string]any{"backup": tc.id},
		})
		res, _ := out["result"].(map[string]any)
		if out["op"] != "backup.download_link" || res["backup"] != tc.id || res["method"] != http.MethodGet ||
			res["filename"] != "backup-"+tc.id+".zip" || res["bytes"] != float64(len(tc.payload)) || res["sha256"] != tc.sha {
			t.Fatalf("%s backup.download_link unexpected result: %+v", tc.name, out)
		}
		u, err := url.Parse(res["url"].(string))
		if err != nil || !strings.HasPrefix(u.Path, dropapi.BackupDownloadLinkRoutePrefix) {
			t.Fatalf("%s unexpected download URL: %q (%v)", tc.name, res["url"], err)
		}
		if w := h.Request("GET", u.Path, "", ""); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), tc.payload) {
			t.Fatalf("%s download fetch failed: code=%d body=%q", tc.name, w.Code, w.Body.String())
		}
	}

	// Cross-tenant isolation via MCP: builder cannot get user's backup and vice versa.
	wantToolError(t, callTool(t, h, builderTok, "drop_write", map[string]any{
		"op": "backup.download_link", "input": map[string]any{"backup": userBackupID},
	}), http.StatusNotFound, "not_found")
	wantToolError(t, callTool(t, h, userTok, "drop_write", map[string]any{
		"op": "backup.download_link", "input": map[string]any{"backup": builderBackupID},
	}), http.StatusNotFound, "not_found")

	// RoleAdmin/Owner cannot call user backup writes via MCP (403 forbidden).
	wantToolError(t, callTool(t, h, ownerTok, "drop_write", map[string]any{
		"op": "backup.download_link", "input": map[string]any{"backup": userBackupID},
	}), http.StatusForbidden, "forbidden")
}

func TestMCPCatalogListingsParityAndUserView(t *testing.T) {
	h := hostedMCP(t)
	ownerTok := h.OAuthToken(h.Token(h.Owner()))
	_, userSession := h.User("catalog-user@example.test", "user")
	userTok := h.OAuthToken(userSession)
	_, builderSession := h.User("catalog-builder@example.test", "builder")
	builderTok := h.OAuthToken(builderSession)

	// Seed a published product in the catalog.
	sum := sha256.Sum256([]byte("echo:0.6.0"))
	digest := hex.EncodeToString(sum[:])
	manifestBytes, _ := json.Marshal(map[string]any{
		"schema": "drop.manifest/v1", "app": "echo", "version": "0.6.0",
		"display_name": "PocketContext Echo", "summary": "WhatsApp archive",
		"http_port": 8080, "hook_port": 8081, "health": "tcp",
		"hooks": []string{"resume", "suspend", "terminate"},
		"requires": []string{"persistent_volume"},
		"minimum": map[string]any{"memory_mib": 256, "cpu_quarters": 1, "disk_mib": 2048},
	})
	db := h.App.DB()
	if _, err := db.NewQuery(`INSERT OR IGNORE INTO drop_official_products(product, prefix) VALUES('echo', 'echo')`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT INTO drop_official_releases(digest, product, version, size, min_size, published, archived, commit_url, built_by) VALUES({:d}, 'echo', '0.6.0', 4096, 1, 100, 0, {:c}, {:o})`).
		Bind(dbx.Params{"d": digest, "c": "https://github.com/pocketcontext-labs/pocketcontext-echo/commit/" + digest[:40], "o": h.Owner().Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT OR REPLACE INTO drop_beta_catalog(digest, approved) VALUES({:d}, 1)`).Bind(dbx.Params{"d": digest}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT OR REPLACE INTO drop_beta_probes(digest, contract, state, manifest) VALUES({:d}, 2, 'valid', {:m})`).Bind(dbx.Params{"d": digest, "m": string(manifestBytes)}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Non-admin roles cannot call catalog.listing_set or catalog.listings_import via MCP.
	for _, tok := range []string{userTok, builderTok} {
		wantToolError(t, callTool(t, h, tok, "drop_write", map[string]any{
			"op":    "catalog.listing_set",
			"input": map[string]any{"product": "echo", "tagline": "nope"},
		}), http.StatusForbidden, "forbidden")
	}

	// Admin updates catalog card via drop_write.
	setOut := mustTool(t, h, ownerTok, "drop_write", map[string]any{
		"op": "catalog.listing_set",
		"input": map[string]any{
			"product":    "echo",
			"category":   "Mirror · WhatsApp",
			"tagline":    "Your WhatsApp Web conversations, searchable by AI.",
			"docs_url":   "https://www.pocketcontext.com/echo/",
			"icon":       "brand:echo",
			"sort_order": 60,
		},
	})
	if dig(setOut, "result", "resolved", "category") != "Mirror · WhatsApp" {
		t.Fatalf("catalog.listing_set MCP result = %+v", setOut)
	}

	// User drop_read what=catalog preserves products and includes compact apps metadata.
	userCat := mustTool(t, h, userTok, "drop_read", map[string]any{"what": "catalog"})
	products, _ := userCat["products"].([]any)
	apps, _ := userCat["apps"].([]any)
	if len(products) != 1 || products[0] != "echo" || len(apps) != 1 {
		t.Fatalf("user what=catalog = %+v", userCat)
	}
	appRow, _ := apps[0].(map[string]any)
	if appRow["display_name"] != "PocketContext Echo" || appRow["category"] != "Mirror · WhatsApp" || appRow["docs_url"] != "https://www.pocketcontext.com/echo/" {
		t.Fatalf("user what=catalog app entry = %+v", appRow)
	}

	// Admin drop_read what=catalog_apps returns the full listing for export/sync.
	adminApps := mustTool(t, h, ownerTok, "drop_read", map[string]any{"what": "catalog_apps", "sort": "order"})
	rows, _ := adminApps["apps"].([]any)
	if len(rows) != 1 || dig(rows[0], "listing", "icon") != "brand:echo" {
		t.Fatalf("admin what=catalog_apps = %+v", adminApps)
	}

	// Admin can also switch an existing listing to brand:tape via MCP.
	tapeSet := mustTool(t, h, ownerTok, "drop_write", map[string]any{
		"op": "catalog.listing_set",
		"input": map[string]any{
			"product": "echo",
			"icon":    "brand:tape",
		},
	})
	if dig(tapeSet, "result", "resolved", "icon") != "brand:tape" {
		t.Fatalf("catalog.listing_set brand:tape MCP result = %+v", tapeSet)
	}
	mustTool(t, h, ownerTok, "drop_write", map[string]any{
		"op": "catalog.listing_set",
		"input": map[string]any{
			"product": "echo",
			"icon":    "brand:echo",
		},
	})

	// Admin can batch import via catalog.listings_import with safe defaults.
	impOut := mustTool(t, h, ownerTok, "drop_write", map[string]any{
		"op": "catalog.listings_import",
		"input": map[string]any{
			"schema": dropapi.CatalogListingsSchema,
			"listings": []map[string]any{
				{"product": "echo", "tagline": "Skipped unless overwrite"},
				{"product": "missing-app", "tagline": "Skipped as missing"},
			},
		},
	})
	if dig(impOut, "result", "applied_count") != float64(0) || dig(impOut, "result", "skipped_count") != float64(2) {
		t.Fatalf("catalog.listings_import default result = %+v", impOut)
	}
}
