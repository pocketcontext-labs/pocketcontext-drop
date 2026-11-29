package dropserver

import (
	"os"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Provider-funded grants require an explicit cutover and a matching enrollment.
// Once the first grant of a day is sponsored the entire app-day stays free.
func platformFundsGrant(tx core.App, id, owner string, start time.Time) (bool, error) {
	cutover, err := time.Parse(time.DateOnly, os.Getenv("DROP_USAGE_EXPORT_START_DAY"))
	if err != nil || start.Before(cutover) {
		return true, nil
	}
	var sponsored bool
	err = tx.DB().NewQuery(`SELECT NOT EXISTS(SELECT 1 FROM drop_export_enrollment WHERE app={:a} AND owner={:o} AND first_day<={:d})
 OR EXISTS(SELECT 1 FROM drop_offline_grants WHERE app={:a} AND owner={:o} AND starts={:start} AND platform_funded=1)`).Bind(dbx.Params{"a": id, "o": owner, "d": start.Format(time.DateOnly), "start": start.Unix()}).Row(&sponsored)
	return sponsored, err
}

// Discharge only terminal sponsored grants whose entire prepaid horizon elapsed.
// No debit is written. The immutable grant records the app-day and its sponsor.
func releasePlatformHolds(app core.App, now time.Time) error {
	const due = `platform_funded=1 AND closed=1 AND settled=0 AND ends<={:now} AND ends+86400*json_extract(body,'$.retentionDays')<={:now}`
	p := dbx.Params{"now": now.Unix()}
	var owners []string
	if err := app.DB().NewQuery("SELECT DISTINCT owner FROM drop_offline_grants WHERE " + due).Bind(p).Column(&owners); err != nil {
		return err
	}
	for _, owner := range owners {
		p["owner"] = owner
		if err := app.RunInTransaction(func(tx core.App) error {
			before, err := balanceOf(tx, owner)
			if err != nil {
				return err
			}
			result, err := tx.DB().NewQuery("UPDATE drop_offline_grants SET settled=1 WHERE owner={:owner} AND " + due).Bind(p).Execute()
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil || count == 0 {
				return err
			}
			return settleWalletChange(tx, owner, before)
		}); err != nil {
			return err
		}
	}
	return nil
}
