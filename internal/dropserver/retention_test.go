package dropserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

type tracedReplicaStore struct {
	awsx.BlobWriter
	purged []string
	fail   bool
}

func (s *tracedReplicaStore) PurgeReplica(_ context.Context, bucket, id string) error {
	s.purged = append(s.purged, bucket+"/"+id)
	if s.fail {
		return errors.New("S3 unavailable")
	}
	return nil
}
func (s *tracedReplicaStore) PurgeRelease(context.Context, string) error {
	return errors.New("unexpected release deletion")
}

func TestCentralReplicaRetention(t *testing.T) {
	for _, renew := range []bool{true, false} {
		name := "expiry"
		if renew {
			name = "top-up"
		}
		t.Run(name, func(t *testing.T) {
			h := droptest.NewHosted(t, droptest.Options{})
			owner, token := h.User("retention@example.test", "developer")
			id := deployedApp(t, h, token, "retention", 1)
			now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
			bucket := "crew-replica-fixture"
			p := dbx.Params{"a": id, "o": owner.Id, "b": bucket, "n": now.Unix()}
			sql := func(q string) {
				t.Helper()
				if _, err := h.App.DB().NewQuery(q).Bind(p).Execute(); err != nil {
					t.Fatal(err)
				}
			}
			sql("INSERT INTO drop_export_enrollment VALUES({:a},{:o},'2020-01-01')")
			sql("UPDATE drop_credit_accounts SET balance=0 WHERE owner={:o}")
			sql("INSERT INTO drop_retention(app,owner,bucket,due) VALUES({:a},{:o},{:b},{:n})")
			store := &tracedReplicaStore{BlobWriter: h.Releases}
			barrier := &fakeBarrier{}
			svc := dropserver.Services{RetentionGrace: time.Hour, OfflineRetentionDays: 7, Replica: barrier, Releases: store, CrewReplicaBucket: bucket, UsageConfig: awsx.UsageConfig{ReplicaBucket: bucket}}
			dropserver.SetServices(h.App, svc)
			mailFails := true
			var notice string
			h.App.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
				if mailFails {
					return errors.New("SMTP unavailable")
				}
				notice = e.Message.Text
				return nil
			})
			state := func(want string) {
				t.Helper()
				var got string
				if err := h.App.DB().NewQuery("SELECT state FROM drop_retention WHERE app={:a}").Bind(p).Row(&got); err != nil || got != want {
					t.Fatalf("state %s, want %s (%v)", got, want, err)
				}
			}
			run := func(at time.Time, ok bool) {
				t.Helper()
				err := dropserver.MaintainReplicaForTest(context.Background(), h.App, svc, id, at)
				if (err == nil) != ok {
					t.Fatalf("unexpected maintenance error %v", err)
				}
			}
			inventory := func(day time.Time) {
				t.Helper()
				if err := dropserver.SetInventoryForRetentionTest(h.App, bucket, id, day.Format(time.DateOnly), usage.Stored{NoncurrentBytes: usage.GB, Versions: 1}); err != nil {
					t.Fatal(err)
				}
			}
			run(now, true)
			state("funded") // absent inventory cannot authorize deletion
			if !renew {
				sql(`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,body)
                VALUES('open',{:o},{:a},'source','old','epoch',{:n}-950400,{:n}-864000,1,1,'{"retentionDays":7}')`)
			}
			inventory(now)
			run(now, true)
			state("funded") // platform sponsorship suppresses notices even with known inventory
			t.Setenv("DROP_USAGE_EXPORT_START_DAY", "2020-01-01")
			run(now, true)
			state("funded") // a cutover without complete provider evidence is insufficient
			p["yesterday"] = now.AddDate(0, 0, -1).Format(time.DateOnly)
			sql("INSERT INTO drop_daily_exports VALUES({:b},{:yesterday},1,1,'lens','cur',0)")
			sql("INSERT INTO drop_daily_prefix_costs VALUES({:b},{:yesterday},'d-'||{:a},0,0,0,0,0,0,1,1)")
			run(now, false)
			state("notice")
			mailFails = false
			run(now.Add(time.Hour), true)
			state("grace")
			if !strings.Contains(notice, "d-"+id) || !strings.Contains(notice, "Add enough credits") {
				t.Fatal(notice)
			}
			run(now.Add(119*time.Minute), true)
			state("grace")
			if len(store.purged) != 0 {
				t.Fatal("early purge")
			}
			if renew {
				sql("DELETE FROM drop_daily_prefix_costs") // missing reports cannot prevent a funded top-up
				dropserver.SetAgentClock(h.App, func() time.Time { return now.Add(2 * time.Hour) })
				result := h.Op(h.Token(h.Owner()), "credits.adjust", map[string]any{"account": owner.Id, "microcredits": 1000000000}, "retention-funding")
				if result.Status != 200 {
					t.Fatal(result)
				}
				state("funded")
				run(now.Add(120*time.Minute), true)
				state("funded")
				run(now.Add(121*time.Minute), true)
				var holds int
				if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_offline_grants WHERE app={:a} AND node='retention' AND s3_spent>0 AND closed=1").Bind(p).Row(&holds); err != nil || holds != 1 {
					t.Fatalf("renewal holds %d %v", holds, err)
				}
				if len(store.purged) != 0 {
					t.Fatal("purge after top-up")
				}
			} else {
				run(now.Add(2*time.Hour), true)
				state("grace")
				if len(store.purged) != 0 {
					t.Fatal("deleted with a pre-suspension grant outstanding")
				}
				sql("UPDATE drop_offline_grants SET closed=1 WHERE id='open'")
				sql("UPDATE drop_daily_prefix_costs SET has_cur=0")
				run(now.Add(2*time.Hour), true)
				state("grace")
				if len(store.purged) != 0 {
					t.Fatal("purged while provider evidence was missing")
				}
				sql("UPDATE drop_daily_prefix_costs SET has_cur=1")
				barrier.set(true)
				run(now.Add(2*time.Hour), false)
				state("deleting")
				if len(store.purged) != 0 {
					t.Fatal("purge before replication")
				}
				barrier.set(false)
				store.fail = true
				run(now.Add(2*time.Hour), false)
				state("deleting")
				store.fail = false
				run(now.Add(2*time.Hour), true)
				state("deleted")
				run(now.Add(3*time.Hour), true)
				if len(store.purged) != 2 || store.purged[0] != bucket+"/d-"+id || store.purged[1] != store.purged[0] {
					t.Fatal(store.purged)
				}
			}
		})
	}
}
