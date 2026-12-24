package dropserver

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func RecordTestIncident(app core.App, dedupKey, kind, severity, origin, owner, summary string) {
	recordIncident(app, incidentInput{
		DedupKey: dedupKey,
		Kind:     kind,
		Severity: severity,
		Origin:   origin,
		Owner:    owner,
		Summary:  summary,
	})
}

func ResolveTestIncidentByKey(app core.App, dedupKey, by string) {
	resolveIncidentByKey(app, dedupKey, by)
}
