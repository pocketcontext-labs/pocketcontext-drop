package dropserver_test

import (
	"context"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// The archive survives deletion of its source app. Bill its original owner,
// exactly once, across the January/February boundary using actual month lengths.
func TestRetainedBackupBilling(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner, token := h.User("portable-billing@example.test", "user")
	if r := h.Op(token, "billing.buy", nil, "backup-billing-pack"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	start := time.Date(2030, 1, 31, 12, 0, 0, 0, time.UTC)
	p := dbx.Params{"o": owner.Id, "t": start.Unix(), "n": int64(1 << 30)}
	exec := func(query string) {
		t.Helper()
		if _, err := h.App.DB().NewQuery(query).Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created) VALUES('archive',{:o},'deleted-app','source','Crew','sha',1,'pending',{:t})")
	exec("UPDATE drop_backups SET state='ready',bytes={:n} WHERE id='archive'")
	exec("UPDATE drop_backup_meter SET through={:t} WHERE backup='archive'")
	bill := func(at time.Time) {
		t.Helper()
		if err := dropserver.MaintainBackupBillingForTest(context.Background(), h.App, at); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE drop_credit_settings SET backup_microcredits_per_gib_month=5750000 WHERE id=1")
	listed := h.MustOp(token, "backup.list", nil)
	quote := listed["pricing"].(map[string]any)["microcredits_per_gib_month"]
	pinned := listed["backups"].([]any)[0].(map[string]any)["microcredits_per_gib_month"]
	if num(quote) != 5750000 || num(pinned) != 2875000 {
		t.Fatal("backup storage rate was not pinned", quote, pinned)
	}
	bill(start.Add(23 * time.Hour))
	end := start.Add(24 * time.Hour)
	bill(end)
	bill(end)
	view := h.MustOp(token, "billing.get", map[string]any{"kind": "backup_storage"})
	entries := view["entries"].([]any)
	// 2,875,000 microcredits/GiB-month, split evenly between 31 and 28 days.
	if len(entries) != 1 || num(entries[0].(map[string]any)["delta"]) != -97710 {
		t.Fatal("unexpected cross-month debit", entries)
	}
	// A low balance within the overdraft allowance still bills into negative
	// balance and stops at the overdraft floor (-50 credits by default).
	admin := h.Token(h.Owner())
	if r := h.Op(admin, "billing.adjust", map[string]any{"account": owner.Id, "target_microcredits": -49_999_997}, "backup-near-floor"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	bill(start.Add(48 * time.Hour))
	bill(start.Add(72 * time.Hour))
	view = h.MustOp(token, "billing.get", map[string]any{"kind": "backup_storage"})
	entries = view["entries"].([]any)
	if len(entries) != 2 || num(entries[0].(map[string]any)["delta"]) != -3 || num(view["state"].(map[string]any)["balance"]) != -50_000_000 {
		t.Fatal("overdraft floor billing", view)
	}
	// Topping up back above €0.00 resumes billing cleanly for subsequent days
	// without charging skipped intervals whose cursor already advanced.
	topup := start.Add(84 * time.Hour)
	dropserver.SetAgentClock(h.App, func() time.Time { return topup })
	if r := h.Op(token, "billing.buy", nil, "backup-new-pack-1"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	if r := h.Op(token, "billing.buy", nil, "backup-new-pack-2"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	bill(start.Add(96 * time.Hour))
	view = h.MustOp(token, "billing.get", map[string]any{"kind": "backup_storage"})
	entries = view["entries"].([]any)
	if len(entries) != 3 || num(entries[0].(map[string]any)["delta"]) != -102678 {
		t.Fatal("post-topup backup charge", entries)
	}
	bill(start.Add(30 * 24 * time.Hour))
	var through int64
	if err := h.App.DB().NewQuery("SELECT through FROM drop_backup_meter WHERE backup='archive'").Row(&through); err != nil || through != start.Add(7*24*time.Hour).Unix() {
		t.Fatal("charged beyond expiry", through, err)
	}
}

func TestDeleteBackupSettlesBillingAndHandlesDeletedApp(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner, token := h.User("delete-billing@example.test", "user")
	if r := h.Op(token, "billing.buy", nil, "delete-billing-pack"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	start := time.Date(2030, 1, 31, 12, 0, 0, 0, time.UTC)
	backupID := "bak000000000001"
	p := dbx.Params{"id": backupID, "o": owner.Id, "t": start.Unix(), "n": int64(1 << 30)}
	for _, query := range []string{
		"INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created) VALUES({:id},{:o},'deleted-app','source','Deleted Crew','sha',1,'pending',{:t})",
		"UPDATE drop_backups SET state='ready',bytes={:n} WHERE id={:id}",
		"UPDATE drop_backup_meter SET through={:t} WHERE backup={:id}",
	} {
		if _, err := h.App.DB().NewQuery(query).Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	deletedAt := start.Add(24 * time.Hour)
	dropserver.SetAgentClock(h.App, func() time.Time { return deletedAt })
	res := h.Op(token, "backup.delete", map[string]any{"backup": backupID}, "delete-orphaned-backup")
	if res.Status != 200 || res.Result["deleted"] != backupID {
		t.Fatalf("backup.delete: %d %s", res.Status, res.Raw)
	}
	// Accrued storage up to deletion was settled, and later maintenance adds no further charge.
	if err := dropserver.MaintainBackupBillingForTest(context.Background(), h.App, start.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	view := h.MustOp(token, "billing.get", map[string]any{"kind": "backup_storage"})
	entries := view["entries"].([]any)
	if len(entries) != 1 || num(entries[0].(map[string]any)["delta"]) != -97710 {
		t.Fatalf("expected one settled debit at deletion, got %v", entries)
	}
	if list := h.MustOp(token, "backup.list", nil); len(list["backups"].([]any)) != 0 {
		t.Fatalf("deleted backup still listed: %v", list)
	}
}
