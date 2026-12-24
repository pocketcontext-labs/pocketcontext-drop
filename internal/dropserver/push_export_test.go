package dropserver

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// TriggerTestIncidentForPush invokes recordIncident from external dropserver_test tests.
func TriggerTestIncidentForPush(app core.App, dedupKey, kind, severity, summary string) {
	recordIncident(app, incidentInput{
		DedupKey: dedupKey,
		Kind:     kind,
		Severity: severity,
		Summary:  summary,
	})
}

// TriggerTestCustomIncidentForPush invokes a custom-app incident owned by ownerID.
func TriggerTestCustomIncidentForPush(app core.App, ownerID, appID, appSlug, dedupKey, kind, severity, summary string) {
	recordIncident(app, incidentInput{
		DedupKey: dedupKey,
		Origin:   dropapi.IncidentOriginCustom,
		Owner:    ownerID,
		App:      appID,
		AppSlug:  appSlug,
		NodeName: "secret-node-internal-99",
		Kind:     kind,
		Severity: severity,
		Summary:  summary,
	})
}
