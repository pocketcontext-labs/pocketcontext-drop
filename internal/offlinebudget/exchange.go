package offlinebudget

import (
	"encoding/json"
	"math/big"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

// ReserveExchange admits a single transmission. Every version or part is held
// separately, including overwrites of an existing key. The shortest billing
// month provides an upper bound even when the horizon crosses month boundaries.
func (s *Store) ReserveExchange(id, app, deployment, class string, ceiling, stored int64, writesVersion bool) (func(int64) error, error) {
	var raw string
	if err := s.db.QueryRow("SELECT body FROM grants WHERE id=?", id).Scan(&raw); err != nil {
		return nil, ErrUnavailable
	}
	var g dropapi.OfflineGrant
	if json.Unmarshal([]byte(raw), &g) != nil || g.App != app || g.Deployment != deployment || ceiling < 0 || ceiling > dropapi.MaxHostObjectBytes || stored < 0 || stored > dropapi.MaxHostObjectBytes || (writesVersion && g.RetentionDays == 0) {
		return nil, ErrUnavailable
	}
	counts := usage.Counts{}
	switch class {
	case "read":
		counts.ClassB = 1
	case "list", "write":
		counts.ClassA = 1
	case "delete":
		counts.Deletes = 1
	default:
		return nil, ErrUnavailable
	}
	retention := dropapi.StorageCost(usage.Counts{}, usage.Stored{CurrentBytes: stored}, 28, g.Pricing)
	retention.Mul(retention, big.NewRat(g.RetentionDays, 1))
	cost := func(n int64) (int64, error) {
		counts.BytesOut = n
		total := dropapi.StorageCost(counts, usage.Stored{}, 28, g.Pricing)
		total.Add(total, retention)
		rounded := new(big.Int).Sub(total.Denom(), big.NewInt(1))
		rounded.Add(rounded, total.Num()).Quo(rounded, total.Denom())
		if !rounded.IsInt64() {
			return 0, ErrUnavailable
		}
		return rounded.Int64(), nil
	}
	maximum, err := cost(ceiling)
	if err != nil {
		return nil, err
	}
	observe, err := s.ReserveS3(id, maximum)
	if err != nil {
		return nil, err
	}
	return func(actual int64) error {
		if actual < 0 || actual > ceiling {
			return ErrUnavailable
		}
		amount, err := cost(actual)
		if err != nil {
			return err
		}
		return observe(amount)
	}, nil
}
