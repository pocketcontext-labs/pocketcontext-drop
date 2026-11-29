package dropserver_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// A stale proxy receives a refusal before it can forward an unbudgeted S3
// request, including when it has a valid production-format node credential.
func TestRetiredStorageReservationRefused(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, _, agent := h.Node("old-node", hostA)
	req := httptest.NewRequest("POST", "https://"+droptest.Domain+dropapi.AgentReportRoute, strings.NewReader(`{"schema":"drop.storage-budget/v1","action":"reserve","token":"abcd"}`))
	req.Host = droptest.Domain
	req.TLS = nil
	req.Header.Set("Authorization", agent)
	req.Header.Set("Content-Type", "application/vnd.pocketcontext.storage-budget+json")
	rec := httptest.NewRecorder()
	h.Server.Public().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("legacy reservation status %d", rec.Code)
	}
}

func TestRetiredHoldReleasesDeferredComputeOnce(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner, token := h.User("cutover@example.test", "developer")
	id := createApp(t, h, owner.Id, "cutover")
	if r := h.Op(h.Token(h.Owner()), "credits.adjust", map[string]any{"account": owner.Id, "microcredits": 1000}, "seed-cutover"); r.Status != 200 {
		t.Fatal(r)
	}
	p := dbx.Params{"a": id, "o": owner.Id}
	for _, q := range []string{
		"INSERT INTO drop_credit_pending_compute(source,owner,app,at,seconds,units) VALUES('cutover',{:o},{:a},unixepoch(),1,1)",
		"INSERT INTO drop_usage_state VALUES('retired-s3-hold:'||{:o},'1000')",
	} {
		if _, err := h.App.DB().NewQuery(q).Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := dropserver.Hooks().OnServeStart(&core.ServeEvent{App: h.App}, &appserver.Project{}); err != nil {
			t.Fatal(err)
		}
		wallet := h.MustOp(token, "credits.get", nil)["state"].(map[string]any)
		if num(wallet["balance"]) != 723 || num(wallet["pending_compute_seconds"]) != 0 || num(wallet["reserved"]) != 0 {
			t.Fatal(wallet)
		}
	}
}
