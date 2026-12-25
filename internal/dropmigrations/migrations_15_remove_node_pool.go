package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003800_remove_node_pool.js
	// Removes the legacy placement pool field from nodes; every active, online,
	// ready node is eligible for automatic placement and evacuation.
	core.AppMigrations.Register(func(app core.App) error {
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		if nodes.Fields.GetByName("pool") == nil {
			return nil
		}
		nodes.Fields.RemoveByName("pool")
		return app.Save(nodes)
	}, noRollback("Restore the pre-upgrade backup to roll back node pool removal."), "1820003800_remove_node_pool.js")
}
