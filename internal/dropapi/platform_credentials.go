package dropapi

import "regexp"

// Platform credentials are the control plane's own credentials for outside
// services: the SMTP account that sends sign-in email and the Cloudflare
// token that keeps app DNS records. They are stored in the database only
// envelope-encrypted with AWS KMS (docs/hosting.md#platform-credentials) and
// set and removed only by admins through platform_credential.set and
// platform_credential.delete. No operation, event, error or log line returns
// a value; platform_credential.list returns metadata only.

// Platform credential names. Add a name here, to PlatformCredentialNames, to
// PlatformCredentialSetInput and to the server's validation and use.
const (
	PlatformCredentialSMTP = "smtp"
	PlatformCredentialDNS  = "dns"
)

// PlatformCredentialNames lists every known credential, in display order.
var PlatformCredentialNames = []string{PlatformCredentialSMTP, PlatformCredentialDNS}

// KnownPlatformCredential reports whether name is a platform credential.
func KnownPlatformCredential(name string) bool {
	for _, known := range PlatformCredentialNames {
		if name == known {
			return true
		}
	}
	return false
}

// SMTPCredential is the sign-in email account. TLS is "tls" (implicit TLS,
// the default) or "starttls".
type SMTPCredential struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	TLS      string `json:"tls,omitempty"`
}

// DNSCredential is the Cloudflare zone of the app domain and an API token
// with Zone DNS Edit on it.
type DNSCredential struct {
	ZoneID string `json:"zone_id"`
	Token  string `json:"token"`
}

// DNSZoneIDPattern is the form of a Cloudflare zone ID.
var DNSZoneIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// PlatformCredentialSetInput replaces one credential: name, and the object
// of that name (and no other).
type PlatformCredentialSetInput struct {
	Name string          `json:"name"`
	SMTP *SMTPCredential `json:"smtp,omitempty"`
	DNS  *DNSCredential  `json:"dns,omitempty"`
}

// PlatformCredentialNameInput names one credential.
type PlatformCredentialNameInput struct {
	Name string `json:"name"`
}

// Where a platform credential in use comes from.
const (
	CredentialSourceDatabase    = "database"
	CredentialSourceEnvironment = "environment"
	CredentialSourceNone        = "none"
)

// PlatformCredential is one credential's metadata, never its value. Stored
// is false for a name with nothing in the database; InUse says what the
// server uses now (database, environment or none); Pending is true when a
// stored value could not be decrypted yet (the server retries every minute
// and meanwhile uses the environment, if any).
type PlatformCredential struct {
	Name    string `json:"name"`
	Stored  bool   `json:"stored"`
	Version int    `json:"version,omitempty"`
	Length  int    `json:"length,omitempty"`
	KeyARN  string `json:"key_arn,omitempty"`
	SetBy   string `json:"set_by,omitempty"`
	Updated string `json:"updated,omitempty"`
	InUse   string `json:"in_use"`
	Pending bool   `json:"pending,omitempty"`
}

// PlatformCredentialList is every known credential. KeyConfigured says
// whether this server can store new values (DROP_KMS_KEY_ID and KMS).
type PlatformCredentialList struct {
	Credentials   []PlatformCredential `json:"credentials"`
	KeyConfigured bool                 `json:"key_configured"`
}

// PlatformCredentialResult is the metadata after a change.
type PlatformCredentialResult struct {
	Credential PlatformCredential `json:"credential"`
}

// PlatformCredentialDeleteResult names the removed credential.
type PlatformCredentialDeleteResult struct {
	Deleted string `json:"deleted"`
	InUse   string `json:"in_use"`
}

// Error codes of the platform credential operations.
const (
	CodeCredentialsUnavailable = "credentials_unavailable"
	CodeCredentialStoreFailed  = "credential_store_failed"
)
