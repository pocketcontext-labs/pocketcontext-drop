package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003600_node_boot_id.js
	// Persists the Linux kernel boot_id reported by each node agent and the
	// timestamp of the last detected boot_id change so unexpected host reboots
	// open a sticky platform incident.
	core.AppMigrations.Register(func(app core.App) error {
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		nodes.Fields.Add(
			&core.TextField{Name: "boot_id", Max: 128},
			&core.DateField{Name: "last_boot_changed_at"},
		)
		return app.Save(nodes)
	}, noRollback("Restore the pre-upgrade backup to roll back node boot_id fields."), "1820003600_node_boot_id.js")
}
