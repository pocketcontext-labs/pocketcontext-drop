package dropserver_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func appOf(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	app, ok := result["app"].(map[string]any)
	if !ok {
		t.Fatalf("no app in %v", result)
	}
	return app
}

func num(v any) int {
	f, _ := v.(float64)
	return int(f)
}

// TestAppValidation: the server refuses what the node's renderer would.
func TestAppValidation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("app-owner@example.test", "developer")
	newDevApp(t, h, token, "dev-valid-app")
	for _, c := range []struct {
		field string
		in    map[string]any
	}{
		{"name", map[string]any{"app": "dev-valid-app", "name": "  "}},
		{"name", map[string]any{"app": "dev-valid-app", "name": strings.Repeat("x", 81)}},
		{"name", map[string]any{"app": "dev-valid-app", "name": "bad\x07name"}},
		{"desired_state", map[string]any{"app": "dev-valid-app", "desired_state": "absent"}},
		{"idle_timeout_ms", map[string]any{"app": "dev-valid-app", "idle_timeout_ms": 59999}},
		{"idle_timeout_ms", map[string]any{"app": "dev-valid-app", "idle_timeout_ms": 86400001}},
		{"vcpu", map[string]any{"app": "dev-valid-app", "vcpu": 3}},
		{"vcpu", map[string]any{"app": "dev-valid-app", "vcpu": 0}},
		{"memory_mib", map[string]any{"app": "dev-valid-app", "memory_mib": 127}},
		{"memory_mib", map[string]any{"app": "dev-valid-app", "memory_mib": 4097}},
		{"disk_mib", map[string]any{"app": "dev-valid-app", "disk_mib": 255}},
		{"disk_mib", map[string]any{"app": "dev-valid-app", "disk_mib": 16385}},
		{"http_port", map[string]any{"app": "dev-valid-app", "http_port": 0}},
		{"http_port", map[string]any{"app": "dev-valid-app", "http_port": 65536}},
		{"executable_name", map[string]any{"app": "dev-valid-app", "executable_name": "../bin/sh"}},
		{"executable_name", map[string]any{"app": "dev-valid-app", "executable_name": "Server"}},
		{"args", map[string]any{"app": "dev-valid-app", "args": make([]string, 65)}},
		{"args", map[string]any{"app": "dev-valid-app", "args": []string{strings.Repeat("a", 4097)}}},
		{"args", map[string]any{"app": "dev-valid-app", "args": []string{"a\x00b"}}},
		{"health_kind", map[string]any{"app": "dev-valid-app", "health_kind": "grpc"}},
		{"health_path", map[string]any{"app": "dev-valid-app", "health_path": "/up"}},
		{"health_path", map[string]any{"app": "dev-valid-app", "health_kind": "http", "health_path": "no-slash"}},
		{"health_path", map[string]any{"app": "dev-valid-app", "health_kind": "http", "health_path": "/has space"}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"lower": "x"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"HOME": "/root"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"PATH": "/bin"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"NIBRUN_HOSTNAME": "x"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"DROP_TOKEN": "x"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"A": "${NIBRUN_DATA_DIR}"}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"A": strings.Repeat("v", 4097)}}}},
		{"env", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"A": "nul\x00"}}}},
	} {
		r := h.Op(token, "app.set", c.in)
		wantError(t, r, 400, "invalid_input")
		if field, _ := r.Error["data"].(map[string]any)["field"].(string); field != c.field {
			t.Errorf("%v: field %q, want %q", c.in, field, c.field)
		}
	}
	many := map[string]string{}
	for i := 0; i < 65; i++ {
		many["V"+strings.Repeat("X", i)] = "x"
	}
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": many}}), 400, "invalid_input")
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-valid-app", "colour": "red"}), 400, "invalid_input")
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-valid-app", "slug": "renamed"}), 400, "invalid_input")
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-valid-app"}), 400, "invalid_input")
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-valid-app", "env": map[string]any{"set": map[string]string{"A": "1"}, "unset": []string{"A"}}}), 400, "invalid_input")
	if n := len(events(t, h, "app.set")); n != 0 {
		t.Fatalf("refused calls wrote events: %d", n)
	}
}

func TestRetainedDisk(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("disk@example.test", "developer")
	newDevAppWith(t, h, token, "dev-large", map[string]any{"disk_mib": 8192})
	h.MustOp(token, "app.archive", map[string]any{"app": "dev-large"})
	newDevAppWith(t, h, token, "dev-small", map[string]any{"disk_mib": 2048})
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-small", "disk_mib": 4096}), 409, "quota_exceeded")
	h.MustOp(token, "app.restore", map[string]any{"app": "dev-large"})
	if q := h.MustOp(token, "app.list", nil)["quota"].(map[string]any); num(q["used"]) != 10240 || num(q["limit"]) != 10240 {
		t.Fatalf("quota %v", q)
	}
}

// TestDeploymentBumps: a change to the instance configuration gives a new
// deployment; the name, start, stop and the disk do not.
func TestDeploymentBumps(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("user@example.test", "developer")
	newDevAppWith(t, h, token, "dev-bump", map[string]any{"name": "Bump", "env": map[string]string{"A": "1"}, "args": []string{"x"}})
	seq := 1
	for _, c := range []struct {
		change map[string]any
		bump   bool
	}{
		{map[string]any{"name": "Renamed"}, false},
		{map[string]any{"disk_mib": 2048}, false},
		{map[string]any{"desired_state": "stopped"}, false},
		{map[string]any{"desired_state": "on-request"}, false}, // back to the mode it had
		{map[string]any{"desired_state": "running"}, true},     // the activation changes
		{map[string]any{"idle_timeout_ms": 600000}, true},
		{map[string]any{"vcpu": 2}, true},
		{map[string]any{"vcpu": 2}, false}, // same value
		{map[string]any{"memory_mib": 1024}, true},
		{map[string]any{"http_port": 80}, true},
		{map[string]any{"http_port": 65535}, true},
		{map[string]any{"executable_name": "crew"}, true},
		{map[string]any{"args": []string{"x"}}, false},
		{map[string]any{"args": []string{"y"}}, true},
		{map[string]any{"args": []string{}}, true},
		{map[string]any{"env": map[string]any{"set": map[string]string{"A": "1"}}}, false},
		{map[string]any{"env": map[string]any{"set": map[string]string{"B": "2"}}}, true},
		{map[string]any{"env": map[string]any{"unset": []string{"NOT_SET"}}}, false},
		{map[string]any{"env": map[string]any{"unset": []string{"B"}}}, true},
		{map[string]any{"health_kind": "http"}, true},
		{map[string]any{"health_path": "/up"}, true},
		{map[string]any{"health_kind": "tcp"}, true},
	} {
		in := map[string]any{"app": "dev-bump"}
		for k, v := range c.change {
			in[k] = v
		}
		r := h.MustOp(token, "app.set", in)
		if c.bump {
			seq++
		}
		app := appOf(t, r)
		if r["deployment_bumped"] != c.bump || num(app["deployment_seq"]) != seq || !strings.HasSuffix(app["deployment_id"].(string), "-dep-"+strconv.Itoa(seq)) {
			t.Fatalf("%v: bumped %v, seq %v, want %v and %d", c.change, r["deployment_bumped"], app["deployment_seq"], c.bump, seq)
		}
	}
	for _, op := range []string{"app.stop", "app.start"} {
		if app := appOf(t, h.MustOp(token, op, map[string]any{"app": "dev-bump"})); num(app["deployment_seq"]) != seq {
			t.Fatalf("%s bumped the deployment", op)
		}
	}
	e := events(t, h, "app.set")
	detail := map[string]any{}
	_ = e[len(e)-1].UnmarshalJSONField("detail", &detail)
	if detail["deployment_bumped"] != true || num(detail["deployment_seq"]) != seq {
		t.Fatalf("event detail %v", detail)
	}
}

// TestStartStopKeepsTheMode: app.start returns a stopped app to the state it
// had before it stopped.
func TestStartStopKeepsTheMode(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("user@example.test", "developer")
	newDevAppWith(t, h, token, "dev-mode", map[string]any{"name": "Mode", "desired_state": "running", "start_state": "running"})
	state := func(op string) any {
		return appOf(t, h.MustOp(token, op, map[string]any{"app": "dev-mode"}))["desired_state"]
	}
	if state("app.stop") != "stopped" || state("app.start") != "running" {
		t.Fatal("start did not return to running")
	}
	h.MustOp(token, "app.set", map[string]any{"app": "dev-mode", "desired_state": "on-request"})
	if state("app.stop") != "stopped" || state("app.start") != "on-request" {
		t.Fatal("start did not return to on-request")
	}
	newDevAppWith(t, h, token, "dev-off-app", map[string]any{"name": "Off", "desired_state": "stopped", "start_state": "on-request"})
	if appOf(t, h.MustOp(token, "app.start", map[string]any{"app": "dev-off-app"}))["desired_state"] != "on-request" {
		t.Fatal("an app created stopped starts on request")
	}
}

// TestSecretOperations: values go to the secret store at the plan's
// parameter, the database keeps metadata only, every change bumps the
// deployment, and names follow the renderer's rules.
func TestSecretOperations(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	user, token := h.User("user@example.test", "developer")
	id := newDevAppWith(t, h, token, "dev-secret-app", map[string]any{"name": "Secret", "env": map[string]string{"PLAIN": "x"}})
	app := appOf(t, h.MustOp(token, "app.get", map[string]any{"app": id}))
	nib := app["nib_app_id"].(string)
	parameter := "/drop/apps/" + nib[2:] + "/API_KEY"
	set := h.MustOp(token, "secret.set", map[string]any{"app": "dev-secret-app", "name": "API_KEY", "value": "first value"})
	secret := set["secret"].(map[string]any)
	if secret["name"] != "API_KEY" || num(secret["version"]) != 1 || num(secret["length"]) != 11 || secret["set_via"] != "ui" ||
		secret["updated_by"] != user.Id || set["deployment_bumped"] != true || set["deployment_id"] != nib+"-dep-2" {
		t.Fatalf("%v", set)
	}
	if v, err := h.Secrets.Get(context.Background(), parameter, 1); err != nil || v != "first value" {
		t.Fatalf("store %q %v", v, err)
	}
	again := h.MustOp(token, "secret.set", map[string]any{"app": "dev-secret-app", "name": "API_KEY", "value": "second"})
	if num(again["secret"].(map[string]any)["version"]) != 2 || again["deployment_id"] != nib+"-dep-3" {
		t.Fatalf("%v", again)
	}
	if v, _ := h.Secrets.Get(context.Background(), parameter, 2); v != "second" {
		t.Fatalf("version 2 = %q", v)
	}
	listed := h.MustOp(token, "secret.list", map[string]any{"app": "dev-secret-app"})["secrets"].([]any)
	if len(listed) != 1 || num(listed[0].(map[string]any)["version"]) != 2 {
		t.Fatalf("%v", listed)
	}
	if detail := h.MustOp(token, "app.get", map[string]any{"app": "dev-secret-app"}); len(detail["secrets"].([]any)) != 1 {
		t.Fatalf("%v", detail)
	}
	for _, c := range []struct {
		name, value, field string
	}{
		{"lower", "x", "name"}, {"HOME", "x", "name"}, {"NIBRUN_X", "x", "name"}, {"DROP_X", "x", "name"}, {"PATH", "x", "name"},
		{"PLAIN", "x", "name"}, {"OK", "", "value"}, {"OK", strings.Repeat("v", 4097), "value"}, {"OK", "${NIBRUN_OTHER}", "value"},
	} {
		r := h.Op(token, "secret.set", map[string]any{"app": "dev-secret-app", "name": c.name, "value": c.value})
		wantError(t, r, 400, "invalid_input")
		if field := r.Error["data"].(map[string]any)["field"]; field != c.field {
			t.Errorf("%s: field %v", c.name, field)
		}
	}
	wantError(t, h.Op(token, "app.set", map[string]any{"app": "dev-secret-app", "env": map[string]any{"set": map[string]string{"API_KEY": "plain"}}}), 400, "invalid_input")
	// An idempotency key is ignored: no hash of a value is stored.
	h.MustOp(token, "secret.set", map[string]any{"app": "dev-secret-app", "name": "OTHER", "value": "v"})
	if r := h.Op(token, "secret.set", map[string]any{"app": "dev-secret-app", "name": "OTHER", "value": "w"}, "key-1"); r.Status != 200 || r.Replayed {
		t.Fatalf("%d %s", r.Status, r.Raw)
	}
	if n, _ := h.App.CountRecords("op_keys"); n != 0 {
		t.Fatalf("secret.set stored %d idempotency keys", n)
	}
	deleted := h.MustOp(token, "secret.delete", map[string]any{"app": "dev-secret-app", "name": "API_KEY"})
	if deleted["deleted"] != "API_KEY" || deleted["deployment_bumped"] != true {
		t.Fatalf("%v", deleted)
	}
	if _, err := h.Secrets.Get(context.Background(), parameter, 2); err == nil {
		t.Fatal("secret.delete left the parameter")
	}
	wantError(t, h.Op(token, "secret.delete", map[string]any{"app": "dev-secret-app", "name": "API_KEY"}), 404, "not_found")
	if n := len(events(t, h, "secret.set")) + len(events(t, h, "secret.delete")); n != 5 {
		t.Fatalf("%d secret events", n)
	}
}

// TestSecretStoreUnavailable: without a store secret writes answer 503, and a
// failing store answers 502 and changes nothing.
func TestSecretStoreUnavailable(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{NoSecrets: true})
	_, token := h.User("app-owner@example.test", "developer")
	newDevApp(t, h, token, "dev-no-store")
	wantError(t, h.Op(token, "secret.set", map[string]any{"app": "dev-no-store", "name": "A", "value": "v"}), 503, "secrets_unavailable")

	failing := droptest.NewHosted(t, droptest.Options{Secrets: failingStore{}})
	_, token = failing.User("app-owner@example.test", "developer")
	newDevApp(t, failing, token, "dev-failing")
	wantError(t, failing.Op(token, "secret.set", map[string]any{"app": "dev-failing", "name": "A", "value": "v"}), 502, "secret_store_failed")
	if n, _ := failing.App.CountRecords("app_secret_names"); n != 0 {
		t.Fatal("a failed store call left a secret name")
	}
	if app := appOf(t, failing.MustOp(token, "app.get", map[string]any{"app": "dev-failing"})); num(app["deployment_seq"]) != 1 {
		t.Fatal("a failed store call bumped the deployment")
	}
}

// TestAppRename: owners rename active apps (including managed catalog/tiered
// apps) without bumping deployment_seq or changing slug/hostname; archived apps
// and invalid names are refused; app.set allows name-only changes on managed
// apps while still refusing runtime setting mutations.
func TestAppRename(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, userTok := h.User("user@example.test", "user")
	_, otherTok := h.User("other@example.test", "user")
	ownerTok := h.Token(h.Owner())

	// Seed an official catalog app owned by user@example.test.
	userRec, err := h.App.FindAuthRecordByEmail("users", "user@example.test")
	if err != nil {
		t.Fatal(err)
	}
	col, err := h.App.FindCachedCollectionByNameOrId("apps")
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.Set("owner", userRec.Id)
	rec.Set("name", "Original Title")
	rec.Set("slug", "crew-rename-test")
	rec.Set("nib_app_id", "d-renametest00001")
	rec.Set("volume_id", "d-renametest00001-vol")
	rec.Set("hostname", "crew-rename-test.apps.example.test")
	rec.Set("desired_state", "on-request")
	rec.Set("start_state", "on-request")
	rec.Set("idle_timeout_ms", 300000)
	rec.Set("vcpu", 1)
	rec.Set("memory_mib", 512)
	rec.Set("disk_mib", 2048)
	rec.Set("http_port", 8080)
	rec.Set("hook_port", 8081)
	rec.Set("executable_name", "crew")
	rec.Set("args", []string{})
	rec.Set("env", map[string]string{})
	rec.Set("health_kind", "tcp")
	rec.Set("health_path", "")
	rec.Set("deployment_seq", 1)
	rec.Set("official_product", "crew")
	if err := h.App.Save(rec); err != nil {
		t.Fatal(err)
	}

	// Owner renames via app.rename (slug, hostname and deployment_seq stay intact).
	renamed := appOf(t, h.MustOp(userTok, "app.rename", map[string]any{"app": rec.Id, "name": "  Team Crew  "}))
	if renamed["name"] != "Team Crew" || renamed["slug"] != "crew-rename-test" || num(renamed["deployment_seq"]) != 1 {
		t.Fatalf("renamed app: %+v", renamed)
	}
	evs := events(t, h, "app.rename")
	if len(evs) != 1 {
		t.Fatalf("want 1 app.rename event, got %d", len(evs))
	}
	var detail map[string]any
	_ = evs[0].UnmarshalJSONField("detail", &detail)
	if detail["previous_name"] != "Original Title" || detail["name"] != "Team Crew" {
		t.Fatalf("app.rename event detail: %+v", detail)
	}

	// app.set with name-only also works on managed apps, while runtime fields remain forbidden.
	viaSet := h.MustOp(userTok, "app.set", map[string]any{"app": rec.Id, "name": "Team Crew v2"})
	if appOf(t, viaSet)["name"] != "Team Crew v2" || viaSet["deployment_bumped"] != false {
		t.Fatalf("app.set name-only on managed app: %+v", viaSet)
	}
	wantError(t, h.Op(userTok, "app.set", map[string]any{"app": rec.Id, "name": "Nope", "vcpu": 2}), 403, "forbidden")

	// Validation, isolation and role boundaries.
	wantError(t, h.Op(userTok, "app.rename", map[string]any{"app": rec.Id, "name": "   "}), 400, "invalid_input")
	wantError(t, h.Op(userTok, "app.rename", map[string]any{"app": rec.Id, "name": strings.Repeat("a", 81)}), 400, "invalid_input")
	wantError(t, h.Op(otherTok, "app.rename", map[string]any{"app": rec.Id, "name": "Stolen"}), 404, "not_found")
	wantError(t, h.Op(ownerTok, "app.rename", map[string]any{"app": rec.Id, "name": "Admin Edit"}), 403, "forbidden")

	// Archived app refuses rename.
	h.MustOp(userTok, "app.archive", map[string]any{"app": rec.Id})
	wantError(t, h.Op(userTok, "app.rename", map[string]any{"app": rec.Id, "name": "Archived Edit"}), 409, dropapi.CodeAppArchived)
}
