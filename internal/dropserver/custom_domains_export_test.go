package dropserver

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func MaintainCustomDomainsForTest(ctx context.Context, app core.App, at time.Time) error {
	return maintainCustomDomains(ctx, app, at)
}

func SetClockForTest(app core.App, fn func() time.Time) {
	agentStateOf(app).now = fn
}

func FindCustomDomainCloudflareIDForTest(app core.App, appID string) string {
	row, err := findCustomDomainRow(app, appID)
	if err != nil || row == nil {
		return ""
	}
	return row.CloudflareID
}

func ServicesOfForTest(app core.App) Services {
	return servicesOf(app)
}
