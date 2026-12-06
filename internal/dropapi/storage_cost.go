package dropapi

import (
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
	"math/big"
)

// StorageCost gives the unrounded microcredit cost for requests, egress and one day of storage.
func StorageCost(counts usage.Counts, stored usage.Stored, days int, s CreditSettings) *big.Rat {
	cost := new(big.Rat)
	add := func(n, rate, den int64) {
		cost.Add(cost, new(big.Rat).Mul(big.NewRat(n, den), big.NewRat(rate, 1)))
	}
	add(counts.ClassA, usage.PriceClassAMicroUSDNum, usage.PriceClassAMicroUSDDen)
	add(counts.ClassB, usage.PriceClassBMicroUSDNum, usage.PriceClassBMicroUSDDen)
	add(counts.BytesOut, usage.PriceEgressMicroUSDPerGB, usage.GB)
	add(stored.CurrentBytes, usage.PriceStorageMicroUSDPerGB, usage.GB*int64(days))
	add(stored.NoncurrentBytes, usage.PriceStorageMicroUSDPerGB, usage.GB*int64(days))
	cost.Mul(cost, big.NewRat(s.MarkupPPM, s.EuroMicrosPerCredit))
	cost.Mul(cost, big.NewRat(s.EURPerUSDPPM, 1000000))
	return cost
}
