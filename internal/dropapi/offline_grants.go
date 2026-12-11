package dropapi

import (
	"errors"
	"regexp"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

// OfflineGrant is an immutable, deployment-scoped authorization for one UTC day.
// Amounts are integer microcredits. Epoch identifies the node's durable ledger.
type OfflineGrant struct {
	ID            string         `json:"id"`
	Epoch         string         `json:"epoch"`
	Node          string         `json:"node"`
	App           string         `json:"app"`
	Deployment    string         `json:"deployment"`
	Starts        int64          `json:"starts"`
	Ends          int64          `json:"ends"`
	Compute       int64          `json:"compute"`
	S3            int64          `json:"s3"`
	ComputeUnits  int64          `json:"computeUnits"`
	RetentionDays int64          `json:"retentionDays"`
	Pricing       CreditSettings `json:"pricing"`
}

const GrantDaySeconds = 86400
const MaxGrantMicrocredits int64 = 1_000_000_000_000

var GrantIDPattern = regexp.MustCompile("^[0-9a-f]{32}$")
var grantNodeID = regexp.MustCompile("^[a-z0-9]{15}$")

func (g OfflineGrant) Validate(node, epoch, app, deployment string) error {
	if !GrantIDPattern.MatchString(g.ID) || !GrantIDPattern.MatchString(g.Epoch) || g.Epoch != epoch ||
		!grantNodeID.MatchString(node) || g.Node != node || g.App != app || g.Deployment != deployment ||
		!appspec.AppIDPattern.MatchString(app) || !appspec.DeploymentIDOK(app, deployment) {
		return errors.New("grant identity mismatch")
	}
	if g.Starts < 0 || g.Starts%GrantDaySeconds != 0 || g.Ends <= g.Starts || g.Ends-g.Starts != GrantDaySeconds ||
		g.ComputeUnits < 1 || g.ComputeUnits > 16 || g.RetentionDays < 0 || g.RetentionDays > 3660 || g.Compute < 0 || g.S3 < 0 || g.Compute > MaxGrantMicrocredits || g.S3 > MaxGrantMicrocredits ||
		g.Pricing.EuroMicrosPerCredit < 1 || g.Pricing.EuroMicrosPerCredit > 1_000_000 ||
		g.Pricing.ComputeMicrocreditsPerUnitHour < 0 || g.Pricing.ComputeMicrocreditsPerUnitHour > 1_000_000_000 ||
		g.Pricing.S3ClassAMicrocreditsPer1K < 0 || g.Pricing.S3ClassAMicrocreditsPer1K > 1_000_000_000 ||
		g.Pricing.S3ClassBMicrocreditsPer1K < 0 || g.Pricing.S3ClassBMicrocreditsPer1K > 1_000_000_000 ||
		g.Pricing.S3EgressMicrocreditsPerGiB < 0 || g.Pricing.S3EgressMicrocreditsPerGiB > 10_000_000_000 ||
		g.Pricing.S3StorageMicrocreditsPerGiBMo < 0 || g.Pricing.S3StorageMicrocreditsPerGiBMo > 10_000_000_000 {
		return errors.New("invalid grant period, amount or pricing")
	}
	return nil
}

// GrantReceipt carries cumulative compute consumption and completed S3 holds.
// At closure S3 includes every outstanding reservation at its maximum cost.
type GrantReceipt struct {
	ID      string `json:"id"`
	Compute int64  `json:"compute"`
	S3      int64  `json:"s3"`
	Closed  bool   `json:"closed,omitempty"`
}
