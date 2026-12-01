package dropserver_test

import (
	"net/http/httptest"
	"strings"
	"testing"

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
