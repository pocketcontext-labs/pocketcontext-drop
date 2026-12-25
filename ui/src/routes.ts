// Hash routes of the reader (as in Crew): `#/apps` (the default), `#/catalog`,
// `#/catalog/<product>` (deep link to create an official catalog app),
// `#/apps/<id>` with its tabs `#/apps/<id>/settings`, `#/apps/<id>/env` and
// `#/apps/<id>/releases` and `#/apps/<id>/usage`,
// `#/connect`, `#/admin/users` and `#/admin/nodes` (admins only; anyone else
// sees Not found),
// `#/invite?email=…` (the sign-in URL of an invite: the sign-in page with the
// address filled in), `#/login?otpId=…&otp=…` (the link of a sign-in email)
// and `#/signin?next=/oauth/authorize?…` (OAuth consent sends the browser here
// to sign in and come back).

export type View =
  | "catalog"
  | "developer"
  | "apps"
  | "inbox"
  | "custom-new"
  | "app"
  | "backups"
  | "schedules"
  | "credits"
  | "connect"
  | "notifications"
  | "incidents"
  | "support"
  | "guide"
  | "admin-waitlist"
  | "admin-users"
  | "admin-apps"
  | "admin-releases"
  | "admin-nodes"
  | "admin-support"
  | "admin-incidents";
export const viewHashes: Record<Exclude<View, "app">, string> = {
  catalog: "#/catalog",
  developer: "#/flow",
  apps: "#/apps",
  inbox: "#/inbox",
  "custom-new": "#/custom/new",
  backups: "#/backups",
  schedules: "#/schedules",
  credits: "#/credits",
  connect: "#/connect",
  notifications: "#/notifications",
  incidents: "#/incidents",
  support: "#/support",
  guide: "#/guide",
  "admin-waitlist": "#/admin/waitlist",
  "admin-users": "#/admin/users",
  "admin-apps": "#/admin/apps",
  "admin-releases": "#/admin/releases",
  "admin-nodes": "#/admin/nodes",
  "admin-support": "#/admin/support",
  "admin-incidents": "#/admin/incidents",
};

export type AppTab = "overview" | "settings" | "env" | "releases" | "usage" | "incidents" | "deletion";
export interface AppRoute {
  id: string;
  tab: AppTab;
}
const appPattern = /^#\/apps\/([a-z0-9]{15})(?:\/(settings|env|releases|usage|incidents|deletion))?(?:\?.*)?$/;
/** The app and tab of `#/apps/<id>[/settings|/env|/releases|/usage]`, or null. */
export function appRouteFromHash(hash: string): AppRoute | null {
  const match = appPattern.exec(hash);
  if (!match) return null;
  return { id: match[1], tab: (match[2] as AppTab | undefined) ?? "overview" };
}
/** The hash of an app's tab. */
export function appHash(id: string, tab: AppTab = "overview"): string {
  return tab === "overview" ? `#/apps/${id}` : `#/apps/${id}/${tab}`;
}

const catalogProductPattern =
  /^#\/catalog\/([a-z][a-z0-9-]{1,30}[a-z0-9])(?:\?.*)?$/;
/** The product slug of `#/catalog/<product>`, or "". */
export function catalogProductFromHash(hash: string): string {
  const match = catalogProductPattern.exec(hash);
  return match ? match[1] : "";
}
/** The hash of a catalog app's creation form (`#/catalog/<product>`). */
export function catalogProductHash(product: string): string {
  return `#/catalog/${product}`;
}

const supportNewPattern = /^#\/support\/new(?:\?(.*))?$/;
const supportTicketPattern = /^#\/support\/([a-z0-9]{15})(?:\?.*)?$/;
const adminSupportTicketPattern = /^#\/admin\/support\/([a-z0-9]{15})(?:\?.*)?$/;

export interface SupportRoute {
  mode: "list" | "new" | "ticket";
  ticketId?: string;
  app?: string;
  kind?: string;
  requestId?: string;
  source?: string;
  subject?: string;
}

function cleanSupportSubject(raw: string): string {
  // eslint-disable-next-line no-control-regex
  const cleaned = raw.replace(/[\u0000-\u001f\u007f]+/g, " ").trim();
  return cleaned.length > 160 ? cleaned.slice(0, 160).trim() : cleaned;
}

export function supportRouteFromHash(hash: string): SupportRoute {
  const ticketMatch = supportTicketPattern.exec(hash);
  if (ticketMatch) return { mode: "ticket", ticketId: ticketMatch[1] };
  const newMatch = supportNewPattern.exec(hash);
  if (newMatch) {
    const params = new URLSearchParams(newMatch[1] || "");
    const rawApp = (params.get("app") || "").trim();
    const rawKind = (params.get("kind") || "").trim();
    const rawReq = (params.get("request_id") || params.get("ref") || "").trim();
    const rawSource = (params.get("source") || "").trim();
    const rawSubject = cleanSupportSubject(params.get("subject") || "");
    return {
      mode: "new",
      app: /^[a-z0-9-]{2,40}$/.test(rawApp) ? rawApp : "",
      kind: ["bug", "help", "billing", "feature"].includes(rawKind) ? rawKind : "",
      requestId: /^[A-Za-z0-9_-]{4,64}$/.test(rawReq) ? rawReq : "",
      source: /^[a-z0-9_-]{1,32}$/.test(rawSource) ? rawSource : "",
      subject: rawSubject,
    };
  }
  return { mode: "list" };
}

export function adminSupportTicketFromHash(hash: string): string {
  const m = adminSupportTicketPattern.exec(hash);
  return m ? m[1] : "";
}

export function supportNewHash(
  opts: { app?: string; kind?: string; requestId?: string; source?: string; subject?: string } = {},
): string {
  const params = new URLSearchParams();
  if (opts.app && /^[a-z0-9-]{2,40}$/.test(opts.app)) params.set("app", opts.app);
  if (opts.kind && ["bug", "help", "billing", "feature"].includes(opts.kind)) params.set("kind", opts.kind);
  if (opts.requestId && /^[A-Za-z0-9_-]{4,64}$/.test(opts.requestId)) params.set("request_id", opts.requestId);
  if (opts.source && /^[a-z0-9_-]{1,32}$/.test(opts.source)) params.set("source", opts.source);
  if (opts.subject) {
    const subj = cleanSupportSubject(opts.subject);
    if (subj) params.set("subject", subj);
  }
  const qs = params.toString();
  return qs ? `#/support/new?${qs}` : "#/support/new";
}

export function supportTicketHash(id: string): string {
  return `#/support/${id}`;
}

export function adminSupportTicketHash(id: string): string {
  return `#/admin/support/${id}`;
}

export function inboxHash(appRef = ""): string {
  const clean = appRef.trim();
  return clean && /^[a-z0-9-]{2,40}$/.test(clean)
    ? `#/inbox?app=${encodeURIComponent(clean)}`
    : viewHashes.inbox;
}

/** The page of a hash; anything unknown is the apps page. */
export function viewFromHash(hash: string): View {
  if(hash===viewHashes["admin-releases"])return "admin-releases";
  if (hash === viewHashes.inbox || hash.startsWith(viewHashes.inbox + "?")) return "inbox";
  if (hash === viewHashes.backups || hash.startsWith(viewHashes.backups + "?")) return "backups";
  if (hash === viewHashes.schedules || hash.startsWith(viewHashes.schedules + "?")) return "schedules";
  if (hash === viewHashes.credits || hash.startsWith(viewHashes.credits + "?")) return "credits";
  if (/^#\/connect(?:\?.*)?$/.test(hash)) return "connect";
  if (/^#\/notifications(?:\?.*)?$/.test(hash)) return "notifications";
  if (/^#\/incidents(?:\?.*)?$/.test(hash)) return "incidents";
  if (/^#\/guide(?:\/[a-z0-9-]+)?(?:\?.*)?$/.test(hash)) return "guide";
  if (/^#\/support(?:\/(?:new|[a-z0-9]{15}))?(?:\?.*)?$/.test(hash)) return "support";
  if (/^#\/admin\/support(?:\/[a-z0-9]{15})?(?:\?.*)?$/.test(hash)) return "admin-support";
  if (/^#\/admin\/incidents(?:\?.*)?$/.test(hash)) return "admin-incidents";
  if (hash === viewHashes["admin-waitlist"]) return "admin-waitlist";
  if (/^#\/admin\/users(?:\?.*)?$/.test(hash)) return "admin-users";
  if (/^#\/admin\/apps(?:\?.*)?$/.test(hash)) return "admin-apps";
  if (/^#\/admin\/nodes(?:\?.*)?$/.test(hash)) return "admin-nodes";
  if (/^#\/developer(?:\?.*)?$/.test(hash) || /^#\/flow(?:\?.*)?$/.test(hash)) return "developer";
  if (
    hash === viewHashes.catalog ||
    hash === "#/apps/new" ||
    catalogProductFromHash(hash) !== ""
  )
    return "catalog";
  if (hash === viewHashes["custom-new"] || hash === "#/private/new") return "custom-new";
  if (appRouteFromHash(hash)) return "app";
  return "apps";
}

/** The address of an invite's sign-in URL (`#/invite?email=…`), or "". */
export function inviteEmailFromHash(hash: string): string {
  const match = /^#\/invite\?(.*)$/.exec(hash);
  if (!match) return "";
  const emails = new URLSearchParams(match[1]).getAll("email");
  const email = emails.length === 1 ? emails[0].trim() : "";
  // Printable ASCII without spaces, as the server accepts for invites.
  return email.length <= 254 && /^[\x21-\x7e]+@[\x21-\x7e]+$/.test(email)
    ? email
    : "";
}

export type EmailLoginLink = { otpId: string; password: string };
/**
 * The credentials of a sign-in email link. Only the fragment carries them;
 * reading it never redeems a link. A malformed link gives empty values.
 */
export function readEmailLoginLink(
  hash = location.hash,
): EmailLoginLink | null {
  const [path, query = ""] = hash.replace(/^#\/?/, "").split("?");
  if (path !== "login") return null;
  const params = new URLSearchParams(query);
  const otpId = params.get("otpId") || "";
  const password = params.get("otp") || "";
  if (
    params.getAll("otpId").length !== 1 ||
    params.getAll("otp").length !== 1 ||
    !/^[a-zA-Z0-9]{1,255}$/.test(otpId) ||
    !/^[0-9]{4,71}$/.test(password)
  ) {
    return { otpId: "", password: "" };
  }
  return { otpId, password };
}

// The OAuth return path is fixed: only the query (validated by the consent
// endpoint) can vary.
const signinPrefix = "#/signin?next=";
const oauthTargetMaxLength = 16384;

/** Accepts only `/oauth/authorize?<query>` on this origin. */
export function safeOAuthTarget(raw: unknown): string | null {
  if (typeof raw !== "string" || raw.length > oauthTargetMaxLength) return null;
  if (!/^\/oauth\/authorize\?[^\s\\#]+$/.test(raw)) return null;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(raw)) return null;
  try {
    const url = new URL(raw, location.origin);
    return url.origin === location.origin &&
      url.pathname === "/oauth/authorize" &&
      url.pathname + url.search === raw
      ? raw
      : null;
  } catch {
    return null;
  }
}

export const isSigninHash = (hash: string) => /^#\/signin(?:\?|$)/.test(hash);

/** The validated return target of a `#/signin?next=` address. */
export function oauthTargetFromHash(hash: string): string | null {
  const match = /^#\/signin\?(.*)$/.exec(hash);
  if (!match) return null;
  const next = new URLSearchParams(match[1]).getAll("next");
  return next.length === 1 ? safeOAuthTarget(next[0]) : null;
}

const signinHash = (target: string) =>
  signinPrefix + encodeURIComponent(target);

/** Seam for tests: jsdom cannot perform this navigation. */
export const browserNavigation = {
  replace: (target: string) => location.replace(target),
  assign: (target: string) => location.assign(target),
};

// An emailed sign-in link usually opens in a new tab, so the place to return
// to has to outlive this one. It lasts as long as the email it accompanies.
const returnKey = "drop.reader.login_return";
const returnLifetimeMs = 15 * 60 * 1000;

export function clearLoginReturn() {
  try {
    localStorage.removeItem(returnKey);
  } catch {
    /* Optional storage. */
  }
}

/** The normalized place to return to after sign-in, or null for the default page. */
export function loginReturnHash(hash: string): string | null {
  if (isSigninHash(hash)) {
    const target = oauthTargetFromHash(hash);
    return target ? signinHash(target) : null;
  }
  const view = viewFromHash(hash);
  if (view === "app") return appHash(appRouteFromHash(hash)!.id);
  if (view === "catalog") {
    const product = catalogProductFromHash(hash);
    return product ? catalogProductHash(product) : viewHashes.catalog;
  }
  if (view === "guide") {
    return /^#\/guide\/[a-z0-9-]+$/.test(hash) ? hash : viewHashes.guide;
  }
  if (view === "support") {
    const sr = supportRouteFromHash(hash);
    if (sr.mode === "ticket" && sr.ticketId) return supportTicketHash(sr.ticketId);
    if (sr.mode === "new") return supportNewHash(sr);
    return viewHashes.support;
  }
  if (view === "admin-support") {
    const tid = adminSupportTicketFromHash(hash);
    return tid ? adminSupportTicketHash(tid) : viewHashes["admin-support"];
  }
  return view === "apps" ? null : viewHashes[view];
}

export function rememberLoginReturn(hash: string) {
  try {
    localStorage.setItem(
      returnKey,
      JSON.stringify({ hash, expires: Date.now() + returnLifetimeMs }),
    );
  } catch {
    /* Optional storage: sign-in still works and lands on the apps. */
  }
}

/** Only the exact forms loginReturnHash writes; anything else in storage is refused. */
function isStoredReturn(hash: string): boolean {
  if (
    hash === viewHashes.catalog ||
    hash === viewHashes.developer ||
    hash === viewHashes.inbox ||
    hash === viewHashes["custom-new"] ||
    hash === viewHashes.backups ||
    hash === viewHashes.schedules ||
    hash === viewHashes.credits ||
    hash === viewHashes.connect ||
    hash === viewHashes.notifications ||
    hash === viewHashes.incidents ||
    hash === viewHashes.guide ||
    hash === viewHashes.support ||
    hash === viewHashes["admin-apps"] ||
    hash === viewHashes["admin-releases"] ||
    hash === viewHashes["admin-waitlist"] ||
    hash === viewHashes["admin-users"] ||
    hash === viewHashes["admin-nodes"] ||
    hash === viewHashes["admin-support"] ||
    hash === viewHashes["admin-incidents"]
  )
    return true;
  if (
    supportTicketPattern.test(hash) ||
    supportNewPattern.test(hash) ||
    adminSupportTicketPattern.test(hash) ||
    /^#\/guide\/[a-z0-9-]+$/.test(hash)
  ) {
    return true;
  }
  const catalogProduct = catalogProductFromHash(hash);
  if (catalogProduct && hash === catalogProductHash(catalogProduct)) return true;
  const app = appRouteFromHash(hash);
  if (app && hash === appHash(app.id)) return true;
  const target = oauthTargetFromHash(hash);
  return target !== null && hash === signinHash(target);
}

function readStoredReturn(clear: boolean): string | null {
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(returnKey);
  } catch {
    return null;
  }
  if (clear) clearLoginReturn();
  if (!raw) return null;
  try {
    const { hash, expires } = JSON.parse(raw) as {
      hash?: unknown;
      expires?: unknown;
    };
    const now = Date.now();
    return typeof hash === "string" &&
      isStoredReturn(hash) &&
      typeof expires === "number" &&
      expires > now &&
      expires <= now + returnLifetimeMs
      ? hash
      : null;
  } catch {
    return null;
  }
}

/** Reads a validated pending return hash without clearing it. */
export function peekLoginReturn(): string | null {
  return readStoredReturn(false);
}

/** Returns a validated return hash at most once; the stored value is always cleared. */
export function takeLoginReturn(): string | null {
  return readStoredReturn(true);
}
