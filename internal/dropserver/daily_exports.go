package dropserver

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("usage.import_daily", importDailyExports) }

func digestDaily(fields ...any) string {
	b, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	} // fields are strings, integers and typed slices
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// The operation framework commits the header, replacement rows and audit event together.
func importDailyExports(c *Ctx, in *dropapi.UsageDailyInput) (any, error) {
	s := servicesOf(c.App)
	if in.Bucket == "" || in.Bucket != s.UsageConfig.ReplicaBucket {
		return nil, Invalid("bucket", "Expected the configured replica bucket.")
	}
	if in.Day >= time.Now().UTC().Format(time.DateOnly) {
		return nil, Invalid("day", "Only completed UTC days can be imported.")
	}
	rows, remainder, err := in.Allocate()
	if err != nil {
		return nil, Invalid("exports", err.Error())
	}
	sort.Slice(in.Lens, func(i, j int) bool { return in.Lens[i].Prefix < in.Lens[j].Prefix })
	sort.Slice(in.CUR, func(i, j int) bool { return in.CUR[i].Prefix < in.CUR[j].Prefix })
	lens := digestDaily(in.BucketDownloaded, in.Lens)
	cur := digestDaily(in.EgressNanoUSD, in.CUR)
	params := dbx.Params{"b": in.Bucket, "d": in.Day, "l": in.LensRevision, "c": in.CURRevision, "lh": lens, "ch": cur, "rem": remainder}
	var oldLens, oldCUR int64
	var oldLH, oldCH string
	err = c.App.DB().NewQuery("SELECT lens_revision,cur_revision,lens_digest,cur_digest FROM drop_daily_exports WHERE bucket={:b} AND day={:d}").Bind(params).Row(&oldLens, &oldCUR, &oldLH, &oldCH)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if in.LensRevision == oldLens && lens != oldLH || in.CURRevision == oldCUR && cur != oldCH {
		return nil, Invalid("revision", "A provider revision was reused for different evidence.")
	}
	if in.LensRevision < oldLens || in.CURRevision < oldCUR {
		return nil, Invalid("revision", "A newer source revision has already been imported.")
	}
	changed := in.LensRevision != oldLens || in.CURRevision != oldCUR
	if changed {
		_, err = c.App.DB().NewQuery(`INSERT INTO drop_daily_exports VALUES({:b},{:d},{:l},{:c},{:lh},{:ch},{:rem}) ON CONFLICT(bucket,day) DO UPDATE SET lens_revision=excluded.lens_revision,cur_revision=excluded.cur_revision,lens_digest=excluded.lens_digest,cur_digest=excluded.cur_digest,unattributed_egress_nanousd=excluded.unattributed_egress_nanousd`).Bind(params).Execute()
		if err != nil {
			return nil, err
		}
		_, err = c.App.DB().NewQuery("DELETE FROM drop_daily_prefix_costs WHERE bucket={:b} AND day={:d}").Bind(params).Execute()
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			_, err = c.App.DB().NewQuery(`INSERT INTO drop_daily_prefix_costs VALUES({:b},{:d},{:p},{:u},{:down},{:s},{:a},{:reqb},{:e},{:l},{:c})`).Bind(dbx.Params{"b": in.Bucket, "d": in.Day, "p": row.Traffic.Prefix, "u": row.Traffic.Uploaded, "down": row.Traffic.Downloaded, "s": row.Cost.Storage, "a": row.Cost.Tier1, "reqb": row.Cost.Tier2, "e": row.Egress, "l": row.HasLens, "c": row.HasCUR}).Execute()
			if err != nil {
				return nil, err
			}
		}
	}
	result := map[string]any{"bucket": in.Bucket, "day": in.Day, "prefixes": len(rows), "changed": changed, "unattributed_egress_nanousd": remainder}
	c.Event(Event{Detail: result})
	return result, nil
}
