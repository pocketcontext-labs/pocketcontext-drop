import { useCallback, useEffect, useRef, useState } from "react";
import { ShieldAlert, ShieldCheck } from "lucide-react";
import { api } from "./api";
import { formatDate, stateLabels } from "./Apps";
import { phaseLabels } from "./AppPage";
import { productName } from "./Catalog";
import CopyButton from "./CopyButton";
import {
  dropApi,
  type AppDetail,
  type AppDirectoryInput,
  type AppDirectoryResult,
  type AppDirectoryRow,
  type AppDirectorySummary,
  type AppStatus,
  type BillingMode,
} from "./dropApi";
import { message } from "./errors";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { useLiveRefresh } from "./liveRefresh";

type AppFilters = {
  search: string;
  category: "" | "catalog" | "custom";
  status: NonNullable<AppDirectoryInput["status"]>;
  product: string;
  node: string;
  owner: string;
  sort: NonNullable<AppDirectoryInput["sort"]>;
};

const initialFilters: AppFilters = {
  search: "",
  category: "",
  status: "",
  product: "",
  node: "",
  owner: "",
  sort: "",
};

const pageSizeOptions = [25, 50, 100];

interface InspectedApp {
  detail: AppDetail;
  status: AppStatus;
}

function ownerFromHash(hash: string): string {
  const m = /^#\/admin\/apps\?(.*)$/.exec(hash);
  if (!m) return "";
  return (new URLSearchParams(m[1]).get("owner") || "").trim();
}

function phaseStateClass(row: AppDirectoryRow): string {
  if (row.admin_suspended) return "suspended";
  if (row.archived) return "revoked";
  if (
    row.phase === "failed" ||
    row.phase === "unhealthy" ||
    row.phase === "staging_failed" ||
    row.phase === "secret_failed"
  ) {
    return "suspended";
  }
  if (row.phase === "running" || row.phase === "sleeping") return "active";
  if (row.phase === "starting" || row.phase === "deploying" || row.phase === "staging" || row.phase === "pending") {
    return "waiting";
  }
  return "expired";
}

function formatSize(row: Pick<AppDirectoryRow, "memory_mib" | "disk_mib">): string {
  const tier = Math.max(1, Math.round(row.memory_mib / 256));
  const diskGiB = row.disk_mib >= 1024 ? `${(row.disk_mib / 1024).toFixed(row.disk_mib % 1024 === 0 ? 0 : 1)} GiB` : `${row.disk_mib} MiB`;
  return `${tier}× · ${row.memory_mib} MiB / ${diskGiB}`;
}

/** Admins: high-cardinality directory of all Catalog and Custom apps with server-side filtering, pagination, read-only inspection, and per-app kill-switch. */
export default function AdminApps({ billingMode }: { billingMode?: BillingMode } = {}) {
  const metered = billingMode === "metered";
  const [filters, setFilters] = useState<AppFilters>(() => ({
    ...initialFilters,
    owner: typeof location !== "undefined" ? ownerFromHash(location.hash) : "",
  }));
  const [pageSize, setPageSize] = useState(25);
  const [offset, setOffset] = useState(0);
  const [jumpPage, setJumpPage] = useState("");
  const [results, setResults] = useState<AppDirectoryResult>();
  const [summary, setSummary] = useState<AppDirectorySummary>();
  const [revision, setRevision] = useState(0);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [selected, setSelected] = useState<AppDirectoryRow>();
  const [inspected, setInspected] = useState<InspectedApp>();
  const [inspectLoading, setInspectLoading] = useState(false);
  const [inspectError, setInspectError] = useState("");
  const [showSuspendForm, setShowSuspendForm] = useState(false);
  const [suspendReason, setSuspendReason] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const syncOwner = () => {
      const nextOwner = ownerFromHash(location.hash);
      setFilters((prev) => (prev.owner === nextOwner ? prev : { ...prev, owner: nextOwner }));
      setOffset(0);
    };
    window.addEventListener("hashchange", syncOwner);
    return () => window.removeEventListener("hashchange", syncOwner);
  }, []);

  const buildRequest = useCallback((): AppDirectoryInput => {
    const req: AppDirectoryInput = {
      offset,
      limit: pageSize,
    };
    if (filters.search.trim()) req.search = filters.search.trim();
    if (filters.category) req.category = filters.category;
    if (filters.status) req.status = filters.status;
    if (filters.product) req.product = filters.product;
    if (filters.node) req.node = filters.node;
    if (filters.owner) req.owner = filters.owner;
    if (filters.sort) req.sort = filters.sort;
    return req;
  }, [filters, offset, pageSize]);

  const selectedIdRef = useRef<string | undefined>(undefined);
  selectedIdRef.current = selected?.id;

  useEffect(() => {
    let active = true;
    setError("");
    const timer = setTimeout(() => {
      void dropApi
        .appDirectory(buildRequest())
        .then((res) => {
          if (!active) return;
          setResults(res);
          setSummary(res.summary);
          setSelected((prev) =>
            prev ? res.apps.find((a) => a.id === prev.id) ?? prev : undefined,
          );
        })
        .catch((e) => {
          if (active) setError(message(e));
        });
    }, 150);
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [buildRequest, revision]);

  const liveRefresh = useCallback(async () => {
    const res = await dropApi.appDirectory(buildRequest());
    setResults(res);
    setSummary(res.summary);
    setSelected((prev) =>
      prev ? res.apps.find((a) => a.id === prev.id) ?? prev : undefined,
    );
    const inspectedId = selectedIdRef.current;
    if (inspectedId) {
      try {
        const [detail, status] = await Promise.all([
          dropApi.getApp(inspectedId),
          dropApi.appStatus(inspectedId),
        ]);
        if (selectedIdRef.current === inspectedId) {
          setInspected({ detail, status });
        }
      } catch {
        // Keep current inspected snapshot if background refresh fails transiently.
      }
    }
  }, [buildRequest]);

  useLiveRefresh({
    subscribe: (notify) => api.watchAdminDirectory(notify),
    onRefresh: liveRefresh,
    debounceMs: 800,
    pollMs: 45_000,
  });

  function updateFilter<K extends keyof AppFilters>(key: K, value: AppFilters[K]) {
    setFilters((prev) => {
      const next = { ...prev, [key]: value };
      if (key === "category" && value === "custom") {
        next.product = "";
      }
      return next;
    });
    setOffset(0);
  }

  function clearAllFilters() {
    setFilters(initialFilters);
    setOffset(0);
    setJumpPage("");
    if (location.hash.startsWith("#/admin/apps?")) {
      location.hash = "#/admin/apps";
    }
  }

  async function selectApp(row: AppDirectoryRow) {
    setSelected(row);
    setInspected(undefined);
    setInspectError("");
    setShowSuspendForm(false);
    setSuspendReason("");
    setInspectLoading(true);
    try {
      const [detail, status] = await Promise.all([
        dropApi.getApp(row.id),
        dropApi.appStatus(row.id),
      ]);
      setInspected({ detail, status });
    } catch (e) {
      setInspectError(message(e));
    } finally {
      setInspectLoading(false);
    }
  }

  async function applySuspend(row: AppDirectoryRow, suspended: boolean, reason = "") {
    if (busy) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.suspendApp(row.id, suspended, reason);
      setShowSuspendForm(false);
      setSuspendReason("");
      setNotice(
        suspended
          ? `Suspended ${row.slug}. The app is stopped without affecting the owner's account.`
          : `Resumed ${row.slug}.`,
      );
      setSelected((prev) =>
        prev && prev.id === row.id
          ? {
              ...prev,
              admin_suspended: res.app.admin_suspended,
              admin_suspended_reason: res.app.admin_suspended_reason,
              admin_suspended_at: res.app.admin_suspended_at,
              admin_suspended_by: res.app.admin_suspended_by,
              desired_state: res.app.desired_state,
            }
          : prev,
      );
      setRevision((r) => r + 1);
      try {
        const [detail, status] = await Promise.all([
          dropApi.getApp(row.id),
          dropApi.appStatus(row.id),
        ]);
        setInspected({ detail, status });
      } catch {
        // Directory refresh will still reflect updated state.
      }
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  const hasActiveFilters = Boolean(
    filters.search ||
      filters.category ||
      filters.status ||
      filters.product ||
      filters.node ||
      filters.owner ||
      filters.sort,
  );

  return (
    <section className="panel wide official-page" aria-labelledby="admin-apps-title">
      <div className="row heading">
        <div>
          <div className="inline-flex items-center gap-1.5">
            <h2 id="admin-apps-title">Apps</h2>
            <Help topic="admin-apps" />
          </div>
          <p className="quiet" style={{ margin: "0.2rem 0 0" }}>
            Search and inspect catalog and custom apps across all accounts (secret values are never readable) and suspend or resume a single app without affecting its owner.
          </p>
        </div>
      </div>

      <PageExplainer
        id={helpIds.page("admin-apps")}
        topic="admin-apps"
        title="How the Apps directory works"
      />

      {summary && (
        <div className="credit-fleet-grid user-fleet-grid" role="group" aria-label="App fleet overview">
          <button
            type="button"
            className={`credit-fleet-card${filters.category === "" && filters.status === "" ? " active" : ""}`}
            onClick={() => {
              setFilters((f) => ({ ...f, category: "", status: "" }));
              setOffset(0);
            }}
          >
            <span className="credit-stat-label">All active</span>
            <strong>{summary.total.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.category === "catalog" && filters.status !== "archived" ? " active" : ""}`}
            onClick={() => {
              setFilters((f) => ({
                ...f,
                category: f.category === "catalog" ? "" : "catalog",
                status: f.status === "archived" ? "" : f.status,
              }));
              setOffset(0);
            }}
          >
            <span className="credit-stat-label">Catalog</span>
            <strong>{summary.catalog.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.category === "custom" && filters.status !== "archived" ? " active" : ""}`}
            onClick={() => {
              setFilters((f) => ({
                ...f,
                category: f.category === "custom" ? "" : "custom",
                product: f.category === "custom" ? f.product : "",
                status: f.status === "archived" ? "" : f.status,
              }));
              setOffset(0);
            }}
          >
            <span className="credit-stat-label">Custom</span>
            <strong>{summary.custom.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "suspended" ? " active" : ""}${summary.suspended > 0 ? " alert" : ""}`}
            onClick={() => updateFilter("status", filters.status === "suspended" ? "" : "suspended")}
          >
            <span className="credit-stat-label">Suspended</span>
            <strong>{summary.suspended.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "degraded" ? " active" : ""}${summary.degraded > 0 ? " warn" : ""}`}
            onClick={() => updateFilter("status", filters.status === "degraded" ? "" : "degraded")}
          >
            <span className="credit-stat-label">Degraded</span>
            <strong>{summary.degraded.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${filters.status === "archived" ? " active" : ""}`}
            onClick={() => updateFilter("status", filters.status === "archived" ? "" : "archived")}
          >
            <span className="credit-stat-label">Archived</span>
            <strong>{summary.archived.toLocaleString()}</strong>
          </button>
        </div>
      )}

      <div className="directory-filters">
        <label>
          Search apps
          <input
            type="search"
            placeholder="Name, slug, ID, owner, product, node"
            value={filters.search}
            onChange={(e) => updateFilter("search", e.target.value)}
          />
        </label>
        <label>
          Category
          <select
            value={filters.category}
            onChange={(e) => updateFilter("category", e.target.value as AppFilters["category"])}
          >
            <option value="">All</option>
            <option value="catalog">Catalog</option>
            <option value="custom">Custom</option>
          </select>
        </label>
        <label>
          Status
          <select
            value={filters.status}
            onChange={(e) => updateFilter("status", e.target.value as AppFilters["status"])}
          >
            <option value="">All active</option>
            <option value="active">Not suspended</option>
            <option value="suspended">Suspended by admin</option>
            <option value="degraded">Degraded</option>
            <option value="incidents">With open incidents</option>
            <option value="running">Running</option>
            <option value="sleeping">Sleeping</option>
            <option value="stopped">Stopped</option>
            <option value="unplaced">Unplaced</option>
            <option value="archived">Archived</option>
          </select>
        </label>
        <label>
          Product
          <select
            value={filters.product}
            disabled={filters.category === "custom"}
            onChange={(e) => updateFilter("product", e.target.value)}
          >
            <option value="">All</option>
            {(summary?.products ?? []).map((p) => (
              <option key={p} value={p}>
                {productName(p)}
              </option>
            ))}
          </select>
        </label>
        <label>
          Node
          <select
            value={filters.node}
            onChange={(e) => updateFilter("node", e.target.value)}
          >
            <option value="">All</option>
            <option value="unplaced">Unplaced</option>
            {(summary?.nodes ?? []).map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </label>
        <label>
          Sort by
          <select
            value={filters.sort}
            onChange={(e) => updateFilter("sort", e.target.value as AppFilters["sort"])}
          >
            <option value="">Newest first</option>
            <option value="oldest">Oldest first</option>
            <option value="name">Name (A–Z)</option>
            <option value="owner">Owner (A–Z)</option>
            <option value="size_desc">Largest size</option>
            <option value="incidents_desc">Most open incidents</option>
          </select>
        </label>
        <button
          type="button"
          className="secondary"
          disabled={!hasActiveFilters}
          onClick={clearAllFilters}
        >
          Clear filters
        </button>
      </div>

      {filters.owner && (
        <div className="row" role="status" style={{ justifyContent: "space-between", alignItems: "center", marginBottom: "0.5rem" }}>
          <span className="quiet">
            Filtered to owner: <code>{filters.owner}</code>
          </span>
          <button
            type="button"
            className="link"
            onClick={() => {
              updateFilter("owner", "");
              if (location.hash.startsWith("#/admin/apps?")) {
                location.hash = "#/admin/apps";
              }
            }}
          >
            Show all owners
          </button>
        </div>
      )}

      {error && <p role="alert" className="error">{error}</p>}
      {notice && <p role="status" className="quiet">{notice}</p>}

      {selected && (
        <section className="directory-detail" aria-label={`Inspect ${selected.name}`}>
          <div className="row heading">
            <div className="flex items-center gap-2 flex-wrap">
              <h3 style={{ margin: 0 }}>{selected.name}</h3>
              <code className="slug">{selected.slug}</code>
              {selected.developer_private ? (
                <span className="dashboard-tier">Custom</span>
              ) : (
                <span className="pc-chip pc-chip--neutral">
                  {selected.product ? `Catalog · ${productName(selected.product)}` : "Catalog"}
                  {selected.installed_version ? ` v${selected.installed_version}` : ""}
                </span>
              )}
              {selected.admin_suspended && (
                <span className="pc-chip pc-chip--danger">Suspended by admin</span>
              )}
              {selected.archived && (
                <span className="pc-chip pc-chip--neutral">Archived</span>
              )}
            </div>
            <button
              type="button"
              className="link"
              onClick={() => {
                setSelected(undefined);
                setInspected(undefined);
                setShowSuspendForm(false);
              }}
            >
              Close
            </button>
          </div>

          <div className="row directory-detail-meta">
            <p>
              <span className={"directory-state " + phaseStateClass(selected)}>
                {selected.admin_suspended ? "suspended" : phaseLabels[selected.phase] || selected.phase}
              </span>{" "}
              · {selected.owner_email || selected.owner} · <code>{selected.id}</code>
            </p>
            <div className="row">
              <CopyButton text={selected.id} label="Copy ID" />
              <button
                type="button"
                className="secondary"
                onClick={() => updateFilter("owner", selected.owner)}
              >
                Owner&apos;s apps
              </button>
              <a
                className="button secondary"
                href={`#/credits?account=${encodeURIComponent(selected.owner)}`}
              >
                {metered ? "View usage →" : "View credits →"}
              </a>
              {selected.admin_suspended ? (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() => void applySuspend(selected, false)}
                >
                  <ShieldCheck size={14} aria-hidden="true" style={{ marginRight: "0.3rem", verticalAlign: "-2px" }} />
                  {busy ? "Resuming…" : "Resume app"}
                </button>
              ) : (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() => {
                    setShowSuspendForm((prev) => !prev);
                    setSuspendReason("");
                  }}
                >
                  <ShieldAlert size={14} aria-hidden="true" style={{ marginRight: "0.3rem", verticalAlign: "-2px" }} />
                  Suspend app
                </button>
              )}
            </div>
          </div>

          {selected.admin_suspended && selected.admin_suspended_reason && (
            <p className="text-xs text-[var(--pc-danger)]" style={{ margin: "0.25rem 0 0.5rem" }}>
              Suspension reason: {selected.admin_suspended_reason}
            </p>
          )}

          {showSuspendForm && !selected.admin_suspended && (
            <form
              className="overdraft-config"
              onSubmit={(e) => {
                e.preventDefault();
                void applySuspend(selected, true, suspendReason);
              }}
            >
              <div className="overdraft-config-copy">
                <strong>Suspend {selected.slug}</strong>
                <span className="quiet">
                  Stops this app immediately and prevents starts or deploys until resumed. The owner&apos;s account and other apps remain unaffected.
                </span>
              </div>
              <div className="overdraft-config-controls">
                <input
                  type="text"
                  maxLength={300}
                  aria-label="Suspension reason"
                  placeholder="Optional reason shown to the owner…"
                  value={suspendReason}
                  disabled={busy}
                  onChange={(e) => setSuspendReason(e.target.value)}
                />
                <button type="submit" className="primary" disabled={busy}>
                  {busy ? "Suspending…" : "Confirm suspend"}
                </button>
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() => {
                    setShowSuspendForm(false);
                    setSuspendReason("");
                  }}
                >
                  Cancel
                </button>
              </div>
            </form>
          )}

          {inspectLoading && <p className="quiet">Loading app details…</p>}
          {inspectError && <p role="alert" className="error">{inspectError}</p>}
          {inspected && (
            <div className="rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3 text-xs flex flex-col gap-2 mt-2">
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2">
                <div>
                  <span className="text-[var(--pc-text-muted)]">Hostname: </span>
                  <code>{inspected.detail.app.hostname || "—"}</code>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Phase: </span>
                  <strong>{phaseLabels[inspected.status.phase] || inspected.status.phase}</strong>
                  {inspected.status.message ? ` — ${inspected.status.message}` : ""}
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Node: </span>
                  <code>{inspected.status.node || (inspected.status.placed ? "placed" : "unplaced")}</code>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Desired state: </span>
                  <span>{stateLabels[inspected.detail.app.desired_state]}</span>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Executable: </span>
                  <code>{inspected.detail.app.executable_name}</code>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Deployment: </span>
                  <code>{inspected.status.deployment_id}</code>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Resources: </span>
                  <span>{formatSize(selected)} · {selected.vcpu} vCPU</span>
                </div>
                <div>
                  <span className="text-[var(--pc-text-muted)]">Created: </span>
                  <span>{formatDate(selected.created)}</span>
                </div>
              </div>
              <div className="flex items-center gap-1.5 flex-wrap">
                <span className="text-[var(--pc-text-muted)]">Secrets (metadata only):</span>
                {inspected.detail.secrets.length === 0 ? (
                  <span>None</span>
                ) : (
                  inspected.detail.secrets.map((s) => (
                    <code
                      key={s.name}
                      className="px-1.5 py-0.5 rounded bg-[var(--pc-surface)] border border-[var(--pc-border)]"
                    >
                      {s.name} ({s.length}B · {s.set_via})
                    </code>
                  ))
                )}
              </div>
            </div>
          )}
        </section>
      )}

      {!results && !error && <p role="status">Loading apps…</p>}
      {results && (() => {
        const totalPages = Math.max(1, Math.ceil(results.total / pageSize));
        const currentPage = Math.floor(offset / pageSize) + 1;
        return (
          <>
            <div className="row heading directory-pager-bar">
              <p className="quiet">
                {results.apps.length
                  ? `Page ${currentPage.toLocaleString()} of ${totalPages.toLocaleString()} · ${(offset + 1).toLocaleString()}–${(offset + results.apps.length).toLocaleString()} of ${results.total.toLocaleString()} apps`
                  : "No matching apps"}
              </p>
              <div className="row directory-pager-controls">
                <label className="directory-pagesize">
                  <span className="quiet">Per page</span>
                  <select
                    aria-label="Apps per page"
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
                    <button type="submit" className="secondary" disabled={!jumpPage}>Go</button>
                  </form>
                )}
                {totalPages > 2 && (
                  <button
                    type="button"
                    className="secondary"
                    disabled={offset === 0}
                    onClick={() => setOffset(0)}
                  >
                    First
                  </button>
                )}
                <button
                  type="button"
                  className="secondary"
                  disabled={offset === 0}
                  onClick={() => setOffset(Math.max(0, offset - pageSize))}
                >
                  Previous
                </button>
                <button
                  type="button"
                  className="secondary"
                  disabled={offset + pageSize >= results.total}
                  onClick={() => setOffset(offset + pageSize)}
                >
                  Next
                </button>
                {totalPages > 2 && (
                  <button
                    type="button"
                    className="secondary"
                    disabled={offset + pageSize >= results.total}
                    onClick={() => setOffset((totalPages - 1) * pageSize)}
                  >
                    Last
                  </button>
                )}
              </div>
            </div>

            {!!results.apps.length && (
              <div className="directory-scroll" tabIndex={0}>
                <table>
                  <caption className="visually-hidden">App directory</caption>
                  <thead>
                    <tr>
                      <th>App</th>
                      <th>Type</th>
                      <th>Owner</th>
                      <th>Status</th>
                      <th>Node</th>
                      <th>Size</th>
                      <th>Created</th>
                    </tr>
                  </thead>
                  <tbody>
                    {results.apps.map((r) => (
                      <tr key={r.id}>
                        <td>
                          <button
                            type="button"
                            className="link"
                            onClick={() => void selectApp(r)}
                          >
                            {r.name}
                          </button>
                          <small>{r.slug}</small>
                        </td>
                        <td>
                          {r.developer_private ? (
                            <span className="dashboard-tier">Custom</span>
                          ) : (
                            <>
                              <span>{r.product ? productName(r.product) : "Catalog"}</span>
                              {r.installed_version && <small>v{r.installed_version}</small>}
                            </>
                          )}
                        </td>
                        <td>
                          <button
                            type="button"
                            className="link"
                            title={`Filter apps owned by ${r.owner_email || r.owner}`}
                            onClick={() => updateFilter("owner", r.owner)}
                          >
                            {r.owner_email || r.owner}
                          </button>
                          <small>
                            {r.owner}
                            {r.owner_suspended ? " · account suspended" : ""}
                          </small>
                        </td>
                        <td>
                          <span className={"directory-state " + phaseStateClass(r)}>
                            {r.admin_suspended ? "suspended" : phaseLabels[r.phase] || r.phase}
                          </span>
                          {r.open_incidents > 0 && (
                            <small style={{ color: "var(--pc-danger)" }}>
                              {r.open_incidents} {r.open_incidents === 1 ? "incident" : "incidents"}
                            </small>
                          )}
                        </td>
                        <td>{r.node_name || <span className="quiet">Unplaced</span>}</td>
                        <td>{formatSize(r)}</td>
                        <td>{formatDate(r.created)}</td>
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
