// Package dropmigrations registers Drop's schema migrations natively in Go.
// Historical migrations keep their original .js filenames in core.AppMigrations
// so existing databases match _migrations without rewriting history.
package dropmigrations

import (
	"errors"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func f64(v float64) *float64 { return &v }

func execAll(app core.App, statements ...string) error {
	for _, stmt := range statements {
		if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func noRollback(msg string) func(core.App) error {
	return func(core.App) error { return errors.New(msg) }
}

func deleteCollection(name string) func(core.App) error {
	return func(app core.App) error {
		c, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			return err
		}
		return app.Delete(c)
	}
}

func restrictRules(app core.App, name, condition string) error {
	c, err := app.FindCollectionByNameOrId(name)
	if err != nil {
		return err
	}
	listRule := ""
	if c.ListRule != nil {
		listRule = *c.ListRule
	}
	viewRule := ""
	if c.ViewRule != nil {
		viewRule = *c.ViewRule
	}
	c.ListRule = types.Pointer("(" + listRule + ") && (" + condition + ")")
	c.ViewRule = types.Pointer("(" + viewRule + ") && (" + condition + ")")
	return app.Save(c)
}
