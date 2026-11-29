package dropserver

import (
	"reflect"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestAllocateOfflineGrantsAcrossAccount(t *testing.T) {
	placements := map[string]int{"small-a": 1, "small-b": 1, "large": 4}
	want := map[string][2]int64{"small-a": {416667, 416667}, "small-b": {416666, 416666}, "large": {1666667, 1666667}}
	if got := allocateOfflineGrants(5_000_000, placements); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, available := range []int64{0, 1, 2, 3, 7, 10, dropapi.MaxGrantMicrocredits} {
		var totals [2]int64
		grants := allocateOfflineGrants(available, placements)
		for app, share := range grants {
			for category, amount := range share {
				pool := available / 2
				if category == 1 {
					pool = available - pool
				}
				lower := pool * int64(placements[app]) / 6
				if amount < lower || amount > lower+1 {
					t.Fatalf("pool %d app %s share %d", pool, app, amount)
				}
				totals[category] += amount
			}
		}
		if totals != [2]int64{available / 2, available - available/2} {
			t.Fatalf("available %d, totals %v", available, totals)
		}
	}
	// Historical deployments can carry up to sixteen billing units.
	if grants := allocateOfflineGrants(36, map[string]int{"standard": 2, "historical": 16}); grants["historical"] != [2]int64{16, 16} {
		t.Fatalf("historical execution weight: %v", grants)
	}
	for _, invalid := range []map[string]int{nil, {"a": 0}, {"a": 17}, {"": 1}} {
		if got := allocateOfflineGrants(10, invalid); got != nil {
			t.Fatalf("invalid roster %v yielded %v", invalid, got)
		}
	}
}
