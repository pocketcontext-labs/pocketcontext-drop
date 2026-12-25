package dropserver

import (
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func RecordReplicaSyncForTest(app core.App, took time.Duration, err error) {
	recordReplicaSync(app, took, err)
}
