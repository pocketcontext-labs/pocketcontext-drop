// Package dropapi is the wire contract of Drop's operations, shared by the
// server (internal/dropserver), the CLI, the MCP tools and the reader's
// contract test: the request, result and error shapes of POST /api/drop/op and
// the registry of operation names, roles and inputs. It holds no server code.
//
// Every write in Drop goes through one route, POST /api/drop/op, with
// {op, input, idempotency_key?}. The server looks the name up in Specs, checks
// the caller's role, decodes input into the spec's input type (unknown fields
// are refused) and runs the operation in one transaction that writes one events
// row. MCP's drop_write tool generates its op enum and table from Specs.
package dropapi

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
)

// Route is the one operation route; MeRoute answers the "me" operation to GET.
const (
	Route   = "/api/drop/op"
	MeRoute = "/api/drop/me"
)

// Role identifies a hosted account or the required role for an operation.
type Role string

const (
	RoleUser    Role = "user"
	RoleBuilder Role = "builder"
	RoleAdmin   Role = "admin"
)

// Request is the body of POST /api/drop/op. Input is the operation's own
// object (empty or absent means {}). IdempotencyKey makes a mutating
// operation safe to retry: the same key and input within 24 hours replay the
// first result, a different input under the same key is refused.
type Request struct {
	Op             string          `json:"op"`
	Input          json.RawMessage `json:"input,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
}

// Response is the body of a successful call.
type Response struct {
	Result json.RawMessage `json:"result"`
	// Replayed is true when an idempotency key replayed an earlier result.
	Replayed bool `json:"replayed,omitempty"`
}

// MaxRequestBytes bounds one operation request body.
const MaxRequestBytes = 256 << 10

// IdempotencyKeyPattern is the form of an idempotency key.
var IdempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// Spec describes one operation. Input is a pointer to the zero value of its
// input type (the server decodes into a fresh copy; MCP derives its schema).
type Spec struct {
	Name    string
	Role    Role
	Summary string
	// Read operations change nothing: they run outside a transaction and
	// write no event; an idempotency key is ignored.
	Read  bool
	Input any
	// OnceResult marks a result shown only once (for example a generated
	// credential): it is never stored for idempotent replay, and a replayed
	// key answers 409 idempotency_result_unavailable instead.
	OnceResult bool
	// SecretInput marks an input that holds a secret value. Its idempotency
	// key is ignored, so not even a hash of the input is stored; calling the
	// operation again is safe (secret.set stores the same value as a new
	// version).
	SecretInput bool
	// MCP offers the operation through the MCP tool drop_write: its op enum
	// and op table are generated for the account role from specs with MCP set. Only mutating operations take
	// it; reads reach MCP through drop_read's own table (internal/client).
	MCP bool
	// Standalone marks a mutating operation that does slow outside work (the
	// usage collector reads S3): it runs outside the framework's transaction,
	// makes its own atomic writes and writes its own event; an idempotency
	// key is ignored.
	Standalone bool
}

var opName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// specs is the registry, in the order the documentation and MCP list them.
// Later milestones add their operations here (and their handlers in
// internal/dropserver); a test checks that both sides agree.
var specs = []Spec{
	{Name: "backup.list", Role: RoleUser, Read: true, Input: &MeInput{}, Summary: "View your app backups and backup schedules."},
	{Name: "backup.configure", Role: RoleUser, MCP: true, Input: &BackupPolicyInput{}, Summary: "Enable, disable or schedule backups for a supported app."},
	{Name: "backup.create", Role: RoleUser, MCP: true, Input: &BackupAppInput{}, Summary: "Capture a backup of a supported app."},
	{Name: "backup.restore", Role: RoleUser, MCP: true, Input: &BackupRestoreInput{}, Summary: "Restore a backup into its original or a new app."},
	{Name: "backup.job_cancel", Role: RoleUser, MCP: true, Input: &BackupJobCancelInput{}, Summary: "Cancel a pending backup restore job."},
	{Name: "backup.delete", Role: RoleUser, MCP: true, Input: &BackupDeleteInput{}, Summary: "Permanently delete a backup."},
	{Name: "backup.import_begin", Role: RoleUser, MCP: true, OnceResult: true, Input: &BackupImportBeginInput{}, Summary: "Start importing a portable backup archive from another environment."},
	{Name: "backup.import_apply", Role: RoleUser, MCP: true, Input: &BackupImportApplyInput{}, Summary: "Verify an uploaded portable backup archive and restore it into a new or existing app."},
	{Name: "backup.download_link", Role: RoleUser, MCP: true, OnceResult: true, Input: &BackupDownloadLinkInput{}, Summary: "Create a short-lived download URL for one of your ready backup archives."},
	{Name: "schedule.list", Role: RoleUser, Read: true, Input: &ScheduleListInput{}, Summary: "List cron webhook schedules and recent runs for your apps."},
	{Name: "schedule.create", Role: RoleUser, MCP: true, Input: &ScheduleCreateInput{}, Summary: "Create a cron webhook schedule for an app."},
	{Name: "schedule.update", Role: RoleUser, MCP: true, Input: &ScheduleUpdateInput{}, Summary: "Update a cron webhook schedule's expression, timezone, parameters or state."},
	{Name: "schedule.delete", Role: RoleUser, MCP: true, Input: &ScheduleDeleteInput{}, Summary: "Delete a cron webhook schedule."},
	{Name: "schedule.run", Role: RoleUser, MCP: true, Input: &ScheduleRunInput{}, Summary: "Trigger a cron webhook schedule immediately."},
	{Name: "inbox.list", Role: RoleUser, Read: true, Input: &InboxListInput{}, Summary: "Read your cached unified Action Inbox (approvals, needs-attention runs, and recent failed runs) across action_inbox_v1 apps without waking sleeping apps."},
	{Name: "inbox.sync", Role: RoleUser, MCP: true, Standalone: true, Input: &InboxSyncInput{}, Summary: "Refresh the Action Inbox cache from one or all of your action_inbox_v1 apps."},
	{Name: "inbox.act", Role: RoleUser, MCP: true, Standalone: true, Input: &InboxActInput{}, Summary: "Perform an action (approve, reject, replay, or cancel) on an Action Inbox item and refresh its cached state."},
	{Name: "identity.authorize", Role: RoleUser, Input: &IdentityAuthorizeInput{}, OnceResult: true, Summary: "Authorize sign-in to an official workspace you own."},
	{Name: "catalog.list", Role: RoleUser, Input: &CatalogListInput{}, Read: true, Summary: "List current official app releases."},
	{Name: "catalog.apps", Role: RoleUser, Input: &CatalogAppsInput{}, Read: true, Summary: "Search and paginate catalog apps with status and install summary."},
	{Name: "catalog.releases", Role: RoleAdmin, Input: &CatalogReleasesInput{}, Read: true, Summary: "Search and paginate catalog releases across one app or all apps."},
	{Name: "catalog.upload", Role: RoleAdmin, MCP: true, Input: &CatalogUpload{}, OnceResult: true, Summary: "Upload a candidate for product and version checks."},
	{Name: "catalog.archive", Role: RoleAdmin, MCP: true, Input: &DigestInput{}, Summary: "Retire a published release from the catalog while retaining installed copies."},
	{Name: "catalog.submissions", Role: RoleAdmin, Read: true, Input: &CatalogSubmissionsInput{}, Summary: "Review commits submitted for the catalog with search and pagination."},
	{Name: "builder.submit", Role: RoleBuilder, Input: &CommitSubmission{}, MCP: true, Summary: "Submit an exact GitHub commit for catalog review."},
	{Name: "catalog.publish", Role: RoleAdmin, MCP: true, Input: &CatalogPublish{}, Summary: "Publish a checked candidate as the current release for new installs and forward upgrades."},
	{Name: "catalog.listing_set", Role: RoleAdmin, MCP: true, Input: &CatalogListingSetInput{}, Summary: "Customize or reset a catalog product's card presentation (display name, category, tagline, description, highlights, docs URL, icon preset, sort order, notices, and deep-link visibility)."},
	{Name: "catalog.listings_import", Role: RoleAdmin, MCP: true, Input: &CatalogListingsImportInput{}, Summary: "Import a portable drop.catalog-listings/v1 JSON bundle of catalog card metadata for existing products (safe defaults: only_existing=true, overwrite=false)."},
	{Name: "catalog.upgrade_app", Role: RoleAdmin, MCP: true, Input: &AppUpgrade{}, Summary: "Upgrade an official catalog app forward to the current release on behalf of its owner."},
	{Name: "catalog.install", Role: RoleUser, Input: &CatalogInstall{}, MCP: true, Summary: "Provision an official app."},
	{Name: "app.resize", Role: RoleBuilder, Input: &AppResize{}, MCP: true, Summary: "Change app resources and resize the disk on a supported node."},
	{Name: "app.upgrade", Role: RoleUser, Input: &AppUpgrade{}, MCP: true, Summary: "Upgrade an official app forward to the current release."},
	{Name: "user.directory", Role: RoleAdmin, Input: &DirectoryInput{}, Read: true, Summary: "Search users and access requests with filters and pagination."},
	{Name: "app.directory", Role: RoleAdmin, Input: &AppDirectoryInput{}, Read: true, Summary: "Search and paginate all catalog and custom apps across accounts with filters, live phase, node, incident counts, and fleet summary."},

	{Name: "billing.accounts", Role: RoleAdmin, Read: true, Input: &CreditAccountListInput{}, Summary: "List account balances and simulated purchases for the administrator."},
	{Name: "billing.get", Role: RoleUser, Read: true, Input: &CreditViewInput{}, Summary: "Read your balance and ledger. Administrators can select an account."},
	{Name: "builder.build_upload", Role: RoleBuilder, MCP: true, OnceResult: true, Input: &PrivateBuildUploadInput{}, Summary: "Get a one-time PUT URL (plus direct S3 presigned PUT when available) to inspect a custom executable up to 512 MiB."},
	{Name: "builder.build_complete", Role: RoleBuilder, MCP: true, Standalone: true, Input: &PrivateBuildCompleteInput{}, Summary: "Verify and inspect a custom executable uploaded to a direct S3 presigned build URL."},
	{Name: "builder.build_status", Role: RoleBuilder, Read: true, Input: &MeInput{}, Summary: "Check whether a one-time custom build upload is pending and return your latest inspected executable ready for builder.build_create."},
	{Name: "builder.build_import", Role: RoleBuilder, MCP: true, Standalone: true, Input: &ImportURLInput{}, Summary: "Download and inspect a custom executable from a public HTTPS URL."},
	{Name: "builder.build_create", Role: RoleBuilder, MCP: true, Input: &PrivateBuildCreate{}, Summary: "Create a custom app from your inspected executable and selected multiplier. Its hostname opens directly."},
	{Name: "builder.upload_link", Role: RoleBuilder, MCP: true, OnceResult: true, Input: &ReleaseUploadLinkInput{}, Summary: "Create a one-time PUT URL (plus direct S3 presigned PUT when available) for a custom app you own (up to 512 MiB). Pass activate:true to deploy immediately upon upload, or use builder.deploy afterwards."},
	{Name: "builder.upload_complete", Role: RoleBuilder, MCP: true, Standalone: true, Input: &ReleaseUploadCompleteInput{}, Summary: "Verify, store, and optionally deploy a custom app release uploaded to a direct S3 presigned URL."},
	{Name: "builder.deploy", Role: RoleBuilder, MCP: true, Input: &ReleaseDeployInput{}, Summary: "Place your custom app and deploy one of its uploaded releases by immutable release ID."},
	{Name: "billing.buy", Role: RoleUser, Input: &MeInput{}, Summary: "Buy one simulated credit pack (development/fake-aws mode only)."},
	{Name: "billing.checkout", Role: RoleUser, Standalone: true, Input: &BillingCheckoutInput{}, Summary: "Start a Polar hosted checkout session for a prepaid credit pack."},
	{Name: "billing.withdraw", Role: RoleUser, Standalone: true, Input: &BillingWithdrawInput{}, Summary: "Exercise the 14-day statutory withdrawal right for unused credits of a Polar purchase."},
	{Name: "billing.portal", Role: RoleUser, Standalone: true, Input: &MeInput{}, Summary: "Create a short-lived Polar Customer Portal link for viewing orders and VAT invoices."},
	{Name: "billing.adjust", Role: RoleAdmin, MCP: true, Input: &CreditAdjustment{}, Summary: "Record a signed adjustment to an account balance (requires idempotency_key)."},
	{Name: "billing.reconcile_polar", Role: RoleAdmin, MCP: true, Input: &BillingReconcilePolarInput{}, Summary: "Query Polar orders and apply any paid or refunded orders whose webhooks were missed."},
	{Name: "billing.configure", Role: RoleAdmin, MCP: true, Input: &CreditConfigureInput{}, Summary: "Configure credit settings such as overdraft_limit (negative credit allowance in credits), default_unfunded_app_limit, default_funded_app_limit, pack, cap, starting grant, credit value and storage pricing conversions. Omitted fields keep their current values."},
	{Name: "me", Role: RoleUser, Read: true, Input: &MeInput{},
		Summary: "The signed-in account: id, email, role and whether it is the owner."},
	{Name: "event.list", Role: RoleUser, Read: true, Input: &EventListInput{},
		Summary: "Events (who changed what, newest first) of your apps, or of one app; all:true (admins) lists every event. Details never hold secret values."},
	{Name: "user.list", Role: RoleAdmin, Read: true, Input: &UserListInput{},
		Summary: "Every account, newest first, with role, suspension and whether it has signed in."},
	{Name: "user.set", Role: RoleAdmin, MCP: true, Input: &UserSetInput{},
		Summary: "Change an account's role, suspension, or personal app limits (unfunded_app_limit, funded_app_limit). Nobody changes their own role or suspension, or the owner's."},
	{Name: "waitlist.settings", Role: RoleAdmin, Read: true, Input: &MeInput{}, Summary: "Read whether the waitlist is enabled (invite-only) or disabled (open email sign-in)."},
	{Name: "waitlist.configure", Role: RoleAdmin, MCP: true, Input: &WaitlistConfigureInput{}, Summary: "Enable or disable the waitlist. When disabled, anyone with a valid email address can sign in with a 6-digit code without an invitation."},
	{Name: "waitlist.list", Role: RoleAdmin, Read: true, Input: &WaitlistListInput{}, Summary: "List verified waitlist entries, oldest first."},
	{Name: "waitlist.invite", Role: RoleAdmin, MCP: true, Input: &WaitlistInvite{}, Summary: "Invite a verified waitlist member and queue a welcome email."},
	{Name: "waitlist.resend", Role: RoleAdmin, MCP: true, Input: &WaitlistID{}, Summary: "Resend an open waitlist invitation."},
	{Name: "waitlist.revoke", Role: RoleAdmin, MCP: true, Input: &WaitlistID{}, Summary: "Revoke an open waitlist invitation."},
	{Name: "invite.create", Role: RoleAdmin, MCP: true, Input: &InviteCreateInput{},
		Summary: "Invite an email address (role user, builder or admin, 1-30 days, default 7). Returns the invite and a sign-in URL. Drop emails admin invitations."},
	{Name: "invite.list", Role: RoleAdmin, Read: true, Input: &InviteListInput{},
		Summary: "Invites, newest first, with their state (open, used, revoked or expired)."},
	{Name: "invite.revoke", Role: RoleAdmin, MCP: true, Input: &InviteRevokeInput{},
		Summary: "Revoke an open invite; the address can no longer get an account."},
	{Name: "app.list", Role: RoleUser, Read: true, Input: &AppListInput{},
		Summary: "Your apps, newest first, with your retained-disk allowance in MiB; archived:true lists archived apps; all:true (admins) lists everyone's."},
	{Name: "app.get", Role: RoleUser, Read: true, Input: &AppGetInput{},
		Summary: "One app by id or slug, with the names of its secrets (never their values)."},
	{Name: "app.rename", Role: RoleUser, MCP: true, Input: &AppRenameInput{},
		Summary: "Rename an app (changes its display title only; its slug, hostname and deployment stay unchanged)."},
	{Name: "app.set", Role: RoleUser, MCP: true, Input: &AppSetInput{},
		Summary: "Change an app's settings (env as {set, unset}, sign_in_email_enabled as a boolean for Crew); a change to the instance configuration starts a new deployment. The slug cannot change; the disk cannot change once the app is placed."},
	{Name: "app.start", Role: RoleUser, MCP: true, Input: &AppStartInput{},
		Summary: "Start a stopped app in the state it had before it stopped (running or on-request)."},
	{Name: "app.stop", Role: RoleUser, MCP: true, Input: &AppStopInput{},
		Summary: "Stop an app; its data stays."},
	{Name: "app.suspend", Role: RoleAdmin, MCP: true, Input: &AppSuspendInput{},
		Summary: "Suspend (stop and lock) or unsuspend a single app without suspending its owner's account."},
	{Name: "app.deletions", Role: RoleUser, Read: true, Input: &AppDeletionsInput{}, Summary: "List your deletion receipts or read a receipt by immutable app ID."},
	{Name: "app.delete", Role: RoleUser, MCP: true, Input: &AppDeleteInput{}, Summary: "Permanently delete an app after confirming its slug."},
	{Name: "app.archive", Role: RoleUser, Input: &AppArchiveInput{},
		Summary: "Archive an app: it stops running and keeps its retained disk allocation. Its data, secrets and slug stay; app.restore brings it back."},
	{Name: "app.restore", Role: RoleUser, Input: &AppRestoreInput{},
		Summary: "Restore an archived app if placement has capacity."},
	{Name: "secret.list", Role: RoleUser, Read: true, Input: &SecretListInput{},
		Summary: "An app's secrets: name, version, length, when and how each was set. Values are never returned."},
	{Name: "secret.set", Role: RoleUser, MCP: true, Input: &SecretSetInput{}, SecretInput: true,
		Summary: "Set an app secret (an environment variable kept in AWS SSM, never stored, logged or returned) and start a new deployment. Through MCP the value passes through the assistant's conversation: prefer the reader for real secrets."},
	{Name: "secret.delete", Role: RoleUser, MCP: true, Input: &SecretDeleteInput{},
		Summary: "Delete an app secret (every version) and start a new deployment."},
	{Name: "release.list", Role: RoleUser, Read: true, Input: &ReleaseListInput{},
		Summary: "An app's releases (uploaded executables), newest first: id, sha256, size, note, and which one is current."},
	{Name: "app.status", Role: RoleUser, Read: true, Input: &StatusInput{},
		Summary: "An app's runtime status: phase (archived, no_release, unplaced, pending, deploying, staging, starting, running, sleeping, unhealthy, stopped, failed, unknown...), message, current and reported deployment, restarts and last exit code; the node's name for admins."},
	{Name: "node.list", Role: RoleAdmin, Read: true, Input: &NodeListInput{},
		Summary: "Nodes (hosts) by name: state, whether the agent is online, desired_seq, nibrunner's capacity, allocatable and versions, and how many apps each runs."},
	{Name: "node.create", Role: RoleAdmin, MCP: true, Input: &NodeCreateInput{}, OnceResult: true,
		Summary: "Add a node: name (its agent's sign-in identity) and nibrunner's host_id. Returns a generated 40-character password for the agent, shown once."},
	{Name: "node.rotate_secret", Role: RoleAdmin, MCP: true, Input: &NodeRotateSecretInput{}, OnceResult: true,
		Summary: "Replace a node's password (shown once); the old one and the agent's current tokens stop working until it gets the new one."},
	{Name: "node.set_state", Role: RoleAdmin, MCP: true, Input: &NodeSetStateInput{},
		Summary: "Set a node active, draining (keeps its apps, takes no new ones) or disabled (its agent is locked out and its apps stop being updated)."},
	{Name: "node.delete", Role: RoleAdmin, MCP: true, Input: &NodeDeleteInput{},
		Summary: "Permanently remove a disabled, offline node with no placed apps or pending volume deletions/backups after confirming its exact name."},
	{Name: "node.evacuate", Role: RoleAdmin, MCP: true, Input: &NodeEvacuateInput{},
		Summary: "Evacuate all apps from a node (live fenced moves in maintenance mode, or dead-node reassignment in emergency mode after fencing). Pass dry_run:true to preview."},
	{Name: "placement.set", Role: RoleAdmin, MCP: true, Input: &PlacementSetInput{},
		Summary: "Place an app (any account's) on an active node, or move it to another one; its disk size is fixed from the first placement. A moved app stops on the old node, whose copy of its data stays there."},
	{Name: "placement.clear", Role: RoleAdmin, MCP: true, Input: &PlacementClearInput{},
		Summary: "Remove an app's placement: its node stops it and keeps its data."},
	{Name: "usage.get", Role: RoleUser, Read: true, Input: &UsageGetInput{},
		Summary: "An app's S3 usage from the replica bucket's logs: the last 24 hours by hour, the month to date against its soft and hard limits, the latest stored bytes and an estimated cost (an estimate, not a bill)."},
	{Name: "usage.set_limits", Role: RoleAdmin, Input: &UsageSetLimitsInput{},
		Summary: "Override an app's monthly soft usage limits (requests_a, requests_b, bytes_out, stored_bytes; hard limits are ten times these); reset:true returns to the server defaults."},
	{Name: "usage.collect", Role: RoleAdmin, Standalone: true, Input: &UsageCollectInput{},
		Summary: "Run the usage collector once: read new S3 access logs and the latest inventory, update usage, check limits."},
	{Name: "platform_credential.list", Role: RoleAdmin, Read: true, Input: &MeInput{},
		Summary: "The control plane's platform credentials (smtp, dns): version, length, key ARN, who set them and which source is in use. Values are never returned."},
	{Name: "platform_credential.set", Role: RoleAdmin, SecretInput: true, Input: &PlatformCredentialSetInput{},
		Summary: "Store a platform credential encrypted with KMS (smtp: host, port, username, password, from, tls; dns: zone_id, token); it takes effect at once."},
	{Name: "platform_credential.delete", Role: RoleAdmin, Input: &PlatformCredentialNameInput{},
		Summary: "Remove a stored platform credential; the server falls back to its environment configuration."},
	{Name: "catalog.approve", Role: RoleAdmin, MCP: true, Input: &DigestInput{}, Summary: "Admit an exact release digest for inspection."},
	{Name: "catalog.revoke", Role: RoleAdmin, MCP: true, Input: &DigestInput{}, Summary: "Revoke a release digest and stop its managed apps."},
	{Name: "custom_domain.get", Role: RoleUser, Read: true, Input: &CustomDomainGetInput{},
		Summary: "An app's custom domain configuration, required DNS records, validation state, grace deadline and pricing."},
	{Name: "custom_domain.set", Role: RoleUser, MCP: true, Input: &CustomDomainSetInput{},
		Summary: "Attach one custom domain to an app (billed pro-rata from credits at €1/month once active) and return the DNS records to add."},
	{Name: "custom_domain.check", Role: RoleUser, MCP: true, Input: &CustomDomainCheckInput{},
		Summary: "Check DNS propagation and ask Cloudflare for SaaS to revalidate an app's pending custom domain now."},
	{Name: "custom_domain.delete", Role: RoleUser, MCP: true, Input: &CustomDomainDeleteInput{},
		Summary: "Detach and remove an app's custom domain, settling any accrued daily balance and stopping future charges."},
	{Name: "support.diagnostics", Role: RoleUser, Read: true, Input: &SupportDiagnosticsInput{},
		Summary: "Preview the metadata-only diagnostic snapshot that can be attached to a support ticket for an app."},
	{Name: "support.create", Role: RoleUser, MCP: true, Input: &SupportCreateInput{},
		Summary: "Open a support ticket or bug report in Drop, optionally attached to one of your apps with transparent metadata-only diagnostics."},
	{Name: "support.list", Role: RoleUser, Read: true, Input: &SupportListInput{},
		Summary: "List your support tickets newest first; admins can pass all:true to list every account's tickets."},
	{Name: "support.get", Role: RoleUser, Read: true, Input: &SupportGetInput{},
		Summary: "Read one support ticket and its conversation thread (admins also see internal notes and live app context)."},
	{Name: "support.reply", Role: RoleUser, MCP: true, Input: &SupportReplyInput{},
		Summary: "Add a reply to a support ticket (admins can add private internal notes and queue transactional user email notifications)."},
	{Name: "support.update", Role: RoleUser, MCP: true, Input: &SupportUpdateInput{},
		Summary: "Update a support ticket's status or email notification preference."},
	{Name: "incident.list", Role: RoleBuilder, Read: true, Input: &IncidentListInput{},
		Summary: "List detected incidents (admins see platform, catalog, and custom app incidents; builders see incidents for their own custom apps)."},
	{Name: "incident.update", Role: RoleBuilder, MCP: true, Input: &IncidentUpdateInput{},
		Summary: "Update an incident's status (open, acknowledged, resolved). Admins can update any incident; builders can update incidents for their own custom apps."},
	{Name: "wake.status", Role: RoleAdmin, Read: true, Input: &MeInput{},
		Summary: "Read Drop's admin wake_stream_v1 SSE doorbell status and active subscriber counts."},
	{Name: "control_plane.status", Role: RoleAdmin, Read: true, Input: &MeInput{},
		Summary: "Read control-plane health and observability metrics: version, uptime, host RAM and disk, SQLite/WAL sizes, Litestream replica barrier status, realtime SSE/wake clients, and subsystem status."},
	{Name: "wake.token", Role: RoleAdmin, OnceResult: true, Input: &WakeTokenInput{},
		Summary: "Mint or rotate an admin wake_stream_v1 HMAC bearer token (shown once) for /.well-known/drop/wake."},
	{Name: "wake.test", Role: RoleAdmin, Input: &WakeTestInput{},
		Summary: "Ring Drop's admin wake_stream_v1 SSE doorbell for diagnostic testing."},
	{Name: "wake_webhook.status", Role: RoleAdmin, Read: true, Input: &MeInput{},
		Summary: "Read Drop's admin outbound wake webhook status without exposing secrets."},
	{Name: "wake_webhook.set", Role: RoleAdmin, SecretInput: true, Input: &WakeWebhookSetInput{},
		Summary: "Configure Drop's admin outbound wake webhook URL, secret, enabled state, and topics."},
	{Name: "wake_webhook.test", Role: RoleAdmin, Standalone: true, Input: &WakeWebhookTestInput{},
		Summary: "Send a diagnostic test ping to Drop's configured admin wake webhook."},
	{Name: "prefs.get", Role: RoleUser, Read: true, Input: &MeInput{},
		Summary: "Read your saved reader preferences (dismissed help tips)."},
	{Name: "prefs.set", Role: RoleUser, Input: &UserPrefsSetInput{},
		Summary: "Save your reader preferences (dismissed help tips)."},
	{Name: "push.status", Role: RoleUser, Read: true, Input: &MeInput{},
		Summary: "Read Web Push notification status, VAPID public key, available topics, and your registered devices (never exposes subscription keys or endpoint URLs)."},
	{Name: "push.subscribe", Role: RoleUser, MCP: true, SecretInput: true, Input: &PushSubscribeInput{},
		Summary: "Register or update a Web Push notification device subscription and its topics."},
	{Name: "push.unsubscribe", Role: RoleUser, MCP: true, SecretInput: true, Input: &PushUnsubscribeInput{},
		Summary: "Remove one of your registered Web Push notification device subscriptions by id or endpoint."},
	{Name: "push.test", Role: RoleUser, MCP: true, Standalone: true, Input: &PushTestInput{},
		Summary: "Send an immediate test Web Push notification to one or all of your registered devices."},
	{Name: "demo.set_role", Role: RoleUser, MCP: true, Input: &DemoSetRoleInput{},
		Summary: "Switch your Enterprise Demo sandbox role between user, developer and admin without ending your session."},
}

func init() {
	seen := map[string]bool{}
	for _, s := range specs {
		if !opName.MatchString(s.Name) || seen[s.Name] || (s.Role != RoleUser && s.Role != RoleAdmin && s.Role != RoleBuilder) || s.Input == nil || s.Summary == "" || (s.Read && (s.SecretInput || s.MCP || s.Standalone)) || (s.Standalone && (s.SecretInput || s.OnceResult)) {
			panic(fmt.Sprintf("dropapi: invalid operation spec %q", s.Name))
		}
		seen[s.Name] = true
	}
}

// Specs returns a copy of the registry.
func Specs() []Spec { return append([]Spec(nil), specs...) }

// Lookup returns the spec of an operation name.
func Lookup(name string) (Spec, bool) {
	for _, s := range specs {
		if s.Name == name {
			return s, true
		}
	}
	return Spec{}, false
}

// Allows reports whether a hosted account may call this operation.
func (s Spec) Allows(role Role) bool {
	if role == RoleBuilder && s.Role == RoleUser {
		return true
	}
	if role == RoleAdmin && s.Role == RoleUser {
		return s.Read || s.Name == "app.delete" || s.Name == "support.reply" || s.Name == "support.update" || s.Name == "prefs.set" || s.Name == "push.subscribe" || s.Name == "push.unsubscribe" || s.Name == "push.test" || s.Name == "demo.set_role"
	}
	if role == RoleAdmin && (s.Name == "incident.list" || s.Name == "incident.update") {
		return true
	}
	return role == s.Role
}

// DemoAdminBlockedOp reports whether an operation is blocked for non-owner
// demo_admin accounts in Enterprise Demo Mode (infrastructure, credentials,
// global auth boundary, webhooks, and global billing settings remain owner-only).
func DemoAdminBlockedOp(op string) bool {
	switch op {
	case "node.create",
		"node.delete",
		"node.evacuate",
		"node.rotate_secret",
		"node.set_state",
		"platform_credential.list",
		"platform_credential.set",
		"platform_credential.delete",
		"waitlist.configure",
		"wake.token",
		"wake_webhook.set",
		"wake_webhook.test",
		"billing.reconcile_polar",
		"billing.configure",
		"usage.collect":
		return true
	default:
		return false
	}
}

// MeteredBlockedOp reports whether an operation belongs exclusively to prepaid
// customer wallets / Polar checkout and is therefore disabled in metered
// Enterprise mode.
func MeteredBlockedOp(op string) bool {
	switch op {
	case "billing.buy",
		"billing.checkout",
		"billing.withdraw",
		"billing.portal",
		"billing.adjust",
		"billing.reconcile_polar":
		return true
	default:
		return false
	}
}

// PrivateOwnerWrite identifies shared lifecycle handlers available to a
// developer managing a custom workspace through the official catalog interface.
func (s Spec) PrivateOwnerWrite() bool {
	switch s.Name {
	case "app.set", "app.start", "app.stop", "secret.set", "secret.delete",
		"custom_domain.set", "custom_domain.check", "custom_domain.delete":
		return true
	default:
		return false
	}
}

// MCPWriteNames returns the operations drop_write offers a role, in registry
// order: those with MCP set that the role may call.
func MCPWriteNames(role Role) []string {
	var names []string
	for _, s := range specs {
		if s.MCP && s.Allows(role) {
			names = append(names, s.Name)
		}
	}
	return names
}

// Names returns the operation names a role may call, sorted.
func Names(role Role) []string {
	var names []string
	for _, s := range specs {
		if s.Allows(role) {
			names = append(names, s.Name)
		}
	}
	sort.Strings(names)
	return names
}

// Error is the body of every failed call, with the HTTP status. Code is a
// stable machine-readable reason; Message is for people; Data holds details
// such as the invalid field. It keeps PocketBase's {status, message, data}
// shape, so clients that read message work unchanged.
type Error struct {
	Status  int            `json:"status"`
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func (e *Error) Error() string { return e.Message }

// Error codes. Statuses: 400 invalid_input, unknown_op, invalid_request,
// invalid_idempotency_key; 401 unauthenticated; 403 forbidden, suspended;
// 404 not_found; 409 conflict codes; 500 internal; 502 secret_store_failed;
// 503 secrets_unavailable, replica_unavailable.
const (
	CodeInvalidRequest        = "invalid_request"
	CodeInvalidInput          = "invalid_input"
	CodeUnknownOp             = "unknown_op"
	CodeUnauthenticated       = "unauthenticated"
	CodeForbidden             = "forbidden"
	CodeSuspended             = "suspended"
	CodeNotFound              = "not_found"
	CodeInvalidIdempotencyKey = "invalid_idempotency_key"
	CodeIdempotencyConflict   = "idempotency_conflict"
	CodeIdempotencyNoResult   = "idempotency_result_unavailable"
	CodeAccountExists         = "account_exists"
	CodeInviteExists          = "invite_exists"
	CodeInviteClosed          = "invite_closed"
	CodeQuotaExceeded         = "quota_exceeded"
	CodeAppLimitReached       = "app_limit_reached"
	CodeSlugTaken             = "slug_taken"
	CodeAppArchived           = "app_archived"
	CodeAppNotArchived        = "app_not_archived"
	CodeAppSuspended          = "app_suspended"
	CodeDeploymentLimit       = "deployment_limit"
	CodeSecretsUnavailable    = "secrets_unavailable"
	CodeSecretStoreFailed     = "secret_store_failed"
	CodeReplicaUnavailable    = "replica_unavailable"
	CodeInternal              = "internal"
	CodeUsageCollectFailed    = "usage_collect_failed"
)

type WaitlistSettings struct {
	Enabled bool `db:"enabled" json:"enabled"`
}

type WaitlistConfigureInput struct {
	Enabled *bool `json:"enabled"`
}

type WaitlistListInput struct {
	Search string `json:"search,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}
type WaitlistID struct {
	ID string `json:"id"`
}

type WaitlistInvite struct {
	ID   string `json:"id"`
	Role Role   `json:"role,omitempty"`
}
