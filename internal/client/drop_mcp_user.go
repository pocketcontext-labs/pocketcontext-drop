package client

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const userWriteDescription = "catalog.install takes {product, name}. Drop selects the release and resources. app.rename takes {app, name} to change an app's display title (its slug, hostname and deployment stay unchanged). app.upgrade takes {app} to upgrade a catalog app forward to the current release. app.delete takes {app, confirm_slug}. Obtain explicit confirmation and the exact slug from the person before permanently deleting the app. Use its immutable ID for app. For backup.download_link {backup}, download the archive out-of-band with curl (using the returned example command) and verify its sha256 locally—never paste archive bytes or contents into chat. Reuse idempotency_key when retrying the same request."

var userBackupWrites = []string{
	"backup.configure",
	"backup.create",
	"backup.restore",
	"backup.job_cancel",
	"backup.delete",
	"backup.import_begin",
	"backup.import_apply",
	"backup.download_link",
}

var userScheduleWrites = []string{
	"schedule.create",
	"schedule.update",
	"schedule.delete",
	"schedule.run",
}

var userInboxWrites = []string{
	"inbox.sync",
	"inbox.act",
}

var userCustomDomainWrites = []string{
	"custom_domain.set",
	"custom_domain.check",
	"custom_domain.delete",
}

var userSupportWrites = []string{
	"support.create",
	"support.reply",
	"support.update",
}

var userPushWrites = []string{
	"push.subscribe",
	"push.unsubscribe",
	"push.test",
}

func userCanRead(what string) bool {
	switch what {
	case "me", "apps", "app", "status", "deletions", "backups", "custom_domain", "schedules", "inbox", "credits", "catalog", "support_tickets", "support_ticket", "support_diagnostics", "push":
		return true
	default:
		return false
	}
}

func mcpUserForbidden() *toolError {
	return &toolError{Status: http.StatusForbidden, Code: "forbidden", Message: "This operation is unavailable for your account role."}
}

// userInputFields filters out builder-only sizing parameters (multiplier) from
// MCP op signatures presented to standard user accounts.
func userInputFields(fields []inputField) []inputField {
	out := make([]inputField, 0, len(fields))
	for _, f := range fields {
		if f.name == "multiplier" {
			continue
		}
		out = append(out, f)
	}
	return out
}

func userWriteTable(names []string) string {
	lines := make([]string, 0, len(names))
	for _, name := range names {
		spec, _ := dropapi.Lookup(name)
		sig := inputSignature(userInputFields(inputFields(reflect.TypeOf(spec.Input))))
		lines = append(lines, fmt.Sprintf("- %s %s: %s", spec.Name, sig, spec.Summary))
	}
	return strings.Join(lines, "\n")
}

// decodeUserWriteInput enforces the reduced user-role input surface on MCP
// writes where Drop chooses release and sizing automatically.
func decodeUserWriteInput(op string, input []byte) error {
	switch op {
	case "catalog.install":
		var v struct {
			Product string `json:"product"`
			Name    string `json:"name"`
		}
		return decodeArguments(input, &v, "{product, name}")
	case "backup.restore":
		var v struct {
			Backup    string `json:"backup"`
			SameApp   string `json:"same_app,omitempty"`
			TargetApp string `json:"target_app,omitempty"`
			NewName   string `json:"new_name,omitempty"`
		}
		return decodeArguments(input, &v, "{backup, same_app?, target_app?, new_name?}")
	case "backup.import_begin":
		var v struct {
			Product   string `json:"product,omitempty"`
			TargetApp string `json:"target_app,omitempty"`
			Name      string `json:"name,omitempty"`
			Bytes     int64  `json:"bytes"`
			SHA256    string `json:"sha256,omitempty"`
		}
		return decodeArguments(input, &v, "{product?, target_app?, name?, bytes, sha256?}")
	case "backup.import_apply":
		var v struct {
			Backup    string `json:"backup"`
			SameApp   string `json:"same_app,omitempty"`
			TargetApp string `json:"target_app,omitempty"`
			NewName   string `json:"new_name,omitempty"`
		}
		return decodeArguments(input, &v, "{backup, same_app?, target_app?, new_name?}")
	case "backup.download_link":
		var v struct {
			Backup string `json:"backup"`
		}
		return decodeArguments(input, &v, "{backup}")
	default:
		return nil
	}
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
	appFields := []string{"id", "name", "slug", "product", "hostname", "custom_domain", "action_inbox_supported", "inbox_open_count"}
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
		apps := make([]map[string]any, 0, len(releases))
		seen := make(map[string]bool, len(releases))
		for _, release := range releases {
			product, ok := dig(release, "product").(string)
			if !ok || product == "" {
				continue
			}
			products = append(products, product)
			if seen[product] {
				continue
			}
			seen[product] = true
			entry := map[string]any{"product": product}
			for _, field := range []string{"display_name", "category", "tagline", "docs_url"} {
				if v, ok := dig(release, field).(string); ok && v != "" {
					entry[field] = v
				}
			}
			apps = append(apps, entry)
		}
		return map[string]any{"products": products, "apps": apps}
	case "backups":
		clean, ok := redactSecrets(result).(map[string]any)
		if !ok {
			return redactSecrets(result)
		}
		if apps, ok := clean["eligible_apps"].([]any); ok {
			filtered := make([]map[string]any, 0, len(apps))
			for _, app := range apps {
				filtered = append(filtered, userFields(app, "id", "name", "slug", "product"))
			}
			clean["eligible_apps"] = filtered
		}
		if prods, ok := clean["import_products"].([]any); ok {
			filtered := make([]map[string]any, 0, len(prods))
			for _, prod := range prods {
				filtered = append(filtered, userFields(prod, "product"))
			}
			clean["import_products"] = filtered
		}
		return clean
	case "status":
		return userFields(result, "app", "phase", "hostname", "url_ready")
	default:
		return redactSecrets(result)
	}
}
