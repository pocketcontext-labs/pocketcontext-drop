package usage

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// S3 Inventory (CSV): each daily report is a manifest.json under
// <destination prefix>/<source bucket>/<configuration id>/<YYYY-MM-DDTHH-MMZ>/
// that lists gzipped CSV data files. Their columns follow the manifest's
// fileSchema ("Bucket, Key, VersionId, IsLatest, IsDeleteMarker, Size, ...");
// keys are URL-encoded.

// Manifest is the part of an inventory manifest.json Drop reads.
type Manifest struct {
	SourceBucket string `json:"sourceBucket"`
	FileFormat   string `json:"fileFormat"`
	FileSchema   string `json:"fileSchema"`
	Files        []struct {
		Key  string `json:"key"`
		Size int64  `json:"size"`
	} `json:"files"`
}

// manifestDir is the report's folder name: its date and time (UTC).
var manifestDir = regexp.MustCompile(`/(\d{4}-\d{2}-\d{2})T\d{2}-\d{2}Z/manifest\.json$`)

// ManifestDay returns the day (YYYY-MM-DD) of a manifest key, or "" when the
// key is not a dated inventory manifest.
func ManifestDay(key string) string {
	m := manifestDir.FindStringSubmatch(key)
	if m == nil {
		return ""
	}
	return m[1]
}

// maxManifestBytes bounds a manifest.json.
const maxManifestBytes = 4 << 20

// ParseManifest decodes a manifest and checks that Drop can read its files.
func ParseManifest(r io.Reader) (Manifest, error) {
	var m Manifest
	data, err := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err != nil {
		return m, err
	}
	if len(data) > maxManifestBytes {
		return m, errors.New("inventory manifest too large")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("inventory manifest: %w", err)
	}
	if m.FileFormat != "CSV" {
		return m, fmt.Errorf("inventory manifest: file format %q, want CSV", m.FileFormat)
	}
	if _, err := schemaColumns(m.FileSchema); err != nil {
		return m, err
	}
	return m, nil
}

type columns struct{ key, isLatest, isDeleteMarker, size, lastModified int }

func schemaColumns(schema string) (columns, error) {
	c := columns{-1, -1, -1, -1, -1}
	for i, name := range strings.Split(schema, ",") {
		switch strings.TrimSpace(name) {
		case "Key":
			c.key = i
		case "IsLatest":
			c.isLatest = i
		case "IsDeleteMarker":
			c.isDeleteMarker = i
		case "Size":
			c.size = i
		case "LastModifiedDate":
			c.lastModified = i
		}
	}
	if c.key < 0 || c.isLatest < 0 || c.size < 0 {
		return c, fmt.Errorf("inventory schema %q lacks Key, IsLatest or Size (the configuration must include all versions and the Size field)", schema)
	}
	return c, nil
}

// DefaultNoncurrentStaleAge is the age past which a noncurrent version in a
// bucket with NoncurrentDays=7 (plus AWS S3 midnight-UTC rounding and async
// lifecycle execution grace) proves lifecycle expiration is missing or broken.
const DefaultNoncurrentStaleAge = 9 * 24 * time.Hour

// Stored is one app's storage in an inventory report.
type Stored struct {
	CurrentBytes            int64 `json:"current_bytes"`
	NoncurrentBytes         int64 `json:"noncurrent_bytes"`
	Objects                 int64 `json:"objects"`                             // current versions that are not delete markers
	Versions                int64 `json:"versions"`                            // every version that is not a delete marker
	AssetObjects            int64 `json:"asset_objects,omitempty"`             // current objects under <app>/files/ (immutable static/user assets)
	AssetBytes              int64 `json:"asset_bytes,omitempty"`               // current bytes under <app>/files/
	StaleNoncurrentVersions int64 `json:"stale_noncurrent_versions,omitempty"` // noncurrent data versions older than S3 lifecycle expiration + grace
	StaleNoncurrentBytes    int64 `json:"stale_noncurrent_bytes,omitempty"`    // bytes of StaleNoncurrentVersions
}

// isAppAssetKey reports whether a replica-bucket key under an app prefix stores
// immutable app/site asset blobs (<app>/files/...) rather than Litestream WAL/LTX
// replica objects. Those objects remain billed in Objects/CurrentBytes but are
// excluded from Litestream compaction growth detection.
func isAppAssetKey(key string) bool {
	_, rest, ok := strings.Cut(key, "/")
	return ok && strings.HasPrefix(rest, "files/")
}

type inventoryKeyVersion struct {
	app      string
	size     int64
	mod      int64 // Unix seconds
	marker   bool
	isLatest bool
}

// Inventory sums an inventory report per app. Rows whose key names no app
// are counted in Unattributed; rows that do not parse in Malformed.
type Inventory struct {
	Apps         map[string]*Stored
	Rows         int
	Unattributed int
	Malformed    int

	latestMod map[string]int64
	noncur    map[string][]inventoryKeyVersion
}

// NewInventory returns an empty report sum.
func NewInventory() *Inventory {
	return &Inventory{
		Apps:      map[string]*Stored{},
		latestMod: map[string]int64{},
		noncur:    map[string][]inventoryKeyVersion{},
	}
}

// AddFile reads one gzipped CSV data file of the report.
func (inv *Inventory) AddFile(r io.Reader, schema string) error {
	cols, err := schemaColumns(schema)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("inventory data file: %w", err)
	}
	defer gz.Close()
	cr := csv.NewReader(gz)
	cr.FieldsPerRecord = -1
	cr.ReuseRecord = true
	need := max(cols.key, cols.isLatest, cols.isDeleteMarker, cols.size) + 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			var perr *csv.ParseError
			if errors.As(err, &perr) {
				inv.Rows++
				inv.Malformed++
				continue
			}
			return fmt.Errorf("inventory data file: %w", err)
		}
		inv.Rows++
		if len(rec) < need {
			inv.Malformed++
			continue
		}
		key, err := url.QueryUnescape(rec[cols.key])
		if err != nil {
			inv.Malformed++
			continue
		}
		latest, err := strconv.ParseBool(rec[cols.isLatest])
		if err != nil {
			inv.Malformed++
			continue
		}
		marker := false
		if cols.isDeleteMarker >= 0 && rec[cols.isDeleteMarker] != "" {
			if marker, err = strconv.ParseBool(rec[cols.isDeleteMarker]); err != nil {
				inv.Malformed++
				continue
			}
		}
		var size int64
		if rec[cols.size] != "" {
			if size, err = strconv.ParseInt(rec[cols.size], 10, 64); err != nil || size < 0 {
				inv.Malformed++
				continue
			}
		}
		var mod int64
		if cols.lastModified >= 0 && cols.lastModified < len(rec) && rec[cols.lastModified] != "" {
			if ts, err := time.Parse(time.RFC3339Nano, rec[cols.lastModified]); err == nil {
				mod = ts.UTC().Unix()
			}
		}
		app := appPrefix(key)
		if app == "" {
			inv.Unattributed++
			continue
		}
		if mod > 0 {
			if latest {
				if inv.latestMod == nil {
					inv.latestMod = map[string]int64{}
				}
				inv.latestMod[key] = mod
			} else {
				if inv.noncur == nil {
					inv.noncur = map[string][]inventoryKeyVersion{}
				}
				inv.noncur[key] = append(inv.noncur[key], inventoryKeyVersion{
					app: app, size: size, mod: mod, marker: marker,
				})
			}
		}
		if marker {
			continue
		}
		s := inv.Apps[app]
		if s == nil {
			s = &Stored{}
			inv.Apps[app] = s
		}
		s.Versions++
		if latest {
			s.Objects++
			s.CurrentBytes += size
			if isAppAssetKey(key) {
				s.AssetObjects++
				s.AssetBytes += size
			}
		} else {
			s.NoncurrentBytes += size
		}
	}
}

// FinalizeStaleNoncurrent computes per-app StaleNoncurrentVersions and
// StaleNoncurrentBytes from the LastModifiedDate timestamps observed across all
// added inventory files. In S3 Versioning, a version becomes noncurrent at the
// LastModifiedDate of the immediately newer version or delete marker for the
// same key — not at its own creation timestamp. Versions that became noncurrent
// strictly before (inventoryDay 00:00:00Z - maxAge) are counted as stale.
func (inv *Inventory) FinalizeStaleNoncurrent(inventoryDay string, maxAge time.Duration) {
	defer func() {
		inv.latestMod = nil
		inv.noncur = nil
	}()
	dayStart, err := time.Parse(time.DateOnly, inventoryDay)
	if err != nil || maxAge <= 0 || len(inv.noncur) == 0 {
		return
	}
	cutoff := dayStart.UTC().Add(-maxAge).Unix()
	for key, list := range inv.noncur {
		entries := make([]inventoryKeyVersion, len(list), len(list)+1)
		copy(entries, list)
		if lm, ok := inv.latestMod[key]; ok && lm > 0 {
			entries = append(entries, inventoryKeyVersion{mod: lm, isLatest: true})
		}
		if len(entries) < 2 {
			continue
		}
		slices.SortFunc(entries, func(a, b inventoryKeyVersion) int {
			if a.mod != b.mod {
				if a.mod < b.mod {
					return -1
				}
				return 1
			}
			if a.isLatest != b.isLatest {
				if a.isLatest {
					return 1
				}
				return -1
			}
			return 0
		})
		for i := 0; i < len(entries)-1; i++ {
			cur := entries[i]
			if cur.marker || cur.isLatest {
				continue
			}
			becameNoncurrent := entries[i+1].mod
			if becameNoncurrent > 0 && becameNoncurrent < cutoff {
				if s := inv.Apps[cur.app]; s != nil {
					s.StaleNoncurrentVersions++
					s.StaleNoncurrentBytes += cur.size
				}
			}
		}
	}
}
