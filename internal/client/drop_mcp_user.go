package client

import "net/http"

const userWriteDescription = "catalog.install takes {product, name}. Drop selects the release and resources. app.delete takes {app, confirm_slug}. Obtain explicit confirmation and the exact slug from the person before permanently deleting the app. Use its immutable ID for app. Reuse idempotency_key when retrying the same request."

var userBackupWrites = []string{"backup.configure", "backup.create", "backup.restore", "schedule.create", "schedule.update", "schedule.delete", "schedule.run"}

func userCanRead(what string) bool {
	switch what {
	case "me", "apps", "app", "status", "backups", "schedules", "catalog":
		return true
	default:
		return false
	}
}

func mcpUserForbidden() *toolError {
	return &toolError{Status: http.StatusForbidden, Code: "forbidden", Message: "This operation is unavailable for your account role."}
}

func userFields(value any, fields ...string) map[string]any {
	record, _ := value.(map[string]any)
	out := make(map[string]any, len(fields))
	for _, field := range fields {
		if value, ok := record[field]; ok {
			out[field] = value
		}
	}
	return out
}

func userReadResult(what string, result any) any {
	appFields := []string{"id", "name", "slug", "product", "hostname"}
	switch what {
	case "app":
		return map[string]any{"app": userFields(dig(result, "app"), appFields...)}
	case "apps":
		apps, _ := dig(result, "apps").([]any)
		visible := make([]map[string]any, 0, len(apps))
		for _, app := range apps {
			visible = append(visible, userFields(app, appFields...))
		}
		return map[string]any{"apps": visible, "has_more": dig(result, "has_more")}
	case "catalog":
		releases, _ := dig(result, "releases").([]any)
		products := make([]string, 0, len(releases))
		for _, release := range releases {
			if product, ok := dig(release, "product").(string); ok {
				products = append(products, product)
			}
		}
		return map[string]any{"products": products}
	case "status":
		return userFields(result, "app", "phase", "hostname", "url_ready")
	default:
		return redactSecrets(result)
	}
}
