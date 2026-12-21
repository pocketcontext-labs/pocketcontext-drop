package dropserver

import (
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("app.directory", appDirectory) }

func appDirectory(c *Ctx, in *dropapi.AppDirectoryInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	category := strings.TrimSpace(in.Category)
	status := strings.TrimSpace(in.Status)
	product := strings.TrimSpace(in.Product)
	node := strings.TrimSpace(in.Node)
	owner := strings.TrimSpace(in.Owner)
	search := strings.ToLower(strings.TrimSpace(in.Search))

	if len(in.Search) > 254 || len(product) > 64 || len(node) > 128 || len(owner) > 254 ||
		!slices.Contains([]string{"", "catalog", "custom"}, category) ||
		!slices.Contains([]string{"", "active", "suspended", "degraded", "running", "sleeping", "stopped", "unplaced", "archived", "incidents"}, status) {
		return nil, Invalid("filters", "Choose a supported app directory filter.")
	}

	orderBy := "created DESC, id DESC"
	switch strings.TrimSpace(in.Sort) {
	case "", "newest":
		orderBy = "created DESC, id DESC"
	case "oldest":
		orderBy = "created ASC, id ASC"
	case "name":
		orderBy = "lower(name) ASC, slug ASC"
	case "owner":
		orderBy = "lower(owner_email) ASC, created DESC, id DESC"
	case "size_desc":
		orderBy = "disk_mib DESC, memory_mib DESC, created DESC, id DESC"
	case "incidents_desc":
		orderBy = "open_incidents DESC, created DESC, id DESC"
	default:
		return nil, Invalid("sort", "Choose newest, oldest, name, owner, size_desc, or incidents_desc.")
	}

	const directoryCTE = `WITH active_incidents AS (
		SELECT app, COUNT(*) AS open_incidents
		FROM drop_incidents
		WHERE app != '' AND status IN ('open', 'acknowledged')
		GROUP BY app
	),
	directory AS (
		SELECT
			a.id,
			a.name,
			a.slug,
			a.owner,
			COALESCE(u.email, '') AS owner_email,
			COALESCE(u.suspended, 0) AS owner_suspended,
			a.developer_private,
			a.official_product AS product,
			a.official_version AS installed_version,
			a.desired_state,
			CASE
				WHEN a.archived = 1 THEN 'archived'
				WHEN a.admin_suspended = 1 AND COALESCE(nr.phase, '') IN ('', 'stopped') THEN 'stopped'
				WHEN COALESCE(p.node, '') = '' THEN 'unplaced'
				WHEN COALESCE(nr.phase, '') != '' THEN nr.phase
				WHEN a.current_release = '' THEN 'no_release'
				ELSE 'pending'
			END AS phase,
			COALESCE(p.node, '') AS node,
			COALESCE(n.name, '') AS node_name,
			a.vcpu,
			a.memory_mib,
			a.disk_mib,
			a.archived,
			a.admin_suspended,
			a.admin_suspended_reason,
			a.admin_suspended_at,
			a.admin_suspended_by,
			COALESCE(inc.open_incidents, 0) AS open_incidents,
			a.created
		FROM apps a
		LEFT JOIN users u ON u.id = a.owner
		LEFT JOIN placements p ON p.app = a.id
		LEFT JOIN nodes n ON n.id = p.node
		LEFT JOIN node_reports nr ON nr.app = a.id AND nr.node = p.node
		LEFT JOIN active_incidents inc ON inc.app = a.id
		WHERE a.deleting = 0
	)`

	var summary dropapi.AppDirectorySummary
	if err := c.App.DB().NewQuery(directoryCTE + `
		SELECT
			COALESCE(SUM(CASE WHEN archived = 0 THEN 1 ELSE 0 END), 0) AS total,
			COALESCE(SUM(CASE WHEN archived = 0 AND developer_private = 0 THEN 1 ELSE 0 END), 0) AS catalog,
			COALESCE(SUM(CASE WHEN archived = 0 AND developer_private = 1 THEN 1 ELSE 0 END), 0) AS custom,
			COALESCE(SUM(CASE WHEN archived = 0 AND admin_suspended = 1 THEN 1 ELSE 0 END), 0) AS suspended,
			COALESCE(SUM(CASE WHEN archived = 0 AND phase IN ('failed','unhealthy','staging_failed','secret_failed') THEN 1 ELSE 0 END), 0) AS degraded,
			COALESCE(SUM(CASE WHEN archived = 0 AND open_incidents > 0 THEN 1 ELSE 0 END), 0) AS with_incidents,
			COALESCE(SUM(CASE WHEN archived = 1 THEN 1 ELSE 0 END), 0) AS archived
		FROM directory`).One(&summary); err != nil {
		return nil, err
	}

	var products []string
	_ = c.App.DB().NewQuery(`SELECT DISTINCT official_product FROM apps WHERE deleting = 0 AND official_product != '' ORDER BY official_product ASC`).Column(&products)
	summary.Products = products

	var nodes []string
	_ = c.App.DB().NewQuery(`SELECT DISTINCT n.name FROM nodes n WHERE n.name != '' ORDER BY n.name ASC`).Column(&nodes)
	summary.Nodes = nodes

	where := []string{}
	params := dbx.Params{
		"limit":  limit,
		"offset": offset,
	}

	// Default view shows active (non-archived) fleet; status="archived" shows archived apps.
	if status == "archived" {
		where = append(where, "archived = 1")
	} else {
		where = append(where, "archived = 0")
	}

	switch category {
	case "catalog":
		where = append(where, "developer_private = 0")
	case "custom":
		where = append(where, "developer_private = 1")
	}

	switch status {
	case "", "archived":
		// handled above
	case "active":
		where = append(where, "admin_suspended = 0")
	case "suspended":
		where = append(where, "admin_suspended = 1")
	case "degraded":
		where = append(where, "phase IN ('failed','unhealthy','staging_failed','secret_failed')")
	case "running", "sleeping", "stopped", "unplaced":
		where = append(where, "phase = {:status}")
		params["status"] = status
	case "incidents":
		where = append(where, "open_incidents > 0")
	}

	if product != "" {
		where = append(where, "product = {:product}")
		params["product"] = product
	}
	if node != "" {
		if node == "unplaced" {
			where = append(where, "node = ''")
		} else {
			where = append(where, "(node = {:node} OR node_name = {:node})")
			params["node"] = node
		}
	}
	if owner != "" {
		where = append(where, "(owner = {:owner} OR lower(owner_email) = {:owner_lower})")
		params["owner"] = owner
		params["owner_lower"] = strings.ToLower(owner)
	}
	if search != "" {
		where = append(where, `(
			instr(lower(name), {:search}) > 0 OR
			instr(lower(slug), {:search}) > 0 OR
			instr(lower(id), {:search}) > 0 OR
			instr(lower(owner), {:search}) > 0 OR
			instr(lower(owner_email), {:search}) > 0 OR
			instr(lower(product), {:search}) > 0 OR
			instr(lower(node_name), {:search}) > 0
		)`)
		params["search"] = search
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := c.App.DB().NewQuery(directoryCTE + " SELECT COUNT(*) FROM directory" + whereClause).Bind(params).Row(&total); err != nil {
		return nil, err
	}

	rows := []dropapi.AppDirectoryRow{}
	if err := c.App.DB().NewQuery(directoryCTE + " SELECT * FROM directory" + whereClause + " ORDER BY " + orderBy + " LIMIT {:limit} OFFSET {:offset}").Bind(params).All(&rows); err != nil {
		return nil, err
	}

	return dropapi.AppDirectoryResult{
		Apps:    rows,
		Total:   total,
		Summary: summary,
	}, nil
}
