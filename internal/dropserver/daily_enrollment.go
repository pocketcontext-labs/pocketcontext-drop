package dropserver

import (
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("usage.enroll_daily", enrollDailyExports) }
func enrollDailyExports(c *Ctx, in *dropapi.UsageEnrollDaily) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	if _, err = time.Parse(time.DateOnly, in.FirstDay); err != nil || in.FirstDay <= time.Now().UTC().Format(time.DateOnly) {
		return nil, Invalid("first_day", "Enrollment must begin on a future UTC day.")
	}
	p := dbx.Params{"app": app.Id, "owner": app.GetString("owner"), "day": in.FirstDay}
	var pending int
	err = c.App.DB().NewQuery("SELECT count(*) FROM drop_storage_reservations WHERE app={:app} AND state IN ('pending','observed')").Bind(p).Row(&pending)
	if err != nil {
		return nil, err
	}
	if pending != 0 {
		return nil, Invalid("app", "Unreconciled legacy requests remain.")
	}
	if _, err = c.App.DB().NewQuery("INSERT OR IGNORE INTO drop_export_enrollment VALUES({:app},{:owner},{:day})").Bind(p).Execute(); err != nil {
		return nil, err
	}
	var matches int
	if err = c.App.DB().NewQuery("SELECT count(*) FROM drop_export_enrollment WHERE app={:app} AND owner={:owner} AND first_day={:day}").Bind(p).Row(&matches); err != nil {
		return nil, err
	}
	if matches != 1 {
		return nil, Invalid("first_day", "An immutable enrollment already exists with different terms.")
	}
	c.Event(Event{App: app.Id, Detail: map[string]any{"first_day": in.FirstDay}})
	return map[string]any{"first_day": in.FirstDay}, nil
}

// dailyExportOwner is the frozen owner for an export-enrolled app and UTC day.
// A blank owner means the legacy collector remains responsible.
func dailyExportOwner(tx core.App, app, day string) (string, error) {
	var owner string
	err := tx.DB().NewQuery("SELECT owner FROM drop_export_enrollment WHERE app={:app} AND first_day<={:day}").Bind(dbx.Params{"app": app, "day": day}).Row(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

// markLegacyUsageDay records an actual legacy debit source in the same transaction.
func markLegacyUsageDay(tx core.App, app, day string) error {
	_, err := tx.DB().NewQuery("INSERT OR IGNORE INTO drop_export_legacy_days VALUES({:app},{:day})").Bind(dbx.Params{"app": app, "day": day}).Execute()
	return err
}
