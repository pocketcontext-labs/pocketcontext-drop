import { pb } from "./api";

// Drop's operations (POST /api/drop/op, internal/dropapi). Every write goes
// through this one route; the server checks the account, its role and the
// input. OPS lists every operation name in the server's registry, in its
// order: internal/dropapi's TestReaderKnowsEveryOperation compares them.
export const OPS = [
  "backup.list",
  "backup.configure",
  "backup.create",
  "backup.restore",
  "backup.job_cancel",
  "backup.delete",
  "backup.import_begin",
  "backup.import_apply",
  "backup.download_link",
  "schedule.list",
  "schedule.create",
  "schedule.update",
  "schedule.delete",
  "schedule.run",
  "inbox.list",
  "inbox.sync",
  "inbox.act",
  "identity.authorize",
  "catalog.list",
  "catalog.apps",
  "catalog.releases",
  "catalog.upload",
  "catalog.archive",
  "catalog.submissions",
  "builder.submit",
  "catalog.publish",
  "catalog.listing_set",
  "catalog.listings_import",
  "catalog.upgrade_app",
  "catalog.install",
  "app.resize",
  "app.upgrade",
  "user.directory",
  "app.directory",

  "billing.accounts",
  "billing.get",
  "builder.build_upload",
  "builder.build_complete",
  "builder.build_status",
  "builder.build_import",
  "builder.build_create",
  "builder.upload_link",
  "builder.upload_complete",
  "builder.deploy",
  "billing.buy",
  "billing.checkout",
  "billing.withdraw",
  "billing.portal",
  "billing.adjust",
  "billing.reconcile_polar",
  "billing.configure",
  "me",
  "event.list",
  "user.list",
  "user.set",
  "waitlist.settings",
  "waitlist.configure",
  "waitlist.list",
  "waitlist.invite",
  "waitlist.resend",
  "waitlist.revoke",
  "invite.create",
  "invite.list",
  "invite.revoke",
  "app.list",
  "app.get",
  "app.rename",
  "app.set",
  "app.start",
  "app.stop",
  "app.suspend",
  "app.deletions",
  "app.delete",
  "app.archive",
  "app.restore",
  "secret.list",
  "secret.set",
  "secret.delete",
  "release.list",
  "app.status",
  "node.list",
  "node.create",
  "node.rotate_secret",
  "node.set_state",
  "node.delete",
  "node.evacuate",
  "placement.set",
  "placement.clear",
  "usage.get",
  "usage.set_limits",
  "usage.collect",
  "platform_credential.list",
  "platform_credential.set",
  "platform_credential.delete",
  "catalog.approve",
  "catalog.revoke",
  "custom_domain.get",
  "custom_domain.set",
  "custom_domain.check",
  "custom_domain.delete",
  "support.diagnostics",
  "support.create",
  "support.list",
  "support.get",
  "support.reply",
  "support.update",
  "incident.list",
  "incident.update",
  "wake.status",
  "control_plane.status",
  "wake.token",
  "wake.test",
  "wake_webhook.status",
  "wake_webhook.set",
  "wake_webhook.test",
  "prefs.get",
  "prefs.set",
  "push.status",
  "push.subscribe",
  "push.unsubscribe",
  "push.test",
  "demo.set_role",
] as const;
export type Op = (typeof OPS)[number];

export type Role = "admin" | "builder" | "user";
export type Edition = "standard" | "enterprise" | "enterprise_demo";
export type BillingMode = "prepaid" | "metered";
export interface MeCredits {
  balance: number;
  available: number;
  overdraft_limit: number;
  euro_micros_per_credit: number;
  daily_cost: number;
  awake_rate: number;
  active_rate: number;
  usage_today?: number;
  usage_30d?: number;
  usage_total?: number;
  blocked?: boolean;
  apps_count?: number;
  app_limit?: number;
  unfunded_app_limit?: number;
  funded_app_limit?: number;
  app_limit_reached?: boolean;
  app_limit_message?: string;
  app_limit_next_step?: "add_credits" | "delete_app";
  min_top_up_label?: string;
}
export interface MeBadges {
  support_open?: number;
  support_waiting_on_user?: number;
  incidents_open?: number;
  inbox_open?: number;
}
export interface EnterpriseDemoInfo {
  enabled: boolean;
  can_switch_role: boolean;
  demo_admin?: boolean;
  domains?: string[];
  org_name?: string;
}
export interface DemoSetRoleResult {
  role: Role;
  previous_role: Role;
  me: Me;
}
export interface Me {
  app_domain?: string;
  edition?: Edition;
  org_name?: string;
  billing_mode?: BillingMode;
  credits?: MeCredits;
  badges?: MeBadges;
  hidden_help?: string[];
  enterprise_demo?: EnterpriseDemoInfo;
  hosted?: boolean;
  id: string;
  email: string;
  role: Role;
  admin: boolean;
  owner: boolean;
}
export interface User {
  id: string;
  email: string;
  role: Role;
  suspended: boolean;
  owner: boolean;
  signed_in: boolean;
  invited_by: string;
  created: string;
  unfunded_app_limit?: number;
  funded_app_limit?: number;
}
export type InviteState = "open" | "used" | "revoked" | "expired";
export interface Invite {
  id: string;
  email: string;
  role: Role;
  state: InviteState;
  invited_by: string;
  expires_at: string;
  used_at: string;
  used_by: string;
  revoked_at: string;
  created: string;
}

export type AppKind = "ordinary" | "managed";
export type DesiredState = "running" | "on-request" | "stopped";
export type HealthKind = "tcp" | "http";
/** An app (internal/dropapi App). Env holds plain values only. */
export interface App {
  developer_private?: boolean;
  private_tiered?: boolean;
  minimum_multiplier?: number;
  installed_version?: string;
  identity_login_path?: string;
  product?: string;
  kind: AppKind;
  target_sha256?: string;
  crew_owner_email?: string;
  sign_in_email_enabled: boolean;
  id: string;
  name: string;
  slug: string;
  owner: string;
  owner_email: string;
  nib_app_id: string;
  volume_id: string;
  hostname: string;
  desired_state: DesiredState;
  idle_timeout_ms: number;
  vcpu: number;
  memory_mib: number;
  disk_mib: number;
  disk_resize_supported?: boolean;
  backup_supported?: boolean;
  custom_domain_supported?: boolean;
  custom_domain?: CustomDomainSummary;
  custom_domain_notice?: string;
  custom_domain_placeholder?: string;
  restoring?: boolean;
  cron_supported?: boolean;
  action_inbox_supported?: boolean;
  inbox_open_count?: number;
  disk_resize?: {
    multiplier: number;
    outcome: "pending" | "refused";
    auto?: boolean;
    from_multiplier?: number;
    used_percent?: number;
  };
  auto_resize?: {
    from_multiplier: number;
    to_multiplier: number;
    used_percent: number;
    at: number;
  };
  volume_usage?: {
    total_bytes: number;
    used_bytes: number;
    measured_at: string;
  };
  http_port: number;
  hook_port: number;
  executable_name: string;
  args: string[];
  env: Record<string, string>;
  health_kind: HealthKind;
  health_path: string;
  deployment_seq: number;
  deployment_id: string;
  /** The id of the release the app runs; empty before its first deploy. */
  current_release: string;
  /** True once the app has been placed on a node: the disk size is fixed. */
  disk_locked: boolean;
  archived: boolean;
  archived_at: string;
  admin_suspended?: boolean;
  admin_suspended_reason?: string;
  admin_suspended_at?: string;
  admin_suspended_by?: string;
  created: string;
  updated: string;
  /** A Crew app's Litestream sync interval, such as "1s". */
  replica_sync_interval?: string;
}
export interface Quota {
  used: number;
  limit: number;
  unlimited: boolean;
}
/** A secret's name and metadata; the value is never returned. */
export interface Secret {
  name: string;
  version: number;
  length: number;
  set_via: "ui" | "mcp";
  updated_by: string;
  updated: string;
}
/** The settings app.set takes (env as {set, unset}). */
export interface AppSettings {
  desired_state?: DesiredState;
  idle_timeout_ms?: number;
  vcpu?: number;
  memory_mib?: number;
  disk_mib?: number;
  http_port?: number;
  hook_port?: number;
  executable_name?: string;
  args?: string[];
  health_kind?: HealthKind;
  health_path?: string;
}

/** An uploaded executable of an app (internal/dropapi Release). */
export interface Release {
  archive_sha256?: string;
  executable_sha256?: string;
  executable_path?: string;
  id: string;
  app: string;
  sha256: string;
  size_bytes: number;
  s3_key: string;
  note: string;
  created_by: string;
  created: string;
  current: boolean;
}
/** A short-lived direct PUT request to object storage (S3 presigned URL). */
export interface PresignedUpload {
  url: string;
  method: "PUT";
  headers?: Record<string, string>;
}
/** A one-time upload link: one PUT (or chunked Content-Range PUT sequence) to `path` before `expires_at`. */
export interface UploadLink {
  url: string;
  path: string;
  method: "PUT";
  max_bytes: number;
  single_max_bytes?: number;
  chunk_bytes?: number;
  upload_id?: string;
  direct_upload?: PresignedUpload;
  expires_at: string;
  activate: boolean;
  example: string;
}
/** Latest inspected custom executable cached for the builder. */
export interface InspectedBuild {
  product: string;
  version: string;
  sha256: string;
  size_bytes: number;
  minimum_multiplier: number;
  inspected_at: string;
  expires_at: string;
}
/** Status of a developer's one-time custom build upload and inspection cache. */
export interface PrivateBuildStatus {
  pending_upload: boolean;
  build?: InspectedBuild;
}
/** The answer of a successful upload. */
export interface UploadResult {
  release: Release;
  created: boolean;
  deployed: boolean;
  deployment_id: string;
}
export type NodeState = "active" | "draining" | "disabled";
/** Host capacity headroom and refusal signals (internal/dropapi NodePressure). */
export interface NodePressure {
  memory_peak_mib?: number;
  memory_capacity_mib?: number;
  memory_peak_percent: number;
  memory_available_mib?: number;
  disk_used_mib?: number;
  disk_capacity_mib?: number;
  disk_used_percent: number;
  disk_reserved_mib: number;
  slots_used?: number;
  slots_total?: number;
  slots_percent?: number;
  wake_refusals_24h?: number;
  start_refusals_24h?: number;
}
/** A node (host) as admins see it (internal/dropapi Node). */
export interface DropNode {
  memory_history_end?: number;
  memory_history?: { at: number; used_mib: number; committed_mib?: number; running_vms: number }[];
  id: string;
  name: string;
  host_id: string;
  ec2_instance_id: string;
  private_ip: string;
  state: NodeState;
  desired_seq: number;
  online: boolean;
  last_heartbeat: string;
  last_report_at: string;
  host_state: string;
  agent_version: string;
  accepted_revision: string;
  boot_id?: string;
  last_boot_changed_at?: string;
  capacity: Record<string, unknown>;
  allocatable: Record<string, unknown>;
  versions: Record<string, unknown>;
  pressure?: NodePressure;
  tunnel_id: string;
  apps: number;
  created: string;
}
/** A node's agent password, shown once (node.create, node.rotate_secret). */
export interface NodeSecret {
  node: DropNode;
  password: string;
  identity: string;
  collection: string;
}
export interface NodeEvacuateInput {
  node: string;
  target_node?: string;
  dry_run?: boolean;
  emergency?: boolean;
  confirm_node?: string;
  confirm_fenced?: boolean;
}
export interface NodeEvacuateItem {
  app: string;
  slug: string;
  action: string;
  target_node?: string;
  target_node_name?: string;
  move_seq?: number;
  reason?: string;
}
export interface NodeEvacuateSummary {
  total: number;
  moving: number;
  moved: number;
  reassigned: number;
  cleared_archived: number;
  skipped: number;
}
export interface NodeEvacuateResult {
  node: string;
  node_name: string;
  node_state: NodeState;
  mode: "maintenance" | "emergency";
  dry_run: boolean;
  drained?: boolean;
  summary: NodeEvacuateSummary;
  items: NodeEvacuateItem[];
}
/** An app's runtime status (internal/dropapi Status). */
export interface AppStatus {
  url_ready?: boolean;
  restoring?: boolean;
  app: string;
  phase: string;
  message: string;
  desired_state: DesiredState;
  deployment_id: string;
  reported_deployment_id: string;
  hostname: string;
  placed: boolean;
  /** The node's name, for admins only. */
  node?: string;
  restart_count: number;
  last_exit_code: number | null;
  last_hook?: { event: string; outcome: string; time: string; duration_ms: number };
  converged_at: string;
  observed_at: string;
  last_seen: string;
  /** True while the app moves to another node (admins also see where). */
  moving?: boolean;
  moving_to?: string;
  move_deadline?: string;
  memory?: AppMemorySummary;
}

/** The largest release (512 MiB, dropapi.MaxReleaseBytes). */
export const MAX_RELEASE_BYTES = 512 * 1024 * 1024;
/** The largest single unchunked HTTP PUT through the control plane (90 MiB, dropapi.MaxSingleUploadBytes). */
export const MAX_SINGLE_UPLOAD_BYTES = 90 * 1024 * 1024;
/** Default chunk size for same-origin Content-Range uploads (16 MiB, dropapi.ReleaseChunkBytes). */
export const DEFAULT_UPLOAD_CHUNK_BYTES = 16 * 1024 * 1024;

/** The first bytes of a file (FileReader works in every browser and in tests). */
function readStart(file: Blob, bytes: number): Promise<Uint8Array> {
  if (typeof file.arrayBuffer === "function") {
    return file.slice(0, bytes).arrayBuffer().then(buffer => new Uint8Array(buffer));
  }
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer));
    reader.onerror = () => reject(new Error("The app file could not be read."));
    reader.readAsArrayBuffer(file.slice(0, bytes));
  });
}

/**
 * Why a file cannot be a release, or "" (dropapi.ReleaseHeaderProblem): a
 * 64-bit little-endian x86-64 ELF executable of at most `max` bytes. The
 * server checks again; this only fails fast.
 */
export async function releaseFileProblem(
  file: Blob,
  max = MAX_RELEASE_BYTES,
): Promise<string> {
  if (file.size === 0) return "The app file is empty.";
  if (file.size > max)
    return `The app file is ${(file.size / 1048576).toFixed(1)} MiB. The limit is ${Math.floor(max / 1048576)} MiB.`;
  const h = await readStart(file, 64);
  const want =
    "Choose a Linux (amd64) ELF executable as the app file";
  if (h.length < 64 || h[0] !== 0x7f || h[1] !== 0x45 || h[2] !== 0x4c || h[3] !== 0x46)
    return `${want}. This file is not an ELF executable.`;
  if (h[4] !== 2 || h[5] !== 1 || h[6] !== 1)
    return `${want}. This ELF file is not 64-bit little-endian.`;
  if (h[7] !== 0 && h[7] !== 3)
    return `${want}. This ELF file is for another operating system.`;
  const type = h[16] | (h[17] << 8);
  if (type !== 2 && type !== 3)
    return `${want}. This ELF file is not an executable.`;
  const machine = h[18] | (h[19] << 8);
  if (machine !== 0x3e) {
    const arch =
      { 0xb7: "arm64", 0x03: "386", 0xf3: "riscv64" }[machine] ??
      "another architecture";
    return `${want}. This one is built for ${arch}.`;
  }
  return "";
}

/** The error body of a failed operation: a stable code and a message. */
export class OpError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly field?: string,
    readonly requestId?: string,
  ) {
    super(message);
  }
}

export interface BillingCheckout {
  checkout_id: string;
  checkout_url: string;
  pack: string;
  amount_cents: number;
  currency: string;
  environment: string;
}

/** Start a Polar hosted checkout session for a prepaid credit pack. */
export async function createBillingCheckout(pack = "5eur"): Promise<BillingCheckout> {
  return op<BillingCheckout>("billing.checkout", { pack });
}

/** Call one operation and return its result. */
export async function op<T>(name: Op, input: object = {}, idempotencyKey?: string): Promise<T> {
  try {
    const body = await pb.send<{ result: T }>("/api/drop/op", {
      method: "POST",
      body: { op: name, input, ...(idempotencyKey && { idempotency_key: idempotencyKey }) },
    });
    return body.result;
  } catch (error) {
    const e = error as {
      status?: number;
      response?: { code?: unknown; message?: unknown; data?: { field?: unknown; request_id?: unknown } };
    };
    const message =
      typeof e.response?.message === "string" && e.response.message
        ? e.response.message
        : "Something went wrong. Please retry.";
    const field =
      typeof e.response?.data?.field === "string" && e.response.data.field
        ? e.response.data.field
        : undefined;
    const requestId =
      typeof e.response?.data?.request_id === "string" && e.response.data.request_id
        ? e.response.data.request_id
        : undefined;
    throw new OpError(
      e.status ?? 0,
      typeof e.response?.code === "string" ? e.response.code : "",
      message,
      field,
      requestId,
    );
  }
}

/** The signed-in account. */
async function me(): Promise<Me> {
  return op<Me>("me");
}
async function setUser(
  user: string,
  change: {
    role?: Role;
    suspended?: boolean;
    unfunded_app_limit?: number;
    funded_app_limit?: number;
  },
): Promise<User> {
  return (await op<{ user: User }>("user.set", { user, ...change })).user;
}
async function createInvite(input: {
  email: string;
  role: Role;
  expires_days?: number;
}): Promise<{ invite: Invite; sign_in_url: string }> {
  return op("invite.create", input);
}
async function revokeInvite(invite: string): Promise<Invite> {
  return (await op<{ invite: Invite }>("invite.revoke", { invite })).invite;
}

async function listApps(): Promise<{ apps: App[]; quota: Quota; has_more: boolean }> {
  return op("app.list", { include_archived: true, limit: 500 });
}
export interface CustomDomainSummary {
  hostname: string;
  state: "pending" | "active" | "paused" | "failed" | "deleting";
  grace_until?: number;
}
export interface CustomDomainDNSRecord {
  type: string;
  name: string;
  relative_name?: string;
  target: string;
  purpose: string;
  verified?: boolean;
  observed?: string;
}
export interface DNSProviderInfo {
  id: string;
  name: string;
  supports_apex_cname: boolean;
  proxy_note?: string;
  apex_note?: string;
  nameservers?: string[];
}
export interface CustomDomainDetail {
  id: string;
  app: string;
  hostname: string;
  apex_domain?: string;
  is_apex?: boolean;
  state: "pending" | "active" | "paused" | "failed" | "deleting";
  dcv_method: "txt" | "http";
  cname_target: string;
  dcv_target?: string;
  cf_status?: string;
  ssl_status?: string;
  edge_errors?: string[];
  required_records: CustomDomainDNSRecord[];
  dns_provider?: DNSProviderInfo;
  dns_setup_prompt?: string;
  created: number;
  activated_at?: number;
  billed_through?: number;
  grace_until?: number;
  daily_microcredits: number;
}
export interface CustomDomainView {
  domain: CustomDomainDetail | null;
  supported: boolean;
  unsupported_reason?: string;
  provider_available: boolean;
  provider_mode: "cloudflare" | "dev_fake" | "unavailable";
  cname_target?: string;
  daily_microcredits: number;
  grace_days: number;
  notice?: string;
  placeholder?: string;
}

export interface CatalogListing {
  product: string;
  display_name?: string;
  category?: string;
  tagline?: string;
  description?: string;
  highlights?: string[];
  docs_url?: string;
  icon?: string;
  badge?: string;
  sort_order: number;
  create_notice?: string;
  custom_domain_notice?: string;
  custom_domain_placeholder?: string;
  public_deeplink: boolean;
  updated_at?: number;
  updated_by?: string;
}

export interface CatalogListingDefaults {
  display_name?: string;
  summary?: string;
}

export interface CatalogListingResolved {
  product: string;
  display_name: string;
  category: string;
  tagline?: string;
  description: string;
  highlights?: string[];
  docs_url?: string;
  icon: string;
  badge?: string;
  sort_order: number;
  create_notice?: string;
  custom_domain_notice?: string;
  custom_domain_placeholder?: string;
  public_deeplink: boolean;
}

export interface CatalogListingSetInput {
  product: string;
  display_name?: string;
  category?: string;
  tagline?: string;
  description?: string;
  highlights?: string[];
  docs_url?: string;
  icon?: string;
  badge?: string;
  sort_order?: number;
  create_notice?: string;
  custom_domain_notice?: string;
  custom_domain_placeholder?: string;
  public_deeplink?: boolean;
  reset?: boolean;
}

export interface CatalogListingsImportInput {
  schema?: string;
  listings: CatalogListingSetInput[];
  only_existing?: boolean;
  overwrite?: boolean;
}

export interface CatalogListingsImportResult {
  schema: string;
  applied: string[];
  skipped: { product: string; reason: string }[];
  applied_count: number;
  skipped_count: number;
}
export interface AppCreditSummary {
  compute: number;
  s3: number;
  live_s3_today?: number;
  backup_storage: number;
  custom_domain?: number;
  total: number;
  euro_micros_per_credit: number;
}
export interface AppS3Summary {
  month: string;
  stored_bytes: number;
  current_bytes: number;
  noncurrent_bytes: number;
  inventory_day?: string;
  bytes_in: number;
  bytes_out: number;
  class_a: number;
  class_b: number;
  live_bytes_in_today?: number;
  live_bytes_out_today?: number;
  metered: boolean;
}
export type MemoryRightsizingStatus =
  | "upsize"
  | "downsize"
  | "right_sized"
  | "insufficient_data";

export interface AppMemoryRecommendation {
  status: MemoryRightsizingStatus;
  current_tier: number;
  recommended_tier?: number;
  savings_credits_per_hour?: number;
  reason: string;
  manifest_tier_hint?: number;
  manifest_note?: string;
}

export interface AppMemoryHour {
  hour: string;
  tier_multiplier: number;
  limit_mib: number;
  peak_mib: number;
  avg_mib: number;
  active_sample_seconds: number;
  oom_kills: number;
  thrash_kills: number;
  major_faults: number;
}

export interface AppMemorySummary {
  window_days: number;
  current_mib: number;
  peak_mib: number;
  limit_mib: number;
  peak_percent: number;
  oom_kills: number;
  thrash_kills: number;
  major_faults: number;
  active_sample_seconds: number;
  observed_hours: number;
  measured_at?: string;
  recommendation: AppMemoryRecommendation;
  hourly?: AppMemoryHour[];
}

export interface DeletionReceipt { app: string; slug: string; completed: boolean; waiting_nodes: number }
export interface AppDetail {
  app: App;
  secrets: Secret[];
  credits?: AppCreditSummary;
  s3_summary?: AppS3Summary;
  memory?: AppMemorySummary;
  deletion_inventory?: { release_count: number; replica_mode: "enabled" | "local" | "none" };
}
async function getApp(app: string, inventory = false): Promise<AppDetail> {
  return op("app.get", inventory ? { app, deletion_inventory: true } : { app });
}
async function renameApp(app: string, name: string): Promise<App> {
  return (await op<{ app: App }>("app.rename", { app, name })).app;
}
async function setApp(
  app: string,
  change: AppSettings & {
    sign_in_email_enabled?: boolean;
    name?: string;
    env?: { set?: Record<string, string>; unset?: string[] };
  },
): Promise<{ app: App; deployment_bumped: boolean }> {
  return op("app.set", { app, ...change });
}
type AppAction = "app.start" | "app.stop" | "app.archive" | "app.restore";
async function appAction(action: AppAction, app: string): Promise<App> {
  return (await op<{ app: App }>(action, { app })).app;
}
async function setSecret(
  app: string,
  name: string,
  value: string,
): Promise<{ secret: Secret; deployment_id: string }> {
  return op("secret.set", { app, name, value });
}
async function deleteSecret(
  app: string,
  name: string,
): Promise<{ deleted: string; deployment_id: string }> {
  return op("secret.delete", { app, name });
}

async function listReleases(
  app: string,
): Promise<{ releases: Release[]; current_release: string; has_more: boolean }> {
  return op("release.list", { app, limit: 100 });
}
/**
 * Upload a file in sequential Content-Range PUT chunks (16 MiB each by default)
 * so binaries larger than Cloudflare's 100 MB request cap upload cleanly through
 * the same-origin upload route with automatic retry and offset resume.
 */
export async function uploadChunked<T>(
  path: string,
  file: Blob,
  onProgress: (loaded: number, total: number) => void,
  chunkBytes = DEFAULT_UPLOAD_CHUNK_BYTES,
  options?: { credentials?: RequestCredentials; redirect?: RequestRedirect },
): Promise<T> {
  const url = pb.buildURL(path);
  const step = Math.max(1, Math.min(chunkBytes, MAX_SINGLE_UPLOAD_BYTES));
  let resumedCount = 0;
  for (let offset = 0; offset < file.size; ) {
    const end = Math.min(offset + step, file.size);
    const chunk = file.slice(offset, end);
    let res: Response | null = null;
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        res = await fetch(url, {
          method: "PUT",
          headers: {
            "Content-Type": "application/octet-stream",
            "Content-Range": `bytes ${offset}-${end - 1}/${file.size}`,
          },
          body: chunk,
          ...(options?.credentials && { credentials: options.credentials }),
          ...(options?.redirect && { redirect: options.redirect }),
        });
        if (res.status === 429 && attempt < 2) {
          const retryAfter = Number(res.headers.get("Retry-After")) || 2;
          await new Promise((r) => setTimeout(r, Math.min(retryAfter, 10) * 1000));
          continue;
        }
        if (res.status < 500 || attempt === 2) break;
      } catch {
        if (attempt === 2) {
          throw new OpError(0, "", "The upload failed. Check your connection and retry.");
        }
      }
      await new Promise((r) => setTimeout(r, (attempt + 1) * 750));
    }
    if (!res) {
      throw new OpError(0, "", "The upload failed. Check your connection and retry.");
    }
    let body: { code?: unknown; message?: unknown; data?: { received_bytes?: unknown } } = {};
    try {
      body = (await res.json()) as typeof body;
    } catch {
      // Proxy or non-JSON error body.
    }
    if (res.status === 409 && body.code === "upload_offset_mismatch" && resumedCount < 5) {
      const serverOffset = typeof body.data?.received_bytes === "number" ? body.data.received_bytes : -1;
      if (serverOffset >= 0 && serverOffset <= file.size) {
        resumedCount += 1;
        offset = serverOffset;
        onProgress(offset, file.size);
        continue;
      }
    }
    if (!res.ok) {
      throw new OpError(
        res.status,
        typeof body.code === "string" ? body.code : "",
        typeof body.message === "string" && body.message
          ? body.message
          : res.status === 413
            ? "The file is larger than the server or its proxy accepts."
            : `The upload failed (HTTP ${res.status}). Please retry.`,
      );
    }
    offset = end;
    onProgress(offset, file.size);
    if (offset >= file.size) {
      return body as unknown as T;
    }
  }
  throw new OpError(0, "", "The upload did not complete. Please retry.");
}

/**
 * PUT a file to an upload link's path, reporting progress. Uses a single PUT
 * for files up to DEFAULT_UPLOAD_CHUNK_BYTES (16 MiB) and automatic sequential
 * Content-Range chunks for larger binaries (up to 512 MiB through Cloudflare).
 */
function uploadRelease(
  path: string,
  file: Blob,
  onProgress: (loaded: number, total: number) => void,
  chunkBytes = DEFAULT_UPLOAD_CHUNK_BYTES,
): Promise<UploadResult> {
  if (file.size > chunkBytes || file.size > MAX_SINGLE_UPLOAD_BYTES) {
    return uploadChunked<UploadResult>(path, file, onProgress, chunkBytes).then((body) => {
      if (body && body.release) return body;
      throw new OpError(0, "", "The upload returned an unexpected response. Please retry.");
    });
  }
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open("PUT", pb.buildURL(path));
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable) onProgress(event.loaded, event.total);
    };
    xhr.onload = () => {
      let body: { code?: unknown; message?: unknown } & Partial<UploadResult> = {};
      try {
        body = JSON.parse(xhr.responseText) as typeof body;
      } catch {
        // Not JSON: a proxy's own error page.
      }
      if (xhr.status === 200 && body.release) {
        resolve(body as UploadResult);
        return;
      }
      reject(
        new OpError(
          xhr.status,
          typeof body.code === "string" ? body.code : "",
          typeof body.message === "string" && body.message
            ? body.message
            : xhr.status === 413
              ? "The file is larger than the server or its proxy accepts."
              : `The upload failed (HTTP ${xhr.status}). Please retry.`,
        ),
      );
    };
    xhr.onerror = () =>
      reject(new OpError(0, "", "The upload failed. Check your connection and retry."));
    xhr.send(file);
  });
}

export interface EventEntry {
  id: string;
  action: string;
  actor: string;
  actor_email: string;
  app: string;
  subject_user: string;
  detail: Record<string, unknown>;
  created: string;
}

async function appStatus(app: string, verifyUrl = false): Promise<AppStatus> {
  return op("app.status", { app, ...(verifyUrl && { verify_url: true }) });
}
async function listEvents(app: string, limit = 30): Promise<{ events: EventEntry[]; has_more: boolean }> {
  return op("event.list", { app, limit });
}
async function listNodes(): Promise<DropNode[]> {
  return (await op<{ nodes: DropNode[] }>("node.list", { limit: 500 })).nodes;
}
async function createNode(input: {
  name: string;
  host_id: string;
  ec2_instance_id?: string;
  private_ip?: string;
}): Promise<NodeSecret> {
  return op("node.create", input);
}
async function rotateNodeSecret(node: string): Promise<NodeSecret> {
  return op("node.rotate_secret", { node });
}
async function setNodeState(node: string, state: NodeState): Promise<DropNode> {
  return (await op<{ node: DropNode }>("node.set_state", { node, state })).node;
}
async function placeApp(
  app: string,
  node: string,
): Promise<{ moved: boolean; moving?: boolean; previous_node?: string }> {
  return op("placement.set", { app, node });
}
/** One app's S3 usage counts (internal/usage Counts). */
export interface UsageCounts {
  class_a: number;
  class_b: number;
  deletes: number;
  bytes_in: number;
  bytes_out: number;
  status_4xx: number;
  status_5xx: number;
  denied: number;
}
export type UsageMetric = "requests_a" | "requests_b" | "bytes_out" | "stored_bytes";
export interface UsageLimit {
  metric: UsageMetric;
  label: string;
  value: number;
  soft: number;
  hard: number;
  level: "ok" | "soft" | "hard";
}
/** The answer of usage.get. */
export interface Usage {
  app: string;
  month: string;
  hourly: (UsageCounts & { hour: string })[];
  budget_refusals?: number;
  month_to_date: UsageCounts;
  stored: {
    day: string;
    current_bytes: number;
    noncurrent_bytes: number;
    objects: number;
    versions: number;
  } | null;
  limits: UsageLimit[];
  limits_override: Record<string, number>;
  credit_estimate?: {
    class_a: number;
    class_b: number;
    egress: number;
    storage: number;
    total: number;
  };
  live_today?: {
    day: string;
    class_a: number;
    class_b: number;
    bytes_out: number;
    stored_bytes: number;
    estimated_microcredits: number;
    updated_at?: number;
  };
  estimate_note: string;
  exceeded: { metric: string; level: string; stopped: boolean; message: string; created: string }[];
  metered: boolean;
  memory?: AppMemorySummary;
}
async function getUsage(app: string): Promise<Usage> {
  return op("usage.get", { app });
}
async function setUsageLimits(
  app: string,
  limits: { requests_a?: number; requests_b?: number; bytes_out?: number; stored_bytes?: number; reset?: boolean },
): Promise<unknown> {
  return op("usage.set_limits", { app, ...limits });
}

async function clearPlacement(app: string): Promise<{ cleared_node: string }> {
  return op("placement.clear", { app });
}

export interface WaitlistEntry {
  id: string;
  email: string;
  verified_at: string;
  invited_at: string;
  expires_at: string;
  activated_at: string;
  state: "waiting" | "open" | "used" | "expired" | "revoked";
  account_id: string;
  suspended: boolean;
  mail_state: "" | "queued" | "sent" | "failed";
}

export type SupportKind = "bug" | "help" | "billing" | "feature";
export type SupportStatus = "open" | "waiting_on_user" | "resolved" | "closed";
export interface SupportTicket {
  id: string;
  owner: string;
  owner_email?: string;
  app?: string;
  app_slug?: string;
  app_name?: string;
  product?: string;
  kind: SupportKind;
  status: SupportStatus;
  subject: string;
  diagnostics?: Record<string, unknown>;
  request_id?: string;
  notify_email: boolean;
  message_count: number;
  last_actor: "user" | "admin";
  last_message_at: string;
  created: string;
  updated: string;
}
export interface SupportMessage {
  id: string;
  ticket: string;
  author: string;
  author_email?: string;
  author_role: string;
  body: string;
  internal_note?: boolean;
  created: string;
}
export interface SupportCounts {
  open: number;
  waiting_on_user: number;
  resolved: number;
  closed: number;
}
export interface SupportAccountLimits {
  apps_count: number;
  app_limit: number;
  unfunded_app_limit: number;
  funded_app_limit: number;
  app_limit_reached: boolean;
  funded: boolean;
}
export interface AppDirectoryInput {
  search?: string;
  category?: "" | "catalog" | "custom";
  status?: "" | "active" | "suspended" | "degraded" | "running" | "sleeping" | "stopped" | "unplaced" | "archived" | "incidents";
  product?: string;
  node?: string;
  owner?: string;
  sort?: "" | "newest" | "oldest" | "name" | "owner" | "size_desc" | "incidents_desc";
  limit?: number;
  offset?: number;
}
export interface AppDirectoryRow {
  id: string;
  name: string;
  slug: string;
  owner: string;
  owner_email: string;
  owner_suspended?: boolean;
  developer_private: boolean;
  product?: string;
  installed_version?: string;
  desired_state: DesiredState;
  phase: string;
  node?: string;
  node_name?: string;
  vcpu: number;
  memory_mib: number;
  disk_mib: number;
  archived: boolean;
  admin_suspended?: boolean;
  admin_suspended_reason?: string;
  admin_suspended_at?: string;
  admin_suspended_by?: string;
  open_incidents: number;
  created: string;
}
export interface AppDirectorySummary {
  total: number;
  catalog: number;
  custom: number;
  suspended: number;
  degraded: number;
  with_incidents: number;
  archived: number;
  products?: string[];
  nodes?: string[];
}
export interface AppDirectoryResult {
  apps: AppDirectoryRow[];
  total: number;
  summary: AppDirectorySummary;
}
export interface SupportLiveContext {
  account_role?: string;
  account_suspended?: boolean;
  account_limits?: SupportAccountLimits;
  app_phase?: string;
  app_message?: string;
  node_name?: string;
  installed_version?: string;
}
export interface SupportTicketResult {
  ticket: SupportTicket;
  messages: SupportMessage[];
  live_context?: SupportLiveContext;
}
export interface SupportListResult {
  tickets: SupportTicket[];
  has_more: boolean;
  counts: SupportCounts;
}
export interface SupportDiagnosticsResult {
  app?: string;
  app_slug?: string;
  app_name?: string;
  product?: string;
  diagnostics: Record<string, unknown>;
}
export type IncidentStatus = "open" | "acknowledged" | "resolved";
export type IncidentSeverity = "warning" | "critical";
export type IncidentOrigin = "platform" | "catalog" | "custom";
export type IncidentOriginFilter = "managed" | "custom" | "all" | "platform" | "catalog";
export interface Incident {
  id: string;
  dedup_key: string;
  origin?: IncidentOrigin;
  owner?: string;
  owner_email?: string;
  kind: string;
  severity: IncidentSeverity;
  status: IncidentStatus;
  app?: string;
  app_slug?: string;
  app_name?: string;
  product?: string;
  product_version?: string;
  node?: string;
  node_name?: string;
  summary: string;
  detail?: Record<string, unknown>;
  count: number;
  first_seen: string;
  last_seen: string;
  ack_by?: string;
  ack_at?: string;
  resolved_by?: string;
  resolved_at?: string;
}
export interface IncidentSummary {
  open: number;
  acknowledged: number;
  resolved: number;
  critical: number;
  offline_nodes: number;
  degraded_apps: number;
  recent_http_5xx: number;
  storage_alerts?: number;
  platform_alerts?: number;
  custom_open?: number;
  custom_acknowledged?: number;
  custom_resolved?: number;
  custom_critical?: number;
}
export interface IncidentListResult {
  incidents: Incident[];
  has_more: boolean;
  summary: IncidentSummary;
}
export interface ControlPlaneMemory {
  total_bytes: number;
  available_bytes: number;
}

export interface ControlPlaneDisk {
  total_bytes: number;
  available_bytes: number;
}

export interface ControlPlaneDatabase {
  main_bytes: number;
  wal_bytes: number;
  shm_bytes: number;
}

export interface ControlPlaneReplica {
  enabled: boolean;
  last_sync_at?: string;
  last_sync_ms?: number;
  last_error?: string;
  last_error_at?: string;
  sync_count: number;
  error_count: number;
}

export interface ControlPlaneRealtime {
  sse_clients: number;
  wake_subscribers: number;
}

export interface ControlPlaneSubsystems {
  web_push_subscriptions: number;
  open_platform_incidents: number;
  pending_cleanup_jobs: number;
  smtp_configured: boolean;
  dns_configured: boolean;
  polar_configured: boolean;
  usage_configured: boolean;
}

export interface ControlPlaneStatus {
  status: "healthy" | "degraded" | string;
  version: string;
  commit?: string;
  edition: Edition;
  domain?: string;
  hostname?: string;
  boot_id?: string;
  started_at: string;
  uptime_seconds: number;
  go_version: string;
  num_cpu: number;
  goroutines: number;
  process_rss_bytes?: number;
  heap_alloc_bytes: number;
  load_avg_1?: number;
  host_memory?: ControlPlaneMemory;
  disk?: ControlPlaneDisk;
  database: ControlPlaneDatabase;
  replica: ControlPlaneReplica;
  realtime: ControlPlaneRealtime;
  subsystems: ControlPlaneSubsystems;
}

export interface WakeStatus {
  mode: string;
  configured: boolean;
  wake_path: string;
  wake_host?: string;
  subscribers_total: number;
  wildcard_subscribers: number;
  connected_topics: string[];
  available_topics: string[];
}
export interface WakeTokenResult {
  token: string;
  wake_path: string;
  wake_host?: string;
  mode: string;
  rotatable: boolean;
  topics: string[];
  queue_id: string;
  seq: number;
  subscribers: number;
}
export interface WakeWebhookStatus {
  enabled: boolean;
  url_configured: boolean;
  receiver_host?: string;
  secret_configured: boolean;
  topics: string[];
  available_topics: string[];
  last_status?: number;
  last_error?: string;
  last_delivery_at?: string;
  last_test_ok: boolean;
  last_test_at?: string;
}

export const dropApi = {
  getWaitlistSettings: () => op<{ enabled: boolean }>("waitlist.settings"),
  setWaitlistEnabled: (enabled: boolean) =>
    op<{ enabled: boolean }>("waitlist.configure", { enabled }),
  changeWaitlist: (action: "invite" | "resend" | "revoke", id: string, role?: Role) =>
    op<{ok: boolean}>(`waitlist.${action}`, { id, role }),
  me,
  setUser,
  createInvite,
  revokeInvite,
  listApps,
  appDirectory: (input: AppDirectoryInput = {}) =>
    op<AppDirectoryResult>("app.directory", input),
  getApp,
  renameApp,
  listDeletions: (app = "", offset = 0) =>
    op<{deletions: DeletionReceipt[]; has_more: boolean}>("app.deletions", { app, offset, limit: 25 }),
  deleteApp: async (app: string, slug: string) => {
    const res = await op("app.delete", { app, confirm_slug: slug });
    if (typeof window !== "undefined") {
      window.dispatchEvent(new Event("drop-credits-changed"));
    }
    return res;
  },
  setApp,
  appAction,
  suspendApp: (app: string, suspended: boolean, reason = "") =>
    op<{ app: App }>("app.suspend", {
      app,
      suspended,
      ...(reason.trim() ? { reason: reason.trim() } : {}),
    }),
  setSecret,
  deleteSecret,
  listReleases,
  uploadRelease,
  appStatus,
  listEvents,
  listNodes,
  createNode,
  rotateNodeSecret,
  setNodeState,
  deleteNode: (node: string, confirm_name: string) =>
    op<{ deleted: boolean; node: string; name: string }>("node.delete", { node, confirm_name }),
  evacuateNode: (input: NodeEvacuateInput) =>
    op<NodeEvacuateResult>("node.evacuate", input),
  placeApp,
  clearPlacement,
  getUsage,
  setUsageLimits,
  getCustomDomain: (app: string) =>
    op<CustomDomainView>("custom_domain.get", { app }),
  setCustomDomain: (app: string, hostname: string) =>
    op<CustomDomainView>("custom_domain.set", { app, hostname }),
  checkCustomDomain: (app: string) =>
    op<CustomDomainView>("custom_domain.check", { app }),
  deleteCustomDomain: (app: string) =>
    op<{ deleted: boolean; hostname: string }>("custom_domain.delete", { app }),
  getSupportDiagnostics: (app = "", request_id = "") =>
    op<SupportDiagnosticsResult>("support.diagnostics", {
      ...(app ? { app } : {}),
      ...(request_id ? { request_id } : {}),
    }),
  createSupportTicket: (input: {
    kind: SupportKind;
    subject: string;
    body: string;
    app?: string;
    include_diagnostics?: boolean;
    notify_email?: boolean;
    request_id?: string;
    client_context?: { route?: string; error_code?: string; viewport?: string; source?: string };
  }) => op<SupportTicketResult>("support.create", input),
  listSupportTickets: (input: {
    all?: boolean;
    status?: string;
    kind?: string;
    app?: string;
    limit?: number;
    offset?: number;
  } = {}) => op<SupportListResult>("support.list", input),
  getSupportTicket: (ticket: string) =>
    op<SupportTicketResult>("support.get", { ticket }),
  replySupportTicket: (input: {
    ticket: string;
    body: string;
    internal_note?: boolean;
    status?: SupportStatus;
  }) => op<{ ticket: SupportTicket; message: SupportMessage; email_queued?: boolean }>("support.reply", input),
  updateSupportTicket: (input: {
    ticket: string;
    status?: SupportStatus;
    notify_email?: boolean;
  }) => op<SupportTicketResult>("support.update", input),
  listIncidents: (input: {
    origin?: IncidentOriginFilter;
    status?: string;
    kind?: string;
    app?: string;
    node?: string;
    limit?: number;
    offset?: number;
  } = {}) => op<IncidentListResult>("incident.list", input),
  updateIncident: (incident: string, status: IncidentStatus) =>
    op<{ incident: Incident }>("incident.update", { incident, status }),
  getWakeStatus: () => op<WakeStatus>("wake.status"),
  controlPlaneStatus: () => op<ControlPlaneStatus>("control_plane.status"),
  mintWakeToken: (input: { rotate?: boolean; topics?: string[] } = {}) =>
    op<WakeTokenResult>("wake.token", input),
  testWake: (topic = "") =>
    op<{ ok: boolean; topic?: string; seq: number; subscribers: number }>("wake.test", topic ? { topic } : {}),
  getWakeWebhook: () => op<WakeWebhookStatus>("wake_webhook.status"),
  setWakeWebhook: (input: {
    enabled?: boolean;
    url?: string;
    secret?: string;
    clear_secret?: boolean;
    clear?: boolean;
    topics?: string[];
  }) => op<WakeWebhookStatus>("wake_webhook.set", input),
  testWakeWebhook: (topic = "") =>
    op<{ ok: boolean; status_code?: number; error?: string }>("wake_webhook.test", topic ? { topic } : {}),
  getPrefs: () => op<{ hidden_help: string[] }>("prefs.get"),
  setPrefs: (hidden_help: string[]) =>
    op<{ hidden_help: string[] }>("prefs.set", { hidden_help }),
  pushStatus: () => op<PushStatusResult>("push.status"),
  pushSubscribe: (input: PushSubscribeInput) =>
    op<PushSubscribeResult>("push.subscribe", input),
  pushUnsubscribe: (input: { id?: string; endpoint?: string }) =>
    op<PushUnsubscribeResult>("push.unsubscribe", input),
  pushTest: (id?: string) =>
    op<PushTestResult>("push.test", id ? { id } : {}),
  demoSetRole: (role: Role) =>
    op<DemoSetRoleResult>("demo.set_role", { role }),
  listInbox: (input: { app?: string; kind?: InboxKindFilter; limit?: number; offset?: number } = {}) =>
    op<InboxListResult>("inbox.list", input),
  syncInbox: (app?: string) =>
    op<InboxSyncResult>("inbox.sync", app ? { app } : {}),
  actInbox: (
    input: {
      app: string;
      item_id: string;
      kind: InboxItemKind;
      action: InboxActionKind;
      comment?: string;
    },
    idempotencyKey?: string,
  ) => op<InboxActResult>("inbox.act", input, idempotencyKey),
};

export type InboxItemKind = "approval" | "needs_attention" | "failed_run";
export type InboxKindFilter = "all" | InboxItemKind;
export type InboxActionKind = "approve" | "reject" | "replay" | "cancel";

export interface InboxCounts {
  approvals: number;
  needs_attention: number;
  failed: number;
  total: number;
}

export interface InboxItem {
  app_id: string;
  app_slug: string;
  app_name: string;
  app_hostname: string;
  item_id: string;
  kind: InboxItemKind;
  status: "pending" | "needs_attention" | "failed" | "resolving" | "resolved";
  title: string;
  description?: string;
  summary?: Record<string, unknown> | unknown;
  run_id?: string;
  step_id?: string;
  step_label?: string;
  error_message?: string;
  approve_text?: string;
  reject_text?: string;
  deep_link_path: string;
  deep_link_url: string;
  actions: InboxActionKind[];
  item_created_at: string;
  item_updated_at: string;
  synced_at: number;
}

export interface InboxAppSummary {
  id: string;
  slug: string;
  name: string;
  hostname: string;
  phase: string;
  last_synced_at?: number;
  last_revision?: string;
  sync_error?: string;
  pending_count: number;
  attention_count: number;
  failed_count: number;
}

export interface InboxListResult {
  counts: InboxCounts;
  items: InboxItem[];
  apps: InboxAppSummary[];
  has_more?: boolean;
}

export interface InboxSyncResult extends InboxListResult {
  job_ids: string[];
  pending?: string[];
}

export interface InboxActResult extends InboxListResult {
  ok: boolean;
  pending?: boolean;
  job_id: string;
  app_id: string;
  item_id: string;
  kind: InboxItemKind;
  action: InboxActionKind;
  result?: Record<string, unknown>;
}

export type PushTopic = "incidents" | "inbox" | "doorbell" | "support";

export interface PushSubscriptionView {
  id: string;
  label: string;
  endpoint_host: string;
  topics: PushTopic[];
  created: string;
  updated: string;
  last_ok_at?: string;
  last_error?: string;
  fail_count: number;
}

export interface PushStatusResult {
  enabled: boolean;
  public_key?: string;
  available_topics: PushTopic[];
  subscriptions: PushSubscriptionView[];
}

export interface PushSubscribeInput {
  id?: string;
  endpoint?: string;
  p256dh?: string;
  auth?: string;
  label?: string;
  topics?: PushTopic[];
}

export interface PushSubscribeResult {
  subscription: PushSubscriptionView;
  created: boolean;
}

export interface PushUnsubscribeResult {
  deleted: boolean;
  id: string;
}

export interface PushDeliveryOutcome {
  id: string;
  label: string;
  endpoint_host: string;
  ok: boolean;
  status_code?: number;
  removed?: boolean;
  error?: string;
}

export interface PushTestResult {
  sent: number;
  failed: number;
  removed: number;
  outcomes: PushDeliveryOutcome[];
}
