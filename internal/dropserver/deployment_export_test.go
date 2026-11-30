package dropserver

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// BumpDeploymentForTest exposes bumpDeployment for external dropserver tests.
func BumpDeploymentForTest(tx core.App, app *core.Record) error {
	return bumpDeployment(tx, app)
}
