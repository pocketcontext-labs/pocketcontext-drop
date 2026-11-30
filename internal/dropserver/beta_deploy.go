package dropserver

import (
	"errors"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Each unit buys 256 MiB, 2 GiB of disk and one quarter of a core.
var crewBetaSizes = []int{1, 2, 3, 4, 5, 6, 7, 8}

func suggestedCrewSize(m dropapi.BetaManifest) int {
	for _, size := range crewBetaSizes {
		if size >= m.Minimum.CPUQuarters && size*256 >= m.Minimum.MemoryMiB && size*2048 >= m.Minimum.DiskMiB {
			return size
		}
	}
	return crewBetaSizes[len(crewBetaSizes)-1]
}

func storageNeedsCredits(app core.App, owner string, m dropapi.BetaManifest) (bool, error) {
	if !slices.Contains(m.Requires, "s3_replica") {
		return false, nil
	}
	wallet, err := balanceOf(app, owner)
	return wallet.Balance <= 0, err
}

func allowRequiredStorage(app core.App, owner string, m dropapi.BetaManifest) error {
	needs, err := storageNeedsCredits(app, owner, m)
	if err != nil {
		return err
	}
	if needs {
		return Conflict("storage_credits_required", "This app requires platform S3. Buy credits to deploy it.")
	}
	return nil
}

func allowBetaRelease(app core.App, owner, digest string) error {
	m, err := betaRelease(app, digest)
	if err != nil {
		return err
	}
	return allowRequiredStorage(app, owner, m)
}

func betaCapacityError() error {
	return Conflict("beta_no_capacity", "There is no capacity for this deployment right now. Retry this app in a few minutes.")
}

// placementPools are the nodes Drop Beta may place new apps on: the nodes
// whose pool field is beta or owner, by name, after the deprecated
// DROP_BETA_NODES and DROP_BETA_OWNER_NODES lists. A node keeps its first
// pool when it appears in both places.
func placementPools(app core.App) (beta, owner []string, err error) {
	services := servicesOf(app)
	seen := map[string]bool{}
	add := func(list *[]string, names ...string) {
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				*list = append(*list, name)
			}
		}
	}
	add(&beta, services.BetaNodes...)
	add(&owner, services.BetaOwnerNodes...)
	var rows []struct {
		Name string `db:"name"`
		Pool string `db:"pool"`
	}
	if err := app.DB().NewQuery("SELECT name, pool FROM nodes WHERE pool != '' ORDER BY name").All(&rows); err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if r.Pool == dropapi.PoolOwner {
			add(&owner, r.Name)
		} else {
			add(&beta, r.Name)
		}
	}
	return beta, owner, nil
}

func betaPlacement(c *Ctx, a *core.Record) error {
	p, err := placementOf(c.App, a.Id)
	if err != nil {
		return err
	}
	beta, owner, err := placementPools(c.App)
	if err != nil {
		return err
	}
	names := beta
	if c.Owner && c.Auth.Id == a.GetString("owner") {
		names = slices.Concat(owner, names)
	}
	state := agentStateOf(c.App)
	now := state.clock()
	var best *core.Record
	bestHeadroom, bestUnreserved := -1, -1
	for _, name := range names {
		node, err := c.findNode(name)
		if err != nil {
			continue
		}
		// A retry must keep any existing volume on its original node.
		if p != nil && p.GetString("node") != node.Id {
			continue
		}
		versions := jsonMap(node, "versions")
		if a.GetBool("developer_private") && versions[dropapi.CustomPublicIngress] != true {
			continue
		}
		if betaFractionalQuota(a) != 0 && versions["cpuQuarterQuota"] != true {
			continue
		}
		cpu, mem := allocatable(node)
		if node.GetString("host_state") != "ready" || node.GetString("state") != dropapi.NodeActive || !online(state, node, now) || cpu < 1 || mem < 1 {
			continue
		}
		unreserved, err := nodeMemoryRoom(c.App, node, a)
		if err != nil {
			var conflict *dropapi.Error
			if errors.As(err, &conflict) && conflict.Code == dropapi.CodeNodeTooSmall {
				continue
			}
			return err
		}
		if p != nil {
			return nil
		}
		peak, known, err := nodeMemoryPeak(c.App, node.Id, now)
		if err != nil {
			return err
		}
		headroom := unreserved
		_, guestCapacity := nodeResources(node, "capacity")
		if known && guestCapacity >= 0 {
			headroom = guestCapacity - peak - a.GetInt("memory_mib")
		}
		if headroom < 0 {
			continue
		}
		// More unreserved RAM breaks peak ties, including multiple placements
		// between reports. Equal nodes retain their configured preference.
		if best == nil || headroom > bestHeadroom || (headroom == bestHeadroom && unreserved > bestUnreserved) {
			best, bestHeadroom, bestUnreserved = node, headroom, unreserved
		}
	}
	if best == nil {
		return betaCapacityError()
	}
	_, err = placementSet(c, &dropapi.PlacementSetInput{App: a.Id, Node: best.Id})
	return err
}

// Whole-core configurations can also run on older nodes.
func betaFractionalQuota(a *core.Record) int {
	units := a.GetInt("memory_mib") / 256
	if (a.GetString("beta_digest") != "" || a.GetBool("private_tiered")) && units%4 != 0 {
		return units
	}
	return 0
}

func manifestWorkspaceRuntime(m dropapi.BetaManifest) (string, runtimeFeatures) {
	features := slices.Concat(m.Requires, m.Optional)
	runtime := runtimeFeatures{tieredDisk: true, storage: slices.Contains(features, "s3_replica"), signInEmail: slices.Contains(features, "sign_in_email"), ownerEmail: slices.Contains(features, "verified_owner_email")}
	kind := "ordinary"
	if runtime.storage || runtime.signInEmail || runtime.ownerEmail {
		kind = "crew"
	}
	return kind, runtime
}
