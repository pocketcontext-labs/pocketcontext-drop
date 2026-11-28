package dropapi

import (
	"encoding/json"
	"regexp"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// Manifest probes on the nodes (docs/agent-api.md#manifest-probes). The
// control plane needs no KVM: it hands each inspection of an uploaded
// executable (`--drop-manifest`) to one active node that advertises
// ManifestProbeCapability, as a ProbeJob in that node's desired document
// (Desired.Probes, so desiredSeq goes up when a job comes or goes). The agent
// stages the release from the store, verifies it, runs NibRunner's isolated
// `nibrunnerd probe-manifest` (no credentials, network or volume for the
// guest) and reports a ProbeResult in Report.Probes until the job leaves its
// document.

// ManifestProbeCapability is the versions key an agent reports (true) when
// it can run manifest probes. Only such nodes receive ProbeJobs: agents
// before it decode the desired document strictly and would refuse the field.
const ManifestProbeCapability = "manifestProbe"

// ProbeKindManifest is the only probe kind: run `<executable> --drop-manifest`
// in an isolated guest and return its stdout.
const ProbeKindManifest = "manifest"

// Probe outcomes. ProbeSuccess carries the manifest NibRunner returned (at
// most MaxProbeManifest bytes of JSON); ProbeInvalid is a completed isolated
// probe whose executable had an invalid or no manifest (a definite answer
// for those bytes); ProbeError is anything else (staging, NibRunner or the
// host failed, or the node refused the job) and is retriable.
const (
	ProbeSuccess = "success"
	ProbeInvalid = "invalid"
	ProbeError   = "error"
)

// MaxProbeJobs bounds the jobs in one desired document and the results in
// one report; MaxProbeManifest one result's manifest.
const (
	MaxProbeJobs     = 4
	MaxProbeManifest = 16 << 10
)

// ProbeIDPattern is a probe job's id.
var ProbeIDPattern = regexp.MustCompile(`^[a-z0-9]{15}$`)

// ProbeJob is one inspection for one node. Release is always encrypted with
// a key made for this job only (render.Release.PrivateKey, privateblob): the
// object under releases/<stored sha256> is useless to every other node, and
// SHA256 and SizeBytes are the plaintext's, which the agent verifies. The
// control plane removes the object when the job ends.
type ProbeJob struct {
	ID      string         `json:"id"`
	Kind    string         `json:"kind"`
	Release render.Release `json:"release"`
}

// ProbeResult answers one ProbeJob of the node's current desired document.
// Message is for operators (no secret or environment values); Manifest is
// set only with ProbeSuccess.
type ProbeResult struct {
	ID       string          `json:"id"`
	Outcome  string          `json:"outcome"`
	Manifest json.RawMessage `json:"manifest,omitempty"`
	Message  string          `json:"message,omitempty"`
}
