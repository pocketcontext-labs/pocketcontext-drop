package dropapi

import (
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
	"math/big"
)

// StorageCost gives the exact unrounded microcredit cost for S3 requests,
// egress, and one day of storage using Drop's native microcredit tariffs.
func StorageCost(counts usage.Counts, stored usage.Stored, days int, s CreditSettings) *big.Rat {
	cost := new(big.Rat)
	add := func(n, rate, den int64) {
		if n <= 0 || rate <= 0 || den <= 0 {
			return
		}
		cost.Add(cost, new(big.Rat).Mul(big.NewRat(n, den), big.NewRat(rate, 1)))
	}
	add(counts.ClassA, s.S3ClassAMicrocreditsPer1K, 1000)
	add(counts.ClassB, s.S3ClassBMicrocreditsPer1K, 1000)
	add(counts.BytesOut, s.S3EgressMicrocreditsPerGiB, usage.GB)
	add(stored.CurrentBytes, s.S3StorageMicrocreditsPerGiBMo, usage.GB*int64(days))
	add(stored.NoncurrentBytes, s.S3StorageMicrocreditsPerGiBMo, usage.GB*int64(days))
	return cost
}

// BackupStorageCost gives the exact unrounded microcredit cost for one day of
// backup archive storage at rateMicrocreditsPerGiBMonth over a UTC month of days.
func BackupStorageCost(bytes int64, days int, rateMicrocreditsPerGiBMonth int64) *big.Rat {
	if bytes <= 0 || days <= 0 || rateMicrocreditsPerGiBMonth <= 0 {
		return new(big.Rat)
	}
	return new(big.Rat).Mul(big.NewRat(bytes, usage.GB*int64(days)), big.NewRat(rateMicrocreditsPerGiBMonth, 1))
}
