package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// 1820003400_usage_asset_objects adds asset_objects and asset_bytes to
// app_usage_daily so immutable <app>/files/ blobs remain billed in total
// objects/current_bytes while being excluded from Litestream compaction growth
// anomaly detection.
func init() {
	core.AppMigrations.Register(func(app core.App) error {
		daily, err := app.FindCollectionByNameOrId("app_usage_daily")
		if err != nil {
			return err
		}
		daily.Fields.Add(
			&core.NumberField{Name: "asset_objects", Min: f64(0), OnlyInt: true},
			&core.NumberField{Name: "asset_bytes", Min: f64(0), OnlyInt: true},
		)
		return app.Save(daily)
	}, func(app core.App) error {
		daily, err := app.FindCollectionByNameOrId("app_usage_daily")
		if err != nil {
			return err
		}
		daily.Fields.RemoveByName("asset_objects")
		daily.Fields.RemoveByName("asset_bytes")
		return app.Save(daily)
	}, "1820003400_usage_asset_objects.js")
}
