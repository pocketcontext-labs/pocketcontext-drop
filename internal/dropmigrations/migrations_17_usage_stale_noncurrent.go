package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// 1820004000_usage_stale_noncurrent adds stale_noncurrent_versions and
// stale_noncurrent_bytes to app_usage_daily so s3_version_bloat distinguishes
// noncurrent versions that survived past S3's NoncurrentDays lifecycle window
// from normal post-compaction delete waves still within the 7-day retention period.
func init() {
	core.AppMigrations.Register(func(app core.App) error {
		daily, err := app.FindCollectionByNameOrId("app_usage_daily")
		if err != nil {
			return err
		}
		daily.Fields.Add(
			&core.NumberField{Name: "stale_noncurrent_versions", Min: f64(0), OnlyInt: true},
			&core.NumberField{Name: "stale_noncurrent_bytes", Min: f64(0), OnlyInt: true},
		)
		return app.Save(daily)
	}, func(app core.App) error {
		daily, err := app.FindCollectionByNameOrId("app_usage_daily")
		if err != nil {
			return err
		}
		daily.Fields.RemoveByName("stale_noncurrent_versions")
		daily.Fields.RemoveByName("stale_noncurrent_bytes")
		return app.Save(daily)
	}, "1820004000_usage_stale_noncurrent.js")
}
