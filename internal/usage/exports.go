// Package usage calculates metering evidence independently of account credits.
package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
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
	Traffic PrefixTraffic
	Cost    PrefixCost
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
		if row.HasLens || !validExportPrefix(r.Prefix) || r.Uploaded < 0 || r.Downloaded < 0 || r.Downloaded > d.BucketDownloaded-total {
			return nil, 0, fmt.Errorf("invalid Lens traffic for %q", r.Prefix)
		}
		total += r.Downloaded
		row.Traffic = r
		row.Cost.Prefix = r.Prefix
		row.HasLens = true
		rows[r.Prefix] = row
	}
	for _, r := range d.CUR {
		row := rows[r.Prefix]
		if row.HasCUR || !validExportPrefix(r.Prefix) || r.Storage < 0 || r.Tier1 < 0 || r.Tier2 < 0 {
			return nil, 0, fmt.Errorf("invalid CUR cost for %q", r.Prefix)
		}
		row.Cost = r
		row.Traffic.Prefix = r.Prefix
		row.HasCUR = true
		rows[r.Prefix] = row
	}
	result := make([]DailyAllocation, 0, len(rows))
	remaining := d.EgressNanoUSD
	for _, r := range rows {
		if d.BucketDownloaded > 0 {
			product := new(big.Int).Mul(big.NewInt(d.EgressNanoUSD), big.NewInt(r.Traffic.Downloaded))
			r.Egress = product.Quo(product, big.NewInt(d.BucketDownloaded)).Int64()
		}
		remaining -= r.Egress
		result = append(result, r)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Traffic.Prefix < result[j].Traffic.Prefix })
	return result, remaining, nil
}

// Export evidence must distinguish omitted or null measurements from an
// explicit zero. Negative sentinels are rejected by Allocate.
func (d *DailyExports) UnmarshalJSON(data []byte) error {
	type wire DailyExports
	*d = DailyExports{BucketDownloaded: -1, EgressNanoUSD: -1}
	return decodeExportFields(data, (*wire)(d))
}
func (p *PrefixTraffic) UnmarshalJSON(data []byte) error {
	type wire PrefixTraffic
	*p = PrefixTraffic{Uploaded: -1, Downloaded: -1}
	return decodeExportFields(data, (*wire)(p))
}
func (p *PrefixCost) UnmarshalJSON(data []byte) error {
	type wire PrefixCost
	*p = PrefixCost{Storage: -1, Tier1: -1, Tier2: -1}
	return decodeExportFields(data, (*wire)(p))
}
func decodeExportFields(data []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}
func validExportPrefix(prefix string) bool {
	return prefix != "" && len(prefix) <= 1024 && !strings.ContainsAny(prefix, "/\x00")
}
