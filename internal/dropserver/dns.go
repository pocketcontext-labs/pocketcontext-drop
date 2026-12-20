package dropserver

import (
	"context"
	"sort"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Per-app DNS (Services.DNS): every placed, not archived app whose node
// reports a tunnel gets a proxied CNAME from its hostname to that tunnel, so
// any node can serve any app. Apps on a node without a tunnel get no record
// (a zone wildcard, if any, still serves them). Records whose app left, was
// archived or moved to a node without a tunnel are deleted. Only records with
// the dnsx.Managed comment are touched, and only names under the app domain.

const dnsInterval = 30 * time.Second

const dnsNudgeKey = "dropDNSNudge"

// nudgeDNS asks the sync loop to run now. It never blocks: a pending nudge
// already covers this change.
func nudgeDNS(app core.App) {
	if ch, ok := app.Store().Get(dnsNudgeKey).(chan struct{}); ok {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// desiredDNS maps each hostname that should have a record to its CNAME target.
func desiredDNS(app core.App) (map[string]string, error) {
	domain := servicesOf(app).AppDomain
	out := map[string]string{}
	if !ValidAppDomain(domain) {
		return out, nil
	}
	var rows []struct {
		TunnelID     string `db:"tunnel_id"`
		Slug         string `db:"slug"`
		CustomDomain string `db:"custom_domain"`
	}
	err := app.DB().NewQuery(`SELECT n.tunnel_id, a.slug, '' AS custom_domain
		FROM placements p
		JOIN nodes n ON n.id = p.node
		JOIN apps a ON a.id = p.app
		WHERE n.state != {:disabled} AND a.archived = 0`).
		Bind(dbx.Params{"disabled": dropapi.NodeDisabled}).All(&rows)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !dropapi.TunnelIDPattern.MatchString(row.TunnelID) || row.Slug == "" {
			continue
		}
		host := row.Slug + "." + domain
		if !isAppDomainChild(host, domain) {
			continue
		}
		out[host] = dnsx.Target(row.TunnelID)
	}
	return out, nil
}

func isAppDomainChild(name, domain string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	return name != "" && domain != "" &&
		strings.HasSuffix(name, "."+domain) &&
		strings.Count(name, ".") == strings.Count(domain, ".")+1
}

// syncDNS brings the zone's managed records under AppDomain to the desired set
// once. Nothing is deleted unless AppDomain is valid and both the database and
// the zone were read completely. Records outside AppDomain are never touched.
func syncDNS(ctx context.Context, app core.App, zone dnsx.Provider) error {
	domain := servicesOf(app).AppDomain
	if !ValidAppDomain(domain) {
		return nil
	}
	want, err := desiredDNS(app)
	if err != nil {
		return err
	}
	// The zone never shows a placement the replica does not hold.
	if err := awaitReplica(ctx, app, "dns sync"); err != nil {
		return err
	}
	have, err := zone.Managed(ctx)
	if err != nil {
		return err
	}
	byName := map[string]dnsx.Record{}
	for _, r := range have {
		name := strings.ToLower(strings.TrimSuffix(r.Name, "."))
		if !isAppDomainChild(name, domain) {
			continue
		}
		if _, dup := byName[name]; dup || want[name] == "" {
			if err := zone.Delete(ctx, r.ID); err != nil {
				return err
			}
			app.Logger().Info("Drop removed an app DNS record", "hostname", name)
			continue
		}
		byName[name] = r
	}
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	sort.Strings(names)
	var firstErr error
	for _, name := range names {
		target := want[name]
		if r, ok := byName[name]; ok {
			if r.Content != target {
				if err := zone.Update(ctx, r.ID, target); err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					app.Logger().Info("Drop moved an app DNS record", "hostname", name, "target", target)
				}
			}
			continue
		}
		taken, err := zone.Taken(ctx, name)
		if err != nil {
			return err
		}
		if taken {
			app.Logger().Warn("Drop left an app hostname alone: it has a DNS record Drop does not manage", "hostname", name)
			recordIncident(app, incidentInput{
				DedupKey: "dns_record_conflict:" + name,
				Kind:     "dns_record_conflict",
				Severity: dropapi.IncidentSeverityWarning,
				Summary:  "DNS sync skipped unmanaged record for " + name,
				Detail:   map[string]any{"hostname": name},
			})
			continue
		}
		if err := zone.Create(ctx, name, target); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			app.Logger().Info("Drop added an app DNS record", "hostname", name, "target", target)
		}
	}
	return firstErr
}

// runDNSSync keeps the zone in step. The zone is looked up on every pass,
// because a dns platform credential can be set or removed while serving
// (currentDNS); without one, and without DROP_DNS_*, a pass does nothing.
func runDNSSync(ctx context.Context, app core.App) {
	nudge := make(chan struct{}, 1)
	app.Store().Set(dnsNudgeKey, nudge)
	defer app.Store().Remove(dnsNudgeKey)
	ticker := time.NewTicker(dnsInterval)
	defer ticker.Stop()
	for {
		if zone := currentDNS(app); zone != nil {
			err := syncDNS(ctx, app, zone)
			if err != nil && ctx.Err() == nil {
				app.Logger().Error("Drop app DNS sync failed", "error", err.Error())
				reportWorkerOutcome(app, "dns_sync_failed", "dns_sync_failed",
					"Cloudflare app DNS sync failed repeatedly", 3, 10, err, nil)
			} else if err == nil {
				reportWorkerOutcome(app, "dns_sync_failed", "dns_sync_failed", "", 3, 10, nil, nil)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-nudge:
		}
	}
}
