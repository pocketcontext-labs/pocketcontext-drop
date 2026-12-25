package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003900_builder_role.js
	// Renames the "developer" account and invitation role to "builder" across
	// PocketBase schemas, existing records, and the credit-account trigger.
	core.AppMigrations.Register(func(app core.App) error {
		for _, name := range []string{"users", "invites"} {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			field, ok := c.Fields.GetByName("role").(*core.SelectField)
			if !ok || field == nil {
				continue
			}
			field.Values = []string{"user", "builder", "admin"}
			if err := app.Save(c); err != nil {
				return err
			}
		}
		return execAll(app,
			"UPDATE users SET role = 'builder' WHERE role = 'developer'",
			"UPDATE invites SET role = 'builder' WHERE role = 'developer'",
			"DROP TRIGGER IF EXISTS drop_credit_create",
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
				WHEN NEW.role IN ('user','builder') OR NEW.email='account@drop.invalid' BEGIN
					INSERT INTO drop_credit_accounts(owner, unfunded_app_limit, funded_app_limit)
						SELECT NEW.id, default_unfunded_app_limit, default_funded_app_limit
						FROM drop_credit_settings WHERE id=1;
					INSERT INTO drop_credit_ledger(owner,kind,delta,source)
						SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
				END`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back the builder role migration."), "1820003900_builder_role.js")
}
