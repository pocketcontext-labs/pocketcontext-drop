import { accountRoles, roleLabel, RoleOptions, WaitlistInvitation } from "./AccountRoles";
import { useEffect, useState } from "react";
import CopyButton from "./CopyButton";
import { dropApi, op, type Me, type Role } from "./dropApi";
import { formatCredits } from "./creditRunway";
import { message } from "./errors";
import { formatDate } from "./Apps";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";

type DirectoryUser = {
  owner: boolean;
  account: string;
  entry: string;
  invite: string;
  email: string;
  role: Role;
  status: string;
  apps: number;
  microcredits: number;
  usage_30d?: number;
  unfunded_app_limit?: number;
  funded_app_limit?: number;
  joined: string;
};
type DirectorySummary = {
  total: number;
  active: number;
  waiting: number;
  invited: number;
  suspended: number;
  revoked: number;
  expired: number;
};
const initialFilters = {
  search: "",
  status: "",
  role: "",
  apps: "",
  credits: "",
  sort: "",
};
const pageSizeOptions = [25, 50, 100];
const statuses = [
  "waiting",
  "invited",
  "active",
  "suspended",
  "revoked",
  "expired",
];
function CreditCell({
  user,
  editable,
  demoMode,
  metered,
  refresh,
}: {
  user: DirectoryUser;
  editable: boolean;
  demoMode?: boolean;
  metered?: boolean;
  refresh: () => void;
}) {
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [key, setKey] = useState("");
  const balance = user.microcredits / 1e6;
  if (!user.account || user.owner || (!demoMode && user.role === "admin")) return <>—</>;
  if (metered) {
    const used = user.usage_30d ?? 0;
    return <>{used > 0 ? `${formatCredits(used)} cr` : "0 cr"}</>;
  }
  if (!editable) return <>{balance.toLocaleString(undefined, { maximumFractionDigits: 2 })}</>;
  if (draft === null) return <button className="link" aria-label={`Edit credits for ${user.email}: ${balance}`}
    onClick={() => { setDraft(String(balance)); setError(""); setKey(crypto.randomUUID()); }}>
    {balance.toLocaleString(undefined, { maximumFractionDigits: 2 })} <span aria-hidden="true">✎</span>
  </button>;
  return <form className="directory-credit-editor" onSubmit={async event => {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    try {
      await op("billing.adjust", { account: user.account, target_microcredits: Math.round(Number(draft) * 1e6) }, key);
      setDraft(null);
      refresh();
    } catch (e) { setError(message(e)); } finally { setBusy(false); }
  }}>
    <input type="number" step="0.000001" required autoFocus disabled={busy}
      aria-label={`Credit balance for ${user.email}`} value={draft}
      onChange={event => { setDraft(event.target.value); setKey(crypto.randomUUID()); setError(""); }} />
    <div className="directory-credit-actions">
    <button className="secondary" disabled={busy || !draft || Number(draft) === balance}>Save</button>
    <button type="button" className="secondary" disabled={busy} onClick={() => setDraft(null)}>Cancel</button>
    </div>
    {error && <p role="alert">{error}</p>}
  </form>;
}

type DirectoryResult = {
  users: DirectoryUser[];
  total: number;
  summary?: DirectorySummary;
  activation_paused: boolean;
  waitlist_enabled?: boolean;
};

export default function UserDirectory({
  me,
  waiting = false,
}: {
  me: Me;
  waiting?: boolean;
}) {
  const [filters, setFilters] = useState({
    ...initialFilters,
    status: waiting ? "waiting" : "",
  });
  const [pageSize, setPageSize] = useState(25);
  const [offset, setOffset] = useState(0);
  const [jumpPage, setJumpPage] = useState("");
  const [results, setResults] = useState<DirectoryResult>();
  const [summary, setSummary] = useState<DirectorySummary>();
  const [waitlistEnabled, setWaitlistEnabled] = useState<boolean | null>(null);
  const [waitlistBusy, setWaitlistBusy] = useState(false);
  const [waitlistNotice, setWaitlistNotice] = useState("");
  const [revision, setRevision] = useState(0);
  const [detail, setDetail] = useState<DirectoryUser>();
  const [limitUnfunded, setLimitUnfunded] = useState("");
  const [limitFunded, setLimitFunded] = useState("");
  const [limitNotice, setLimitNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [invite, setInvite] = useState(false);
  const [email, setEmail] = useState("");
  const [inviteRole, setInviteRole] = useState<Role>("user");
  const [link, setLink] = useState("");
  useEffect(() => {
    let active = true;
    setResults(undefined);
    setError("");
    const timer = setTimeout(
      () => {
        const req: Record<string, unknown> = {
          search: filters.search,
          status: filters.status,
          role: filters.role,
          apps: filters.apps,
          credits: filters.credits,
          offset,
          limit: pageSize,
        };
        if (filters.sort) req.sort = filters.sort;
        void op<DirectoryResult>("user.directory", req)
          .then((v) => {
            if (active) {
              setResults(v);
              if (v.summary) setSummary(v.summary);
              if (typeof v.waitlist_enabled === "boolean") {
                setWaitlistEnabled(v.waitlist_enabled);
              }
            }
          })
          .catch((e) => {
            if (active) setError(message(e));
          });
      },
      150,
    );
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [filters, offset, pageSize, revision]);
  function filter(name: keyof typeof initialFilters, value: string) {
    setFilters((f) => ({ ...f, [name]: value }));
    setOffset(0);
    setDetail(undefined);
  }
  function toggleStatus(status: string) {
    setFilters((f) => ({ ...f, status: f.status === status ? "" : status }));
    setOffset(0);
    setDetail(undefined);
  }
  async function change(action: () => Promise<unknown>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await action();
      setDetail(undefined);
      setRevision((r) => r + 1);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  async function toggleWaitlistMode() {
    if (waitlistBusy || waitlistEnabled === null) return;
    const next = !waitlistEnabled;
    setWaitlistBusy(true);
    setError("");
    setWaitlistNotice("");
    try {
      const updated = await op<{ enabled: boolean }>("waitlist.configure", { enabled: next });
      setWaitlistEnabled(updated.enabled);
      setWaitlistNotice(
        updated.enabled
          ? "Saved: waitlist enabled — new visitors without an invitation will join the waitlist."
          : "Saved: waitlist disabled — anyone with a valid email can now sign in directly with a 6-digit code.",
      );
      setRevision((r) => r + 1);
    } catch (e) {
      setError(message(e));
    } finally {
      setWaitlistBusy(false);
    }
  }
  function selectDetail(user: DirectoryUser) {
    setDetail(user);
    setLimitUnfunded(user.unfunded_app_limit !== undefined ? String(user.unfunded_app_limit) : "");
    setLimitFunded(user.funded_app_limit !== undefined ? String(user.funded_app_limit) : "");
    setLimitNotice("");
    setError("");
  }
  async function saveUserLimits(e: React.FormEvent) {
    e.preventDefault();
    if (!detail?.account || busy) return;
    if (metered) {
      const fRaw = limitFunded.trim();
      if (!/^\d+$/.test(fRaw)) {
        setError("Enter a whole number for the app quota (1 to 10,000).");
        return;
      }
      const nextLimit = Number(fRaw);
      if (nextLimit < 1 || nextLimit > 10_000) {
        setError("Choose an app quota between 1 and 10,000.");
        return;
      }
      setBusy(true);
      setError("");
      setLimitNotice("");
      try {
        await op("user.set", {
          user: detail.account,
          unfunded_app_limit: nextLimit,
          funded_app_limit: nextLimit,
        });
        setDetail((prev) =>
          prev
            ? { ...prev, unfunded_app_limit: nextLimit, funded_app_limit: nextLimit }
            : prev,
        );
        setLimitUnfunded(String(nextLimit));
        setLimitFunded(String(nextLimit));
        setLimitNotice(`Saved app quota: up to ${nextLimit} ${nextLimit === 1 ? "app" : "apps"}.`);
        setRevision((r) => r + 1);
      } catch (err) {
        setError(message(err));
      } finally {
        setBusy(false);
      }
      return;
    }
    const uRaw = limitUnfunded.trim();
    const fRaw = limitFunded.trim();
    if (!/^\d+$/.test(uRaw) || !/^\d+$/.test(fRaw)) {
      setError("Enter whole numbers for personal app limits.");
      return;
    }
    const nextUnfunded = Number(uRaw);
    const nextFunded = Number(fRaw);
    if (nextUnfunded < 0 || nextUnfunded > 10_000 || nextFunded < 1 || nextFunded > 10_000) {
      setError("Choose limits between 0–10,000 (without credits) and 1–10,000 (with credits).");
      return;
    }
    if (nextUnfunded > nextFunded) {
      setError("The limit without credits cannot exceed the limit with credits.");
      return;
    }
    setBusy(true);
    setError("");
    setLimitNotice("");
    try {
      await op("user.set", {
        user: detail.account,
        unfunded_app_limit: nextUnfunded,
        funded_app_limit: nextFunded,
      });
      setDetail((prev) =>
        prev
          ? { ...prev, unfunded_app_limit: nextUnfunded, funded_app_limit: nextFunded }
          : prev,
      );
      setLimitNotice(
        `Saved app limits: up to ${nextUnfunded} without credits, up to ${nextFunded} with credits.`,
      );
      setRevision((r) => r + 1);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }
  const metered = me.billing_mode === "metered";
  const canManage =
    detail?.account && detail.account !== me.id && !detail.owner;
  return (
    <section className="panel wide official-page">
      <div className="row heading">
        <div className="inline-flex items-center gap-1.5">
          <h2>Users</h2>
          <Help topic="admin-users" />
        </div>
        <button className="secondary" onClick={() => setInvite(!invite)}>
          Invite someone
        </button>
      </div>
      <PageExplainer
        id={helpIds.page("admin-users")}
        topic="admin-users"
        title="How user management works"
      />
      {results?.activation_paused && (
        <p role="status">New account activation is paused. Invitees can sign in once the server
          is configured with the Terms of Service URL, Privacy Policy URL, and terms version.</p>
      )}
      {invite && (
        <form
          className="directory-filters"
          onSubmit={(e) => {
            e.preventDefault();
            void change(async () => {
              const r = await dropApi.createInvite({ email, role: inviteRole });
              setLink(r.sign_in_url);
              setInvite(false);
              setEmail("");
              setInviteRole("user");
            });
          }}
        >
          <label>
            Email
            <input
              required
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
            />
          </label>
          <label>
            Invitation role
            <select
              value={inviteRole}
              onChange={(e) => setInviteRole(e.target.value as Role)}
            >
              <RoleOptions />
            </select>
          </label>
          <button className="primary" disabled={busy}>
            Create invitation
          </button>
        </form>
      )}
      {link && (
        <p role="status">
          Share this sign-in link <a href={link}>{link}</a>
        </p>
      )}
      {summary && (
        <div className="credit-fleet-grid user-fleet-grid" role="group" aria-label="User directory overview">
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "" ? " active" : ""}`}
            onClick={() => filter("status", "")}
          >
            <span className="credit-stat-label">All users</span>
            <strong>{summary.total.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "active" ? " active" : ""}`}
            onClick={() => toggleStatus("active")}
          >
            <span className="credit-stat-label">Active</span>
            <strong>{summary.active.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "waiting" ? " active" : ""}${summary.waiting > 0 ? " warn" : ""}`}
            onClick={() => toggleStatus("waiting")}
          >
            <span className="credit-stat-label">Waitlist</span>
            <strong>{summary.waiting.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "invited" ? " active" : ""}`}
            onClick={() => toggleStatus("invited")}
          >
            <span className="credit-stat-label">Invited</span>
            <strong>{summary.invited.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "suspended" ? " active" : ""}${summary.suspended > 0 ? " alert" : ""}`}
            onClick={() => toggleStatus("suspended")}
          >
            <span className="credit-stat-label">Suspended</span>
            <strong>{summary.suspended.toLocaleString()}</strong>
          </button>
        </div>
      )}
      {waitlistEnabled !== null && !me.enterprise_demo?.demo_admin && (
        <div className="overdraft-config waitlist-config" role="region" aria-label="Waiting list access">
          <div className="overdraft-config-copy">
            <strong className="inline-flex items-center gap-1">
              Waiting list <Help topic="waitlist" />
            </strong>
            <span className={`directory-state ${waitlistEnabled ? "waiting" : "active"}`}>
              {waitlistEnabled ? "Enabled · invite-only" : "Disabled · open sign-in"}
            </span>
            <span className="quiet">
              {waitlistEnabled
                ? "New visitors without an invitation join the waitlist instead of signing in directly."
                : "Anyone with a valid email address can sign in with a 6-digit code and try Drop without an invitation."}
            </span>
          </div>
          <div className="waitlist-config-controls">
            <button
              type="button"
              className={waitlistEnabled ? "secondary" : "primary"}
              disabled={waitlistBusy}
              onClick={() => void toggleWaitlistMode()}
            >
              {waitlistBusy
                ? "Saving…"
                : waitlistEnabled
                  ? "Disable waitlist"
                  : "Enable waitlist"}
            </button>
          </div>
          {waitlistNotice && (
            <p className="quiet overdraft-notice" role="status">
              {waitlistNotice}
            </p>
          )}
        </div>
      )}
      <div className="directory-filters">
        <label>
          Search users
          <input
            type="search"
            placeholder="Email or account ID"
            value={filters.search}
            onChange={(e) => filter("search", e.target.value)}
          />
        </label>
        {(
          [
            ["status", "Status", statuses],
            ["role", "Role", accountRoles],
            ["apps", "Has apps", ["yes", "no"]],
          ] as const
        ).map(([key, label, options]) => (
          <label key={key}>
            {label}
            <select
              value={filters[key]}
              onChange={(e) => filter(key, e.target.value)}
            >
              <option value="">All</option>
              {options.map((o) => (
                <option key={o} value={o}>
                  {key === "role" ? roleLabel(o) : o[0].toUpperCase() + o.slice(1)}
                </option>
              ))}
            </select>
          </label>
        ))}
        {!metered && (
          <label>
            Has credits
            <select
              value={filters.credits}
              onChange={(e) => filter("credits", e.target.value)}
            >
              <option value="">All</option>
              <option value="yes">Positive (&gt; 0)</option>
              <option value="no">Zero or negative</option>
              <option value="negative">In overdraft (&lt; 0)</option>
            </select>
          </label>
        )}
        <label>
          Sort by
          <select
            value={filters.sort}
            onChange={(e) => filter("sort", e.target.value)}
          >
            <option value="">Newest first</option>
            <option value="oldest">Oldest first</option>
            <option value="email">Email (A–Z)</option>
            <option value="apps_desc">Most apps</option>
            {metered ? (
              <option value="usage_desc">Highest 30d usage</option>
            ) : (
              <>
                <option value="credits_asc">Lowest credits</option>
                <option value="credits_desc">Highest credits</option>
              </>
            )}
          </select>
        </label>
        <button
          className="secondary"
          onClick={() => {
            setFilters(initialFilters);
            setDetail(undefined);
            setOffset(0);
          }}
        >
          Clear filters
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {detail && (
        <section className="directory-detail">
          <div className="row heading">
            <h3>{detail.email}</h3>
            <button className="link" onClick={() => setDetail(undefined)}>
              Close
            </button>
          </div>
          <div className="row directory-detail-meta">
            <p>
              <span className={"directory-state " + detail.status}>{detail.status}</span> · {roleLabel(detail.role)}
              {detail.account && (
                <>
                  {" "}
                  · <code>{detail.account}</code>
                </>
              )}
            </p>
            <div className="row">
              {detail.account && <CopyButton text={detail.account} label="Copy ID" />}
              {detail.account && detail.apps > 0 && (
                <a className="button secondary" href={`#/admin/apps?owner=${encodeURIComponent(detail.account)}`}>
                  View apps ({detail.apps}) →
                </a>
              )}
              {detail.account && (detail.role !== "admin" || (Boolean(me.enterprise_demo?.enabled) && !detail.owner)) && (
                <a className="button secondary" href={`#/credits?account=${encodeURIComponent(detail.account)}`}>
                  {metered ? "View usage →" : "View credits & orders →"}
                </a>
              )}
            </div>
          </div>
          {detail.entry &&
            ["waiting", "expired", "revoked"].includes(detail.status) && (
              <WaitlistInvitation key={detail.entry} disabled={busy} label="Approve and send invitation"
                onInvite={role => void change(() => dropApi.changeWaitlist("invite", detail.entry, role))} />
            )}
          {detail.entry && detail.status === "invited" && (
            <button
              className="secondary"
              disabled={busy}
              onClick={() =>
                void change(() =>
                  dropApi.changeWaitlist("resend", detail.entry),
                )
              }
            >
              Resend welcome email
            </button>
          )}
          {detail.status === "invited" && (
            <button
              className="secondary"
              disabled={busy}
              onClick={() =>
                window.confirm(
                  "Revoke the invitation for " + detail.email + "?",
                ) &&
                void change(() =>
                  detail.entry
                    ? dropApi.changeWaitlist("revoke", detail.entry)
                    : dropApi.revokeInvite(detail.invite),
                )
              }
            >
              Revoke invitation
            </button>
          )}
          {canManage && (
            <div className="directory-access">
              <label>
                Account role
                <select
                  value={detail.role}
                  disabled={detail.role === "admin" || busy}
                  onChange={(e) =>
                    void change(() =>
                      dropApi.setUser(detail.account, {
                        role: e.target.value as Role,
                      }),
                    )
                  }
                >
                  <RoleOptions includeAdmin={detail.role === "admin"} />
                </select>
              </label>
              <button
                className="secondary"
                disabled={busy}
                onClick={() =>
                  window.confirm(
                    "Change sign-in access for " + detail.email + "?",
                  ) &&
                  void change(() =>
                    dropApi.setUser(detail.account, {
                      suspended: detail.status !== "suspended",
                    }),
                  )
                }
              >
                {detail.status === "suspended"
                  ? "Restore access"
                  : "Suspend access"}
              </button>
            </div>
          )}
          {detail.account &&
            (detail.role !== "admin" || (Boolean(me.enterprise_demo?.enabled) && !detail.owner)) &&
            detail.unfunded_app_limit !== undefined &&
            detail.funded_app_limit !== undefined && (() => {
              if (metered) {
                const parsedLimit = /^\d+$/.test(limitFunded.trim()) ? Number(limitFunded.trim()) : NaN;
                const currentLimit = Math.max(detail.funded_app_limit ?? 0, detail.unfunded_app_limit ?? 0);
                const valid = Number.isInteger(parsedLimit) && parsedLimit >= 1 && parsedLimit <= 10_000;
                const unchanged = valid && parsedLimit === currentLimit;
                return (
                  <form className="overdraft-config" onSubmit={(e) => void saveUserLimits(e)}>
                    <div className="overdraft-config-copy">
                      <strong>Personal app quota</strong>
                      <span className="quiet">
                        Currently {detail.apps} {detail.apps === 1 ? "app" : "apps"} · quota {currentLimit} {currentLimit === 1 ? "app" : "apps"}.
                      </span>
                    </div>
                    <div className="overdraft-config-controls">
                      <label>
                        Max apps
                        <input
                          type="number"
                          min={1}
                          max={10000}
                          step={1}
                          value={limitFunded}
                          disabled={busy}
                          onChange={(e) => { setLimitFunded(e.target.value); setLimitNotice(""); }}
                        />
                      </label>
                      <button className="primary" type="submit" disabled={busy || !valid || unchanged}>
                        {busy ? "Saving…" : "Save quota"}
                      </button>
                    </div>
                    {limitNotice && <p className="quiet overdraft-notice" role="status">{limitNotice}</p>}
                  </form>
                );
              }
              const parsedU = /^\d+$/.test(limitUnfunded.trim()) ? Number(limitUnfunded.trim()) : NaN;
              const parsedF = /^\d+$/.test(limitFunded.trim()) ? Number(limitFunded.trim()) : NaN;
              const valid =
                Number.isInteger(parsedU) &&
                Number.isInteger(parsedF) &&
                parsedU >= 0 &&
                parsedU <= 10_000 &&
                parsedF >= 1 &&
                parsedF <= 10_000 &&
                parsedU <= parsedF;
              const unchanged =
                valid &&
                parsedU === detail.unfunded_app_limit &&
                parsedF === detail.funded_app_limit;
              return (
                <form className="overdraft-config" onSubmit={(e) => void saveUserLimits(e)}>
                  <div className="overdraft-config-copy">
                    <strong>Personal app limits</strong>
                    <span className="quiet">
                      Currently {detail.apps} {detail.apps === 1 ? "app" : "apps"} · limit {detail.unfunded_app_limit} without credits, {detail.funded_app_limit} with credits.
                    </span>
                  </div>
                  <div className="overdraft-config-controls">
                    <label>
                      Max apps without credits
                      <input
                        type="number"
                        min={0}
                        max={10000}
                        step={1}
                        value={limitUnfunded}
                        disabled={busy}
                        onChange={(e) => { setLimitUnfunded(e.target.value); setLimitNotice(""); }}
                      />
                    </label>
                    <label>
                      Max apps with credits
                      <input
                        type="number"
                        min={1}
                        max={10000}
                        step={1}
                        value={limitFunded}
                        disabled={busy}
                        onChange={(e) => { setLimitFunded(e.target.value); setLimitNotice(""); }}
                      />
                    </label>
                    <button className="primary" type="submit" disabled={busy || !valid || unchanged}>
                      {busy ? "Saving…" : "Save limits"}
                    </button>
                  </div>
                  {limitNotice && <p className="quiet overdraft-notice" role="status">{limitNotice}</p>}
                </form>
              );
            })()}
        </section>
      )}
      {!results && !error && <p role="status">Loading users…</p>}
      {results && (() => {
        const totalPages = Math.max(1, Math.ceil(results.total / pageSize));
        const currentPage = Math.floor(offset / pageSize) + 1;
        return (
        <>
          <div className="row heading directory-pager-bar">
            <p className="quiet">
              {results.users.length
                ? `Page ${currentPage.toLocaleString()} of ${totalPages.toLocaleString()} · ${(offset + 1).toLocaleString()}–${(offset + results.users.length).toLocaleString()} of ${results.total.toLocaleString()} users`
                : "No matching users"}
            </p>
            <div className="row directory-pager-controls">
              <label className="directory-pagesize">
                <span className="quiet">Per page</span>
                <select
                  aria-label="Users per page"
                  value={pageSize}
                  onChange={(e) => {
                    setPageSize(Number(e.target.value));
                    setOffset(0);
                  }}
                >
                  {pageSizeOptions.map((n) => (
                    <option key={n} value={n}>{n}</option>
                  ))}
                </select>
              </label>
              {totalPages > 2 && (
                <form
                  className="directory-page-jump"
                  onSubmit={(e) => {
                    e.preventDefault();
                    const p = Math.min(totalPages, Math.max(1, Math.floor(Number(jumpPage) || 1)));
                    setOffset((p - 1) * pageSize);
                    setJumpPage("");
                  }}
                >
                  <input
                    type="number"
                    min={1}
                    max={totalPages}
                    aria-label="Go to page"
                    placeholder={`Page 1–${totalPages}`}
                    value={jumpPage}
                    onChange={(e) => setJumpPage(e.target.value)}
                  />
                  <button className="secondary" disabled={!jumpPage}>Go</button>
                </form>
              )}
              {totalPages > 2 && (
                <button
                  className="secondary"
                  disabled={offset === 0}
                  onClick={() => setOffset(0)}
                >
                  First
                </button>
              )}
              <button
                className="secondary"
                disabled={offset === 0}
                onClick={() => setOffset(Math.max(0, offset - pageSize))}
              >
                Previous
              </button>
              <button
                className="secondary"
                disabled={offset + pageSize >= results.total}
                onClick={() => setOffset(offset + pageSize)}
              >
                Next
              </button>
              {totalPages > 2 && (
                <button
                  className="secondary"
                  disabled={offset + pageSize >= results.total}
                  onClick={() => setOffset((totalPages - 1) * pageSize)}
                >
                  Last
                </button>
              )}
            </div>
          </div>
          {!!results.users.length && (
            <div className="directory-scroll" tabIndex={0}>
              <table>
                <caption className="visually-hidden">User directory</caption>
                <thead>
                  <tr>
                    {[
                      "Account",
                      "Status",
                      "Role",
                      "Apps",
                      metered ? "Usage (30d)" : "Credits",
                      "Joined",
                    ].map((h) => (
                      <th key={h}>{h}</th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {results.users.map((r) => (
                    <tr key={r.email}>
                      <td>
                        <button className="link" onClick={() => selectDetail(r)}>
                          {r.email}
                        </button>
                        <small>{r.account}</small>
                      </td>
                      <td>
                        <span className={"directory-state " + r.status}>
                          {r.status}
                        </span>
                      </td>
                      <td>{roleLabel(r.role)}</td>
                      <td>{r.apps}</td>
                      <td>
                        <CreditCell
                          user={r}
                          editable={me.admin && !metered}
                          demoMode={Boolean(me.enterprise_demo?.enabled)}
                          metered={metered}
                          refresh={() => setRevision(n => n + 1)}
                        />
                      </td>
                      <td>{formatDate(r.joined)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
        );
      })()}
    </section>
  );
}
