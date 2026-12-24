package dropapi

// PrivateBuildUploadInput asks for a one-time build upload link. Optional
// Bytes and SHA256 tighten a direct S3 presigned PUT when known in advance.
type PrivateBuildUploadInput struct {
	Bytes  int64  `json:"bytes,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// PrivateBuildCompleteInput finalizes a direct S3 presigned custom build
// upload (verifying ELF/tar.gz and --drop-manifest) so it becomes ready for
// developer.build_create.
type PrivateBuildCompleteInput struct {
	UploadID string `json:"upload_id,omitempty"`
}

type PrivateBuildCreate struct {
	SHA256     string `json:"sha256"`
	Name       string `json:"name"`
	Multiplier int    `json:"multiplier"`
}

// InspectedBuild summarizes the latest inspected custom executable cached in
// memory for the calling developer and ready for developer.build_create.
type InspectedBuild struct {
	Product           string `json:"product"`
	Version           string `json:"version"`
	SHA256            string `json:"sha256"`
	SizeBytes         int64  `json:"size_bytes"`
	MinimumMultiplier int    `json:"minimum_multiplier"`
	InspectedAt       string `json:"inspected_at"`
	ExpiresAt         string `json:"expires_at"`
}

// PrivateBuildStatus reports whether the calling developer has an unused
// one-time build upload link pending and, if available, their latest
// inspected custom executable.
type PrivateBuildStatus struct {
	PendingUpload bool            `json:"pending_upload"`
	Build         *InspectedBuild `json:"build,omitempty"`
}
