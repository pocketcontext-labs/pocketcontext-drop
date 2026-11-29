package dropserver

import (
	"sort"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// allocateOfflineGrants divides uncommitted account funds in microcredits.
// The caller supplies the complete set of eligible apps across all nodes.
func allocateOfflineGrants(available int64, placements map[string]int) map[string][2]int64 {
	if available < 0 || available > dropapi.MaxGrantMicrocredits || len(placements) == 0 {
		return nil
	}
	var total int64
	for app, multiplier := range placements {
		if app == "" || multiplier < 1 || multiplier > 16 {
			return nil
		}
		total += int64(multiplier)
	}

	type remainder struct {
		app   string
		value int64
	}
	grants := make(map[string][2]int64, len(placements))
	compute := available / 2
	for category, pool := range [2]int64{compute, available - compute} {
		left := pool
		order := make([]remainder, 0, len(placements))
		for app, weight := range placements {
			numerator := pool * int64(weight)
			share := grants[app]
			share[category] = numerator / total
			grants[app] = share
			left -= share[category]
			order = append(order, remainder{app, numerator % total})
		}
		sort.Slice(order, func(i, j int) bool {
			if order[i].value == order[j].value {
				return order[i].app < order[j].app
			}
			return order[i].value > order[j].value
		})
		for _, extra := range order[:left] {
			share := grants[extra.app]
			share[category]++
			grants[extra.app] = share
		}
	}
	return grants
}
