package dropserver

import (
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// SetProbeWaitForTest shortens how long a request waits for a node's probe
// answer and returns a function restoring it.
func SetProbeWaitForTest(d time.Duration) func() {
	old := probeWait
	probeWait = d
	return func() { probeWait = old }
}

// ClearProbeJobsForTest runs the serve-start cleanup of probe jobs.
func ClearProbeJobsForTest(app core.App) ([]string, error) { return clearProbeJobs(app) }
