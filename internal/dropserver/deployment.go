package dropserver

import (
	"bytes"
	"encoding/json"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Deployments. nibrunner acts on an instance only when its deploymentId
// changes (plan finding 7): a changed configuration under the same id does
// nothing. So every change to what Drop renders into the instance gives the
// app a new deployment number, deployment_seq, and with it a new deploymentId
// <nib_app_id>-dep-<n>:
//
//   - app.set, when one of instanceFields changes value;
//   - secret.set and secret.delete, always (a new version or a removed name
//     changes the instance environment);
//   - release.deploy, and an upload link with activate, when the current
//     release changes (setCurrentRelease).
//
// Not bumped: the name (not rendered), app.start and app.stop (only the
// desired state, which nibrunner applies to the current deployment), the disk
// (the volume, not the instance; fixed once placed), archive and restore (the
// instance leaves or returns unchanged). The node's desired_seq (M7) is a
// separate counter: it goes up on every change that alters a node's rendered
// document, including these. A number a node reports above the app's own
// (lost with a restored database) raises the app's floor, and the next number
// goes above it (resume.go), so a deploymentId never names two contents.

// instanceFields are the apps fields rendered into nibrunner's instance.
// start_state stands for running versus on-request (the activation block).
var instanceFields = []string{
	"start_state", "idle_timeout_ms", "vcpu", "memory_mib", "http_port", "hook_port",
	"executable_name", "args", "env", "health_kind", "health_path", "sign_in_email_enabled", "crew_enrollment",
	"replica_sync_seconds",
}

// instanceConfigChanged reports whether a loaded app record's instance
// configuration differs from the stored one.
func instanceConfigChanged(app *core.Record) bool {
	original := app.Original()
	for _, field := range instanceFields {
		if !bytes.Equal(normalizedValue(original.Get(field)), normalizedValue(app.Get(field))) {
			return true
		}
	}
	return false
}

// normalizedValue encodes a field value so that equal configurations compare
// equal: JSON is re-encoded (sorted keys, no spacing) and an empty or null
// list or object is the same as none.
func normalizedValue(v any) []byte {
	raw, ok := v.(types.JSONRaw)
	if !ok {
		raw, _ = json.Marshal(v)
	}
	var decoded any
	if len(raw) == 0 || json.Unmarshal(raw, &decoded) != nil {
		return nil
	}
	switch x := decoded.(type) {
	case nil:
		return nil
	case []any:
		if len(x) == 0 {
			return nil
		}
	case map[string]any:
		if len(x) == 0 {
			return nil
		}
	}
	out, _ := json.Marshal(decoded)
	return out
}

// bumpDeployment gives an app the next deployment number (saved with the
// record by the caller). The number goes above both the stored one and the
// app's deployment floor: the highest number a node reported holding that
// the database did not know (drop_deployment_floors, resume.go). After a
// restore from the replica a node may run a deployment the restored
// database lost; its number is never issued again for other content.
func bumpDeployment(tx core.App, app *core.Record) error {
	seq := max(app.GetInt("deployment_seq"), deploymentFloor(tx, app.Id))
	if seq >= appspec.MaxDeploymentSeq {
		return Conflict(dropapi.CodeDeploymentLimit, "This app has used every deployment number. Create a new app.")
	}
	app.Set("deployment_seq", seq+1)
	agentStateOf(tx).resumeBumped(app.Id)
	return nil
}

// deploymentID is an app record's current deployment id.
func deploymentID(app *core.Record) string {
	return appspec.DeploymentID(app.GetString("nib_app_id"), app.GetInt("deployment_seq"))
}
