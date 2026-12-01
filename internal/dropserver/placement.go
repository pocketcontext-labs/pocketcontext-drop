package dropserver

import (
	"errors"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Each unit buys 256 MiB, 2 GiB of disk and one quarter of a core.
var resourceMultipliers = []int{1, 2, 3, 4, 5, 6, 7, 8}

func storageNeedsCredits(app core.App, owner string, m dropapi.AppManifest) (bool, error) {
	if !slices.Contains(m.Requires, "s3_replica") {
		return false, nil
	}
	wallet, err := balanceOf(app, owner)
	return wallet.Balance <= 0, err
}

func allowRequiredStorage(app core.App, owner string, m dropapi.AppManifest) error {
	needs, err := storageNeedsCredits(app, owner, m)
	if err != nil {
		return err
	}
	if needs {
		return Conflict("storage_credits_required", "This app requires platform S3. Buy credits to deploy it.")
	}
	return nil
}

func allowApprovedRelease(app core.App, owner, digest string) error {
	m, err := approvedManifest(app, digest)
	if err != nil {
		return err
	}
	return allowRequiredStorage(app, owner, m)
}

func noCapacityError() error {
	return Conflict("no_capacity", "There is no capacity for this deployment right now. Retry this app in a few minutes.")
}

// placementPools returns the nodes eligible for automatic placement: nodes
// whose pool field is shared or owner, ordered by name.
func placementPools(app core.App) (shared, owner []string, err error) {
	var rows []struct {
		Name string `db:"name"`
		Pool string `db:"pool"`
	}
	if err := app.DB().NewQuery("SELECT name, pool FROM nodes WHERE pool != '' ORDER BY name").All(&rows); err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if r.Pool == dropapi.PoolOwner {
			owner = append(owner, r.Name)
		} else if r.Pool == dropapi.PoolShared {
			shared = append(shared, r.Name)
		}
	}
	return shared, owner, nil
}

func placeApp(c *Ctx, a *core.Record) error {
	p, err := placementOf(c.App, a.Id)
	if err != nil {
		return err
	}
	shared, owner, err := placementPools(c.App)
	if err != nil {
		return err
	}
	names := shared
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
		if fractionalQuota(a) != 0 && versions["cpuQuarterQuota"] != true {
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
		return noCapacityError()
	}
	_, err = placementSet(c, &dropapi.PlacementSetInput{App: a.Id, Node: best.Id})
	return err
}

// Whole-core configurations can also run on older nodes.
func fractionalQuota(a *core.Record) int {
	units := a.GetInt("memory_mib") / 256
	if (a.GetString("beta_digest") != "" || a.GetBool("private_tiered")) && units%4 != 0 {
		return units
	}
	return 0
}

func manifestWorkspaceRuntime(m dropapi.AppManifest) (string, runtimeFeatures) {
	features := slices.Concat(m.Requires, m.Optional)
	runtime := runtimeFeatures{tieredDisk: true, storage: slices.Contains(features, "s3_replica"), signInEmail: slices.Contains(features, "sign_in_email"), ownerEmail: slices.Contains(features, "verified_owner_email")}
	kind := "ordinary"
	if runtime.storage || runtime.signInEmail || runtime.ownerEmail {
		kind = "crew"
	}
	return kind, runtime
}
