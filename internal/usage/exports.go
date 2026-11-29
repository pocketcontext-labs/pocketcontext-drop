// Package usage calculates metering evidence independently of account credits.
package usage

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"
)

// DailyExports contains the verified, complete daily projection for one replica
// bucket. BucketDownloaded includes unassigned prefixes. Monetary values are
// integer USD nanodollars, before customer pricing or grant ceilings.
type DailyExports struct {
	Day              string          `json:"day"`
	Bucket           string          `json:"bucket"`
	LensRevision     int64           `json:"lens_revision"`
	CURRevision      int64           `json:"cur_revision"`
	BucketDownloaded int64           `json:"bucket_downloaded"`
	EgressNanoUSD    int64           `json:"eligible_egress_nanousd"`
	Lens             []PrefixTraffic `json:"lens"`
	CUR              []PrefixCost    `json:"cur"`
}
type PrefixTraffic struct {
	Prefix     string `json:"prefix"`
	Uploaded   int64  `json:"uploaded"`
	Downloaded int64  `json:"downloaded"`
}
type PrefixCost struct {
	Prefix  string `json:"prefix"`
	Storage int64  `json:"storage_nanousd"`
	Tier1   int64  `json:"tier1_nanousd"`
	Tier2   int64  `json:"tier2_nanousd"`
}
type DailyAllocation struct {
	PrefixTraffic
	PrefixCost
	Egress  int64 `json:"egress_nanousd"`
	HasLens bool  `json:"has_lens"`
	HasCUR  bool  `json:"has_cur"`
}

// Allocate retains explicit zero rows and missing-source flags. Rounding and
// unattributed traffic remain with the bucket, including zero-denominator days.
func (d DailyExports) Allocate() ([]DailyAllocation, int64, error) {
	if _, err := time.Parse(time.DateOnly, d.Day); err != nil || d.Bucket == "" || d.LensRevision < 1 || d.CURRevision < 1 || d.BucketDownloaded < 0 || d.EgressNanoUSD < 0 || d.Lens == nil || d.CUR == nil {
		return nil, 0, errors.New("incomplete daily exports")
	}
	rows := map[string]DailyAllocation{}
	var total int64
	for _, r := range d.Lens {
		row := rows[r.Prefix]
		if row.HasLens || r.Prefix == "" || r.Uploaded < 0 || r.Downloaded < 0 || r.Downloaded > d.BucketDownloaded-total {
			return nil, 0, fmt.Errorf("invalid Lens traffic for %q", r.Prefix)
		}
		total += r.Downloaded
		row.PrefixTraffic = r
		row.PrefixCost.Prefix = r.Prefix
		row.HasLens = true
		rows[r.Prefix] = row
	}
	for _, r := range d.CUR {
		row := rows[r.Prefix]
		if row.HasCUR || r.Prefix == "" || r.Storage < 0 || r.Tier1 < 0 || r.Tier2 < 0 {
			return nil, 0, fmt.Errorf("invalid CUR cost for %q", r.Prefix)
		}
		row.PrefixCost = r
		row.PrefixTraffic.Prefix = r.Prefix
		row.HasCUR = true
		rows[r.Prefix] = row
	}
	result := make([]DailyAllocation, 0, len(rows))
	remaining := d.EgressNanoUSD
	for _, r := range rows {
		if d.BucketDownloaded > 0 {
			product := new(big.Int).Mul(big.NewInt(d.EgressNanoUSD), big.NewInt(r.Downloaded))
			r.Egress = product.Quo(product, big.NewInt(d.BucketDownloaded)).Int64()
		}
		remaining -= r.Egress
		result = append(result, r)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].PrefixTraffic.Prefix < result[j].PrefixTraffic.Prefix })
	return result, remaining, nil
}
