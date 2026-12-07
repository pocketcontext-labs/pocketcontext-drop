package dropserver_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestWaitlistMembershipAndInvitation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner := h.Token(h.Owner())
	_, user := h.User("other@example.test", "user")
	const address = "join@example.test"
	request := func(action, body string, want int) {
		t.Helper()
		r := h.Request("POST", "/api/drop/waitlist/"+action, "", body)
		if r.Code != want {
			t.Fatalf("%s: %d %s", action, r.Code, r.Body.String())
		}
	}
	list := func() []any {
		return h.MustOp(owner, "waitlist.list", map[string]any{"search": "JOIN@"})["entries"].([]any)
	}
	body := `{"email":"join@example.test","terms_version":"2026-11-26-waitlist"}`
	request("request", body, 202)
	request("request", body, 202)
	if rows := list(); len(rows) != 0 {
		t.Fatal(rows)
	}
	var id string
	var created int64
	var key []byte
	if err := h.App.DB().NewQuery("SELECT id,requested FROM drop_waitlist WHERE email={:email}").Bind(dbx.Params{"email": address}).Row(&id, &created); err != nil {
		t.Fatal(err)
	}
	if err := h.App.DB().NewQuery("SELECT secret FROM drop_waitlist_key").Row(&key); err != nil {
		t.Fatal(err)
	}
	proof := func(purpose string, generation int64) []byte {
		m := hmac.New(sha256.New, key)
		fmt.Fprintf(m, "%s:%s:%d", purpose, id, generation)
		return m.Sum(nil)
	}
	verify := fmt.Sprintf(`{"email":%q,"code":"%06d"}`, address, binary.BigEndian.Uint64(proof("code", created))%1000000)
	request("verify", verify, 200)
	request("verify", verify, 400)
	rows := list()
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	row := rows[0].(map[string]any)
	if row["id"] != id || row["email"] != address || row["state"] != "waiting" {
		t.Fatal(row)
	}
	for _, op := range []string{"waitlist.list", "waitlist.invite", "waitlist.resend", "waitlist.revoke"} {
		if h.Op(user, op, map[string]any{}).Status != 403 {
			t.Fatal(op)
		}
	}
	args := map[string]any{"id": id}
	inviteArgs := map[string]any{"id": id, "role": "developer"}
	h.MustOp(owner, "waitlist.invite", inviteArgs)
	h.MustOp(owner, "waitlist.invite", inviteArgs)
	if got := h.Op(owner, "waitlist.invite", map[string]any{"id": id, "role": "admin"}).Status; got != 409 {
		t.Fatalf("changing an open invitation role returned %d", got)
	}
	var count int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_waitlist_mail WHERE kind='welcome'").Row(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	row = list()[0].(map[string]any)
	if row["state"] != "open" || row["mail_state"] != "queued" {
		t.Fatal(row)
	}
	if h.Op(owner, "waitlist.resend", args).Status != 409 {
		t.Fatal("resend cooldown")
	}
	h.MustOp(owner, "waitlist.revoke", args)
	if list()[0].(map[string]any)["state"] != "revoked" {
		t.Fatal(list())
	}
	h.MustOp(owner, "waitlist.invite", args)
	token := fmt.Sprintf("%s.%x", id, proof("leave", 0))
	v, _ := json.Marshal(map[string]string{"token": token})
	request("leave", string(v), 200)
	request("leave", string(v), 200)
	if rows := list(); len(rows) != 0 {
		t.Fatal(rows)
	}
	request("request", strings.Replace(body, "-waitlist", "-old", 1), 428)
	if time.Now().Unix()-created > 60 {
		t.Fatal("unexpected challenge timestamp")
	}
}

func TestWaitlistWorkerRetriesCommittedMail(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	type delivered struct{ subject, html, text string }
	message := make(chan delivered, 4)
	first := true
	h.App.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		if first {
			first = false
			return errors.New("synthetic SMTP outage")
		}
		message <- delivered{e.Message.Subject, e.Message.HTML, e.Message.Text}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { dropserver.Hooks().Background(ctx, h.App); close(finished) }()
	defer func() { cancel(); <-finished }()
	if r := h.Request("POST", "/api/drop/waitlist/request", "", `{"email":"worker@example.test","terms_version":"2026-11-26-waitlist"}`); r.Code != 202 {
		t.Fatal(r.Body.String())
	}
	deadline := time.Now().Add(12 * time.Second)
	for {
		var count int
		err := h.App.DB().NewQuery("SELECT count(*) FROM drop_waitlist_mail WHERE state='queued' AND attempts=1 AND due BETWEEN unixepoch()+1 AND unixepoch()+31").Row(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SMTP failure was not scheduled for retry")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := h.App.DB().NewQuery("UPDATE drop_waitlist_mail SET due=0").Execute(); err != nil {
		t.Fatal(err)
	}
	var msg delivered
	select {
	case msg = <-message:
	case <-time.After(10 * time.Second):
		t.Fatal("no verification mail after retry")
	}
	codes := regexp.MustCompile(`^([0-9]{6}) is your Drop waitlist verification code$`).FindStringSubmatch(msg.subject)
	if len(codes) != 2 || !strings.Contains(msg.html, codes[1]) || !strings.HasPrefix(msg.text, codes[1]+"\n") {
		t.Fatalf("missing verification code: subject=%q", msg.subject)
	}
	if strings.Contains(msg.html, "/#/waitlist/leave") || strings.Contains(msg.text, "/#/waitlist/leave") {
		t.Fatal("verification code email should not contain a leave link")
	}
	if r := h.Request("POST", "/api/drop/waitlist/verify", "", fmt.Sprintf(`{"email":"worker@example.test","code":%q}`, codes[1])); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	owner := h.Token(h.Owner())
	row := h.MustOp(owner, "waitlist.list", nil)["entries"].([]any)[0].(map[string]any)
	h.MustOp(owner, "waitlist.invite", map[string]any{"id": row["id"]})
	select {
	case msg = <-message:
	case <-time.After(10 * time.Second):
		t.Fatal("no welcome email")
	}
	if msg.subject != "You’re invited to PocketContext Drop Beta" ||
		!strings.Contains(msg.html, "/#/invite?email=worker%40example.test") ||
		!strings.Contains(msg.html, "/#/waitlist/leave?token=") ||
		!strings.Contains(msg.text, "/#/invite?email=worker%40example.test") {
		t.Fatalf("incorrect welcome invitation: subject=%q", msg.subject)
	}
}

func TestUnifiedEntryKeepsAdmissionPrivate(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	h.Invite("invited@example.test", "user")
	h.User("existing@example.test", "user")
	for _, email := range []string{"invited@example.test", "existing@example.test", "unknown@example.test"} {
		r := h.Request("POST", "/api/drop/waitlist/request", "", fmt.Sprintf(`{"email":%q,"check_access":true}`, email))
		if r.Code != 200 || !strings.Contains(r.Body.String(), fmt.Sprintf(`"admitted":%t`, email != "unknown@example.test")) {
			t.Fatal(email, r.Body.String())
		}
	}
	var pending int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_waitlist").Row(&pending); err != nil || pending != 0 {
		t.Fatal("access check stored an address", pending, err)
	}
	var generic string
	for _, email := range []string{"unknown@example.test", "invited@example.test", "existing@example.test"} {
		r := h.Request("POST", "/api/drop/waitlist/request", "", fmt.Sprintf(`{"email":%q,"terms_version":"2026-11-26-waitlist"}`, email))
		if r.Code != 202 {
			t.Fatal(r.Code, r.Body)
		}
		if generic == "" {
			generic = r.Body.String()
		} else if generic != r.Body.String() {
			t.Fatal("admission leaked in public response")
		}
		reject := h.Request("POST", "/api/drop/waitlist/verify", "", fmt.Sprintf(`{"email":%q,"code":"xxxxxx"}`, email))
		if reject.Code != 400 || !strings.Contains(reject.Body.String(), "invalid_input") {
			t.Fatal(reject.Body)
		}
		id := h.RequestOTP(email)
		if email == "unknown@example.test" {
			h.NoMail()
			continue
		}
		m := h.Mail()
		if m.Email != email {
			t.Fatal("unexpected sign-in recipient")
		}
		if h.RedeemCode(id, m.Code).Record["email"] != email {
			t.Fatal("sign-in failed")
		}
	}
	var count int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_waitlist_mail WHERE kind='code'").Row(&count); err != nil || count != 1 {
		t.Fatal("only unknown address should receive a waitlist code", count, err)
	}
}
func TestReturningWaitlistMemberRetainsVerificationDate(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	const joined = "2026-01-01T00:00:00Z"
	const address = "returning@example.test"
	const id = "returning000001"
	_, err := h.App.DB().NewQuery("INSERT INTO drop_waitlist(id,email,terms,requested,verified_at) VALUES({:id},{:email},'2026-11-26-waitlist',0,{:joined})").Bind(dbx.Params{"id": id, "email": address, "joined": joined}).Execute()
	if err != nil {
		t.Fatal(err)
	}
	r := h.Request("POST", "/api/drop/waitlist/request", "", fmt.Sprintf(`{"email":%q,"terms_version":"2026-11-26-waitlist"}`, address))
	if r.Code != 202 {
		t.Fatal(r.Body)
	}
	var key []byte
	var gen int64
	if err := h.App.DB().NewQuery("SELECT generation,secret FROM drop_waitlist_mail,drop_waitlist_key WHERE kind='code'").Row(&gen, &key); err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "code:%s:%d", id, gen)
	body := fmt.Sprintf(`{"email":%q,"code":"%06d"}`, address, binary.BigEndian.Uint64(m.Sum(nil))%1000000)
	for _, want := range []int{200, 400} {
		if r := h.Request("POST", "/api/drop/waitlist/verify", "", body); r.Code != want {
			t.Fatal(r.Code, r.Body)
		}
	}
	var actual string
	if err := h.App.DB().NewQuery("SELECT verified_at FROM drop_waitlist").Row(&actual); err != nil || actual != joined {
		t.Fatal(actual, err)
	}
}

func TestLoginAccessRequiresOnlyApplicableConsent(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	h.Node("fixture-node", "fixture-host")
	h.MustOp(h.Token(h.Owner()), "node.set_pool", map[string]any{"node": "fixture-node", "pool": "shared"})
	h.Invite("invited@example.test", "user")
	h.Invite("pending@example.test", "user")
	h.RequestOTP("pending@example.test")
	returning, _ := h.User("returning@example.test", "user")
	returning.Set("beta_terms_version", "fixture-terms")
	returning.Set("beta_terms_pending", false)
	if err := h.App.Save(returning); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		address           string
		admitted, consent bool
	}{
		{"invited@example.test", true, true}, {"pending@example.test", true, true}, {returning.Email(), true, false}, {droptest.OwnerEmail, true, false}, {"uninvited@example.test", false, false},
	} {
		w := h.Request("POST", "/api/drop/waitlist/request", "", fmt.Sprintf(`{"email":%q,"check_access":true,"login_flow":true}`, tc.address))
		var result map[string]bool
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || len(result) != 2 || result["admitted"] != tc.admitted || result["needs_consent"] != tc.consent {
			t.Fatalf("%s: %d %s", tc.address, w.Code, w.Body)
		}
	}
	var count int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_waitlist").Row(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestDirectAdminInvitationAndCustomerCredits(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	mail := make(chan string, 1)
	h.App.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		if e.Message.Subject == "You’re invited to administer PocketContext Drop" {
			mail <- e.Message.To[0].Address + " " + e.Message.Text
			return nil
		}
		return e.Next()
	})
	owner := h.Token(h.Owner())
	const email = "admin-invite@example.test"
	h.MustOp(owner, "invite.create", map[string]any{"email": email, "role": "admin"})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); dropserver.Hooks().Background(ctx, h.App) }()
	defer func() { cancel(); <-finished }()
	select {
	case msg := <-mail:
		if !strings.HasPrefix(msg, email+" ") || !strings.Contains(msg, "/#/invite?email=admin-invite%40example.test") {
			t.Fatal("incorrect admin invitation")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("admin invitation was not delivered")
	}
	admin := h.SignIn(email).Token
	adminID := h.MustOp(admin, "me", nil)["id"]
	wantError(t, h.Op(admin, "billing.get", nil), 404, "not_found")
	wantError(t, h.Op(admin, "billing.buy", nil, "admin-buy"), 403, "forbidden")
	wantError(t, h.Op(owner, "billing.adjust", map[string]any{"account": adminID, "microcredits": 1}, "adjust-admin"), 404, "not_found")
	wantError(t, h.Op(admin, "app.start", map[string]any{"app": "example"}), 403, "forbidden")
	for _, role := range []string{"user", "developer"} {
		account, token := h.User(role+"@example.test", role)
		if r := h.Op(token, "billing.buy", nil, "pack"); r.Status != 200 {
			t.Fatal(r.Raw)
		}
		state := h.MustOp(owner, "billing.get", map[string]any{"account": account.Id})["state"].(map[string]any)
		if num(state["balance"]) <= 0 {
			t.Fatal("missing customer balance")
		}
	}
	if len(h.MustOp(owner, "billing.accounts", nil)["accounts"].([]any)) != 2 {
		t.Fatal("unexpected number of customer accounts")
	}
	var n int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_credit_accounts").Row(&n); err != nil || n != 2 {
		t.Fatalf("credit accounts: %d, %v", n, err)
	}
}

func TestWaitlistToggleAndOpenSignIn(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner := h.Token(h.Owner())
	_, user := h.User("member@example.test", "user")

	// Default state: waitlist enabled (invite-only).
	if got := h.MustOp(owner, "waitlist.settings", nil)["enabled"]; got != true {
		t.Fatalf("default waitlist.settings = %v, want true", got)
	}
	if got := h.MustOp(owner, "user.directory", nil)["waitlist_enabled"]; got != true {
		t.Fatalf("default user.directory waitlist_enabled = %v, want true", got)
	}
	if w := h.Request("GET", "/api/bundle/auth-mode", "", ""); w.Code != 200 || w.Header().Get("X-Drop-Waitlist-Enabled") != "true" {
		t.Fatalf("default auth-mode header = %q (status %d)", w.Header().Get("X-Drop-Waitlist-Enabled"), w.Code)
	}

	// Non-admins cannot read or toggle waitlist settings, and missing enabled is 400.
	wantError(t, h.Op(user, "waitlist.settings", nil), 403, "forbidden")
	wantError(t, h.Op(user, "waitlist.configure", map[string]any{"enabled": false}), 403, "forbidden")
	wantError(t, h.Op(owner, "waitlist.configure", map[string]any{}), 400, "invalid_input")

	// Disable the waitlist: open email sign-in.
	if got := h.MustOp(owner, "waitlist.configure", map[string]any{"enabled": false})["enabled"]; got != false {
		t.Fatalf("waitlist.configure(false) = %v", got)
	}
	if got := h.MustOp(owner, "waitlist.settings", nil)["enabled"]; got != false {
		t.Fatalf("waitlist.settings after disable = %v", got)
	}
	if got := h.MustOp(owner, "user.directory", nil)["waitlist_enabled"]; got != false {
		t.Fatalf("user.directory waitlist_enabled after disable = %v", got)
	}
	if w := h.Request("GET", "/api/bundle/auth-mode", "", ""); w.Code != 200 || w.Header().Get("X-Drop-Waitlist-Enabled") != "false" {
		t.Fatalf("disabled auth-mode header = %q (status %d)", w.Header().Get("X-Drop-Waitlist-Enabled"), w.Code)
	}

	// Uninvited email is admitted through check_access and AllowSignIn.
	w := h.Request("POST", "/api/drop/waitlist/request", "", `{"email":"open-user@example.test","check_access":true,"login_flow":true}`)
	var access map[string]bool
	if err := json.Unmarshal(w.Body.Bytes(), &access); err != nil || w.Code != 200 || !access["admitted"] {
		t.Fatalf("open check_access: %d %s", w.Code, w.Body.String())
	}
	if allowed, err := dropserver.AllowSignIn(h.App, "open-user@example.test"); err != nil || !allowed {
		t.Fatalf("AllowSignIn(open-user) = %v, %v", allowed, err)
	}
	// Reserved local address stays refused even when the waitlist is disabled.
	if allowed, err := dropserver.AllowSignIn(h.App, "account@drop.invalid"); err != nil || allowed {
		t.Fatalf("AllowSignIn(local) = %v, %v", allowed, err)
	}

	// Anyone with a valid email can sign in with a 6-digit code and gets role=user + credit wallet.
	auth := h.SignIn("open-user@example.test")
	me := h.MustOp(auth.Token, "me", nil)
	if me["role"] != "user" || me["admin"] != false || me["owner"] != false {
		t.Fatalf("open sign-in me = %v", me)
	}
	if credits, _ := me["credits"].(map[string]any); credits == nil || num(credits["overdraft_limit"]) != 50 {
		t.Fatalf("open sign-in credits = %v", me["credits"])
	}

	// Defence in depth: direct record creation cannot escalate role above user without an invite.
	users, _ := h.App.FindCollectionByNameOrId("users")
	rec := core.NewRecord(users)
	rec.SetEmail("forced-user@example.test")
	rec.SetRandomPassword()
	rec.Set("role", "admin")
	if err := h.App.Save(rec); err != nil {
		t.Fatalf("direct save while open: %v", err)
	}
	if rec.GetString("role") != "user" {
		t.Fatalf("open sign-up elevated role to %q, want user", rec.GetString("role"))
	}

	// Explicit developer invitations still grant the developer role while waitlist is disabled.
	h.Invite("invited-dev@example.test", "developer")
	devAuth := h.SignIn("invited-dev@example.test")
	if got := h.MustOp(devAuth.Token, "me", nil)["role"]; got != "developer" {
		t.Fatalf("invited developer role = %v, want developer", got)
	}

	// Re-enabling the waitlist restores invite-only admission while keeping existing accounts working.
	if got := h.MustOp(owner, "waitlist.configure", map[string]any{"enabled": true})["enabled"]; got != true {
		t.Fatalf("waitlist.configure(true) = %v", got)
	}
	if allowed, err := dropserver.AllowSignIn(h.App, "blocked-again@example.test"); err != nil || allowed {
		t.Fatalf("AllowSignIn(blocked-again) = %v, %v", allowed, err)
	}
	w = h.Request("POST", "/api/drop/waitlist/request", "", `{"email":"blocked-again@example.test","check_access":true,"login_flow":true}`)
	if err := json.Unmarshal(w.Body.Bytes(), &access); err != nil || w.Code != 200 || access["admitted"] {
		t.Fatalf("re-enabled check_access: %d %s", w.Code, w.Body.String())
	}
	// Existing open-signup user can still sign in after waitlist is re-enabled.
	if r := h.Op(auth.Token, "me", nil); r.Status != 200 {
		t.Fatalf("existing user after re-enable: %d %s", r.Status, r.Raw)
	}
}
