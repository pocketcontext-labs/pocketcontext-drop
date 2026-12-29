import { useEffect, useState } from "react";
import CopyButton from "./CopyButton";
import "./releases.css";
import {
  op,
  type App,
  type CatalogListing,
  type CatalogListingDefaults,
  type CatalogListingResolved,
} from "./dropApi";
import { message } from "./errors";
import { productName } from "./Catalog";
import { CatalogAppIcon } from "./CatalogIcons";
import {
  CatalogListingEditorModal,
  CatalogListingsImportModal,
} from "./CatalogListingEditor";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";

type CatalogAppRow = {
  product: string;
  prefix?: string;
  display_name?: string;
  category?: string;
  icon?: string;
  sort_order?: number;
  has_custom_listing?: boolean;
  listing?: CatalogListing | null;
  manifest_defaults?: CatalogListingDefaults;
  current_version?: string;
  current_sha256?: string;
  current_size_bytes?: number;
  current_published?: number;
  minimum_multiplier?: number;
  retired?: boolean;
  staged_count?: number;
  staged_version?: string;
  total_releases?: number;
  active_installs?: number;
  behind_count?: number;
  updated?: number;
};

type CatalogAppsSummary = {
  total_apps: number;
  active_apps: number;
  staged_apps: number;
  retired_apps: number;
  total_releases: number;
  staged_releases: number;
  pending_submissions: number;
};

type CatalogAppsResult = {
  apps: CatalogAppRow[];
  total: number;
  summary?: CatalogAppsSummary;
};

type CatalogReleaseRow = {
  product: string;
  prefix?: string;
  version: string;
  sha256: string;
  size_bytes: number;
  minimum_multiplier: number;
  published: number;
  archived: boolean;
  state: "staged" | "current" | "previous";
  commit_url?: string;
  built_by?: string;
  installs: number;
};

type CatalogReleaseCounts = {
  in_use: number;
  staged: number;
  current: number;
  previous: number;
  all: number;
};

type CatalogAppDetailInfo = {
  product: string;
  prefix: string;
  display_name?: string;
  active_installs: number;
  behind_count: number;
  retired: boolean;
  listing?: CatalogListing | null;
  manifest_defaults?: CatalogListingDefaults;
  resolved?: CatalogListingResolved;
};

type CatalogReleasesResult = {
  releases: CatalogReleaseRow[];
  total: number;
  counts?: CatalogReleaseCounts;
  app?: CatalogAppDetailInfo;
  current?: CatalogReleaseRow | null;
  staged?: CatalogReleaseRow[];
};

type Submission = {
  commit_url: string;
  submitted_by: string;
  submitted_by_email?: string;
  submitted_at?: number;
};

type SubmissionsResult = {
  submissions: Submission[];
  total?: number;
};

type AdminView = "apps" | "app" | "queue" | "all";
type ReleaseStateFilter = "in_use" | "staged" | "previous" | "all";

const PAGE_SIZE = 25;

function validCatalogPrefix(prefix: string) {
  return (
    /^[a-z](?:[a-z0-9-]{0,14}[a-z0-9])?$/.test(prefix) &&
    prefix !== "dev" &&
    !prefix.startsWith("dev-")
  );
}

function formatMiB(bytes: number) {
  return `${(bytes / 1048576).toFixed(1)} MiB`;
}

function shortDigest(sha: string) {
  return sha.length > 16 ? `${sha.slice(0, 8)}…${sha.slice(-7)}` : sha;
}

function formatEpoch(sec?: number) {
  if (!sec || sec < 1_000_000_000) return "—";
  const diff = Math.max(0, Math.floor(Date.now() / 1000) - sec);
  if (diff < 60) return "just now";
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  if (diff < 86400 * 30) return `${Math.floor(diff / 86400)}d ago`;
  return new Date(sec * 1000).toLocaleDateString();
}

function StatePill({ state }: { state: CatalogReleaseRow["state"] }) {
  if (state === "staged") return <span className="release-pill staged">Manifest checked</span>;
  if (state === "current") return <span className="release-pill current">Current</span>;
  return <span className="release-pill previous">Previous</span>;
}

function Pager({
  page,
  total,
  pageSize,
  unit,
  onPage,
}: {
  page: number;
  total: number;
  pageSize: number;
  unit: string;
  onPage: (next: number) => void;
}) {
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(page, totalPages);
  const start = total === 0 ? 0 : (safePage - 1) * pageSize + 1;
  const end = Math.min(total, safePage * pageSize);
  return (
    <div className="release-pager">
      <span className="quiet tabular">
        {total > 0
          ? `${start.toLocaleString()}–${end.toLocaleString()} of ${total.toLocaleString()} ${unit}`
          : `No matching ${unit}`}
      </span>
      {totalPages > 1 && (
        <div className="release-pager-controls">
          <button
            type="button"
            className="secondary"
            disabled={safePage <= 1}
            onClick={() => onPage(safePage - 1)}
          >
            Previous
          </button>
          <span className="release-pager-jump">
            <span>Page</span>
            <input
              type="number"
              min={1}
              max={totalPages}
              value={safePage}
              aria-label={`Jump to ${unit} page`}
              onChange={(e) => {
                const parsed = Number(e.target.value);
                if (Number.isFinite(parsed) && parsed >= 1) {
                  onPage(Math.min(totalPages, Math.floor(parsed)));
                }
              }}
            />
            <span>of {totalPages.toLocaleString()}</span>
          </span>
          <button
            type="button"
            className="secondary"
            disabled={safePage >= totalPages}
            onClick={() => onPage(safePage + 1)}
          >
            Next
          </button>
        </div>
      )}
    </div>
  );
}

export function OfficialReleases() {
  const [view, setView] = useState<AdminView>("apps");
  const [selectedProduct, setSelectedProduct] = useState("");
  const [revision, setRevision] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [status, setStatus] = useState("");

  // Apps directory state
  const [appSearch, setAppSearch] = useState("");
  const [appStatus, setAppStatus] = useState("");
  const [appSort, setAppSort] = useState("updated");
  const [appPage, setAppPage] = useState(1);
  const [appsData, setAppsData] = useState<CatalogAppsResult>();

  // App detail releases state
  const [relSearch, setRelSearch] = useState("");
  const [relState, setRelState] = useState<ReleaseStateFilter>("in_use");
  const [relPage, setRelPage] = useState(1);
  const [appRels, setAppRels] = useState<CatalogReleasesResult>();

  // Global all releases state
  const [allSearch, setAllSearch] = useState("");
  const [allState, setAllState] = useState("all");
  const [allPage, setAllPage] = useState(1);
  const [allRels, setAllRels] = useState<CatalogReleasesResult>();

  // Review queue state (staged + submissions)
  const [queueSearch, setQueueSearch] = useState("");
  const [queueStagedPage, setQueueStagedPage] = useState(1);
  const [queueSubPage, setQueueSubPage] = useState(1);
  const [queueStaged, setQueueStaged] = useState<CatalogReleasesResult>();
  const [submissions, setSubmissions] = useState<SubmissionsResult>({ submissions: [], total: 0 });
  const [submissionsError, setSubmissionsError] = useState("");

  // Stage dialog state
  const [stageOpen, setStageOpen] = useState(false);
  const [stageProduct, setStageProduct] = useState("");
  const [stageCommit, setStageCommit] = useState("");
  const [stageVersion, setStageVersion] = useState("");
  const [stageFile, setStageFile] = useState<File>();
  const [stageSuggestions, setStageSuggestions] = useState<CatalogAppRow[]>([]);

  // Publish dialog state
  const [publishTarget, setPublishTarget] = useState<CatalogReleaseRow | null>(null);
  const [publishPrefix, setPublishPrefix] = useState("");
  const [publishHasPrior, setPublishHasPrior] = useState(false);
  const [publishInstalls, setPublishInstalls] = useState(0);
  const [publishCurrentVersion, setPublishCurrentVersion] = useState("");
  const [publishConfirmed, setPublishConfirmed] = useState(false);

  // Admin force-upgrade dialog state
  const [upgradeModal, setUpgradeModal] = useState<CatalogReleaseRow | null>(null);
  const [behindApps, setBehindApps] = useState<App[]>([]);
  const [behindLoading, setBehindLoading] = useState(false);
  const [behindError, setBehindError] = useState("");

  // Catalog card editor & JSON import dialogs
  const [editListingOpen, setEditListingOpen] = useState(false);
  const [importListingsOpen, setImportListingsOpen] = useState(false);

  async function exportListingsJSON() {
    await act(async () => {
      const exported: Record<string, unknown>[] = [];
      for (let offset = 0; ; offset += 500) {
        const page = await op<CatalogAppsResult>("catalog.apps", {
          sort: "order",
          limit: 500,
          offset,
        });
        for (const item of page.apps) {
          const listing = item.listing;
          exported.push({
            product: item.product,
            display_name: listing?.display_name || item.display_name || productName(item.product),
            ...(listing?.category || item.category ? { category: listing?.category || item.category } : {}),
            ...(listing?.tagline ? { tagline: listing.tagline } : {}),
            ...(listing?.description ? { description: listing.description } : {}),
            ...(listing?.highlights?.length ? { highlights: listing.highlights } : {}),
            ...(listing?.docs_url ? { docs_url: listing.docs_url } : {}),
            ...(listing?.icon || item.icon ? { icon: listing?.icon || item.icon } : {}),
            ...(listing?.badge ? { badge: listing.badge } : {}),
            sort_order: listing?.sort_order ?? item.sort_order ?? 1000,
            ...(listing?.create_notice ? { create_notice: listing.create_notice } : {}),
            ...(listing?.custom_domain_notice ? { custom_domain_notice: listing.custom_domain_notice } : {}),
            ...(listing?.custom_domain_placeholder ? { custom_domain_placeholder: listing.custom_domain_placeholder } : {}),
            public_deeplink: listing ? listing.public_deeplink : true,
          });
        }
        if (offset + page.apps.length >= page.total || page.apps.length === 0) break;
      }
      const bundle = {
        schema: "drop.catalog-listings/v1",
        listings: exported,
      };
      const blob = new Blob([JSON.stringify(bundle, null, 2) + "\n"], {
        type: "application/json",
      });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = "catalog-listings.json";
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      return `Exported ${exported.length} catalog ${exported.length === 1 ? "listing" : "listings"} to catalog-listings.json.`;
    });
  }

  async function openForceUpgradeDialog(current: CatalogReleaseRow) {
    setUpgradeModal(current);
    setBehindApps([]);
    setBehindError("");
    setBehindLoading(true);
    try {
      const found: App[] = [];
      for (let offset = 0; ; offset += 500) {
        const page = await op<{ apps: App[]; has_more: boolean }>("app.list", {
          all: true,
          limit: 500,
          offset,
        });
        for (const item of page.apps) {
          if (
            !item.developer_private &&
            !item.archived &&
            item.product === current.product &&
            item.target_sha256 !== current.sha256
          ) {
            found.push(item);
          }
        }
        if (!page.has_more || !page.apps.length) break;
      }
      setBehindApps(found);
    } catch (e) {
      setBehindError(message(e));
    } finally {
      setBehindLoading(false);
    }
  }

  // Close dialogs on Escape
  useEffect(() => {
    if (!stageOpen && !publishTarget && !upgradeModal && !editListingOpen && !importListingsOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !busy) {
        setStageOpen(false);
        setPublishTarget(null);
        setUpgradeModal(null);
        setEditListingOpen(false);
        setImportListingsOpen(false);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [stageOpen, publishTarget, upgradeModal, editListingOpen, importListingsOpen, busy]);

  // Load Apps directory & summary counts
  useEffect(() => {
    let active = true;
    const timer = window.setTimeout(() => {
      op<CatalogAppsResult>("catalog.apps", {
        search: appSearch,
        status: appStatus,
        sort: appSort,
        limit: PAGE_SIZE,
        offset: (appPage - 1) * PAGE_SIZE,
      })
        .then((res) => {
          if (active) setAppsData(res);
        })
        .catch((e) => {
          if (active) setError(message(e));
        });
    }, appSearch ? 120 : 0);
    return () => {
      active = false;
      window.clearTimeout(timer);
    };
  }, [appSearch, appStatus, appSort, appPage, revision]);

  // Load selected App's releases
  useEffect(() => {
    if (view !== "app" || !selectedProduct) return;
    let active = true;
    const timer = window.setTimeout(() => {
      op<CatalogReleasesResult>("catalog.releases", {
        product: selectedProduct,
        state: relState,
        search: relSearch,
        limit: PAGE_SIZE,
        offset: (relPage - 1) * PAGE_SIZE,
      })
        .then((res) => {
          if (active) setAppRels(res);
        })
        .catch((e) => {
          if (active) setError(message(e));
        });
    }, relSearch ? 120 : 0);
    return () => {
      active = false;
      window.clearTimeout(timer);
    };
  }, [view, selectedProduct, relState, relSearch, relPage, revision]);

  // Load Global All Releases
  useEffect(() => {
    if (view !== "all") return;
    let active = true;
    const timer = window.setTimeout(() => {
      op<CatalogReleasesResult>("catalog.releases", {
        state: allState,
        search: allSearch,
        limit: PAGE_SIZE,
        offset: (allPage - 1) * PAGE_SIZE,
      })
        .then((res) => {
          if (active) setAllRels(res);
        })
        .catch((e) => {
          if (active) setError(message(e));
        });
    }, allSearch ? 120 : 0);
    return () => {
      active = false;
      window.clearTimeout(timer);
    };
  }, [view, allState, allSearch, allPage, revision]);

  // Load Review Queue (staged builds + submitted commits)
  useEffect(() => {
    if (view !== "queue") return;
    let active = true;
    const timer = window.setTimeout(() => {
      op<CatalogReleasesResult>("catalog.releases", {
        state: "staged",
        search: queueSearch,
        limit: PAGE_SIZE,
        offset: (queueStagedPage - 1) * PAGE_SIZE,
      })
        .then((res) => {
          if (active) setQueueStaged(res);
        })
        .catch((e) => {
          if (active) setError(message(e));
        });
      op<SubmissionsResult>("catalog.submissions", {
        search: queueSearch,
        limit: PAGE_SIZE,
        offset: (queueSubPage - 1) * PAGE_SIZE,
      })
        .then((res) => {
          if (active) {
            setSubmissions(res);
            setSubmissionsError("");
          }
        })
        .catch((e) => {
          if (active) setSubmissionsError(message(e));
        });
    }, queueSearch ? 120 : 0);
    return () => {
      active = false;
      window.clearTimeout(timer);
    };
  }, [view, queueSearch, queueStagedPage, queueSubPage, revision]);

  // Load Stage combobox suggestions from catalog.apps
  useEffect(() => {
    if (!stageOpen) return;
    let active = true;
    const timer = window.setTimeout(() => {
      op<CatalogAppsResult>("catalog.apps", {
        search: stageProduct,
        limit: 12,
        offset: 0,
      })
        .then((res) => {
          if (active) setStageSuggestions(res.apps ?? []);
        })
        .catch(() => {});
    }, 80);
    return () => {
      active = false;
      window.clearTimeout(timer);
    };
  }, [stageOpen, stageProduct, revision]);

  async function act(fn: () => Promise<string>) {
    if (busy) return;
    setBusy(true);
    setError("");
    setStatus("");
    try {
      setStatus(await fn());
      setRevision((n) => n + 1);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  function openAppDetail(product: string) {
    setSelectedProduct(product);
    setRelSearch("");
    setRelState("in_use");
    setRelPage(1);
    setAppRels(undefined);
    setView("app");
  }

  function openStageDialog(prefillProduct = "", prefillCommit = "") {
    setStageProduct(prefillProduct);
    setStageCommit(prefillCommit);
    setStageVersion("");
    setStageFile(undefined);
    setError("");
    setStageOpen(true);
  }

  async function openPublishDialog(rel: CatalogReleaseRow) {
    setPublishTarget(rel);
    setPublishPrefix(rel.prefix || rel.product);
    setPublishConfirmed(false);
    setPublishHasPrior(false);
    setPublishInstalls(0);
    setPublishCurrentVersion("");
    try {
      const info = await op<CatalogReleasesResult>("catalog.releases", {
        product: rel.product,
        state: "in_use",
        limit: 1,
        offset: 0,
      });
      const hasPrior =
        ((info.counts?.current ?? 0) + (info.counts?.previous ?? 0)) > 0;
      setPublishHasPrior(hasPrior);
      setPublishInstalls(info.app?.active_installs ?? 0);
      setPublishCurrentVersion(info.current?.version ?? "");
      if (info.app?.prefix) setPublishPrefix(info.app.prefix);
    } catch {
      // Fall back to release row metadata.
    }
  }

  const summary = appsData?.summary;
  const totalApps = summary?.total_apps ?? appsData?.total ?? 0;
  const totalReleases = summary?.total_releases ?? 0;
  const queueCount =
    (summary?.staged_releases ?? 0) + (summary?.pending_submissions ?? 0);

  const exactStageMatch = stageSuggestions.find(
    (a) => a.product === stageProduct.trim(),
  );

  return (
    <section className="panel wide official-page release-page">
      {view === "app" && selectedProduct ? (
        <>
          <div className="row heading">
            <div className="listing-detail-title">
              <CatalogAppIcon kind={appRels?.app?.resolved?.icon} />
              <div>
                <h2>{appRels?.app?.display_name || productName(selectedProduct)}</h2>
                <p className="quiet tabular release-sub">
                  <code>{selectedProduct}</code>
                  {appRels?.app?.resolved?.category && (
                    <> · {appRels.app.resolved.category}</>
                  )}
                  {appRels?.app?.prefix && (
                    <>
                      {" "}
                      · prefix <code>{appRels.app.prefix}</code>
                    </>
                  )}
                  {appRels?.app && (
                    <>
                      {" "}
                      · {appRels.app.active_installs.toLocaleString()} active{" "}
                      {appRels.app.active_installs === 1 ? "install" : "installs"}
                    </>
                  )}
                  {appRels?.counts && (
                    <> · {appRels.counts.all.toLocaleString()} releases</>
                  )}
                </p>
              </div>
            </div>
            <div className="release-head-actions">
              <button
                type="button"
                className="secondary"
                onClick={() => setView("apps")}
              >
                ← All apps ({totalApps.toLocaleString()})
              </button>
              <button
                type="button"
                className="secondary"
                disabled={busy || !appRels?.app}
                onClick={() => setEditListingOpen(true)}
              >
                Edit catalog card
              </button>
              {appRels?.current && (
                <button
                  type="button"
                  className="secondary release-archive"
                  disabled={busy}
                  onClick={() => {
                    const cur = appRels.current;
                    if (!cur) return;
                    if (
                      window.confirm(
                        `Retire ${productName(cur.product)} (${cur.version}) from the catalog? Existing apps keep running, and retiring never rolls back to an older version.`,
                      )
                    ) {
                      void act(async () => {
                        await op("catalog.archive", { sha256: cur.sha256 });
                        return `${productName(cur.product)} retired from catalog.`;
                      });
                    }
                  }}
                >
                  Retire app
                </button>
              )}
              <button
                type="button"
                className="secondary"
                onClick={() => openStageDialog(selectedProduct)}
              >
                Stage release
              </button>
            </div>
          </div>

          {error && <p role="alert">{error}</p>}
          {status && <p role="status">{status}</p>}

          {appRels && (
            <>
              <div className="release-pinned-grid">
                {appRels.current ? (
                  <div className="release-pinned-card">
                    <div className="release-pinned-label">
                      <span>Current release (new installs &amp; upgrades)</span>
                      <span className="release-pill current">Current</span>
                    </div>
                    <div className="release-pinned-version">
                      <code>{appRels.current.version}</code>
                      <span className="quiet">
                        {formatMiB(appRels.current.size_bytes)}
                      </span>
                    </div>
                    <div className="release-pinned-foot">
                      <span className="release-digest">
                        <code title={appRels.current.sha256}>
                          sha256: {shortDigest(appRels.current.sha256)}
                        </code>
                        <CopyButton
                          text={appRels.current.sha256}
                          icon
                          label={`Copy SHA-256 for ${productName(appRels.current.product)} ${appRels.current.version}`}
                        />
                      </span>
                      <span className="quiet tabular">
                        {appRels.current.installs} on current ·{" "}
                        {appRels.app?.behind_count ?? 0} can upgrade
                        {(appRels.app?.behind_count ?? 0) > 0 && (
                          <>
                            {" "}
                            <button
                              type="button"
                              className="secondary release-btn-sm"
                              disabled={busy}
                              onClick={() => void openForceUpgradeDialog(appRels.current!)}
                            >
                              Force upgrade…
                            </button>
                          </>
                        )}
                      </span>
                    </div>
                  </div>
                ) : (
                  <div className="release-pinned-card">
                    <div className="release-pinned-label">
                      <span>Catalog status</span>
                      <span className="release-pill retired">Retired</span>
                    </div>
                    <p className="quiet" style={{ margin: 0 }}>
                      No current release. Existing installs keep running; stage
                      and publish a forward release to reopen this app in the
                      catalog.
                    </p>
                  </div>
                )}

                {appRels.staged && appRels.staged.length > 0 && (
                  <div className="release-pinned-card staged-highlight">
                    <div className="release-pinned-label">
                      <span>Ready to publish</span>
                      <span className="release-pill staged">
                        {appRels.staged.length} staged
                      </span>
                    </div>
                    <div className="release-pinned-version">
                      <code>{appRels.staged[0].version}</code>
                      <span className="quiet">
                        {formatMiB(appRels.staged[0].size_bytes)}
                      </span>
                    </div>
                    <div className="release-pinned-foot">
                      {appRels.staged[0].commit_url ? (
                        <a href={appRels.staged[0].commit_url}>
                          Reviewed commit
                        </a>
                      ) : (
                        <span className="quiet">Source commit required</span>
                      )}
                      <button
                        type="button"
                        className="primary release-btn-sm"
                        disabled={busy || !appRels.staged[0].commit_url}
                        onClick={() => void openPublishDialog(appRels.staged![0])}
                      >
                        Publish release
                      </button>
                    </div>
                  </div>
                )}
              </div>

              {appRels.counts && (
                <div className="release-chips" role="group" aria-label="Filter releases">
                  {(
                    [
                      ["in_use", "In use & staged", appRels.counts.in_use],
                      ["staged", "Staged", appRels.counts.staged],
                      ["previous", "Previous", appRels.counts.previous],
                      ["all", "All history", appRels.counts.all],
                    ] as const
                  ).map(([key, label, n]) => (
                    <button
                      key={key}
                      type="button"
                      className={`release-chip ${relState === key ? "active" : ""}`}
                      onClick={() => {
                        setRelState(key);
                        setRelPage(1);
                      }}
                    >
                      {label} <span className="release-chip-n">{n.toLocaleString()}</span>
                    </button>
                  ))}
                </div>
              )}

              <div className="release-filters">
                <label className="release-search-field">
                  Search {productName(selectedProduct)} releases
                  <input
                    type="search"
                    placeholder="Version, SHA-256 prefix, or commit…"
                    value={relSearch}
                    onChange={(e) => {
                      setRelSearch(e.target.value);
                      setRelPage(1);
                    }}
                  />
                </label>
              </div>

              <Pager
                page={relPage}
                total={appRels.total}
                pageSize={PAGE_SIZE}
                unit="releases"
                onPage={setRelPage}
              />

              <div className="release-table-wrap">
                <table className="release-table">
                  <thead>
                    <tr>
                      <th>Version</th>
                      <th>State</th>
                      <th>Running</th>
                      <th>Size</th>
                      <th>SHA-256</th>
                      <th>Commit</th>
                      <th>Date</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {appRels.releases.map((r) => (
                      <tr key={r.sha256}>
                        <td>
                          <code>{r.version}</code>
                        </td>
                        <td>
                          <StatePill state={r.state} />
                        </td>
                        <td className="tabular">
                          {r.installs > 0 ? (
                            <>
                              <strong>{r.installs}</strong>{" "}
                              <span className="quiet">
                                {r.installs === 1 ? "app" : "apps"}
                              </span>
                            </>
                          ) : (
                            <span className="quiet">0</span>
                          )}
                        </td>
                        <td className="quiet tabular">{formatMiB(r.size_bytes)}</td>
                        <td>
                          <span className="release-digest">
                            <code title={r.sha256}>
                              sha256: {shortDigest(r.sha256)}
                            </code>
                            <CopyButton
                              text={r.sha256}
                              icon
                              label={`Copy SHA-256 for ${productName(r.product)} ${r.version}`}
                            />
                          </span>
                        </td>
                        <td>
                          {r.commit_url ? (
                            <a href={r.commit_url}>Reviewed commit</a>
                          ) : (
                            <span className="quiet">—</span>
                          )}
                        </td>
                        <td className="quiet">{formatEpoch(r.published)}</td>
                        <td className="release-action-cell">
                          {r.state === "staged" ? (
                            <button
                              type="button"
                              className="primary release-btn-sm"
                              disabled={busy || !r.commit_url}
                              onClick={() => void openPublishDialog(r)}
                            >
                              Publish release
                            </button>
                          ) : (
                            <span className="quiet">—</span>
                          )}
                        </td>
                      </tr>
                    ))}
                    {appRels.releases.length === 0 && (
                      <tr>
                        <td colSpan={8} className="quiet" style={{ textAlign: "center", padding: "20px" }}>
                          No releases match this filter.
                        </td>
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>

              <ul className="release-mobile-list">
                {appRels.releases.map((r) => (
                  <li key={r.sha256} className="release-m-card">
                    <div className="release-m-top">
                      <strong className="mono">{r.version}</strong>
                      <StatePill state={r.state} />
                    </div>
                    <div className="release-m-meta tabular">
                      <span>
                        <strong>{r.installs}</strong> running
                      </span>
                      <span>·</span>
                      <span>{formatMiB(r.size_bytes)}</span>
                      <span>·</span>
                      <span className="release-digest">
                        <code title={r.sha256}>
                          sha256: {shortDigest(r.sha256)}
                        </code>
                        <CopyButton
                          text={r.sha256}
                          icon
                          label={`Copy SHA-256 for ${productName(r.product)} ${r.version}`}
                        />
                      </span>
                    </div>
                    <div className="release-m-foot">
                      <span className="quiet">
                        {r.commit_url && (
                          <>
                            <a href={r.commit_url}>Reviewed commit</a> ·{" "}
                          </>
                        )}
                        {formatEpoch(r.published)}
                      </span>
                      {r.state === "staged" && (
                        <button
                          type="button"
                          className="primary release-btn-sm"
                          disabled={busy || !r.commit_url}
                          onClick={() => void openPublishDialog(r)}
                        >
                          Publish release
                        </button>
                      )}
                    </div>
                  </li>
                ))}
              </ul>
            </>
          )}
        </>
      ) : (
        <>
          <div className="row heading">
            <div className="inline-flex items-center gap-1.5">
              <h2>Releases</h2>
              <Help topic="admin-releases" />
            </div>
            <div className="release-head-actions">
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => setImportListingsOpen(true)}
              >
                Import cards JSON
              </button>
              <button
                type="button"
                className="secondary"
                disabled={busy || totalApps === 0}
                onClick={() => void exportListingsJSON()}
              >
                Export cards JSON
              </button>
              <button
                type="button"
                className="secondary"
                onClick={() => openStageDialog()}
              >
                Stage release
              </button>
            </div>
          </div>

          <PageExplainer
            id={helpIds.page("admin-releases")}
            topic="admin-releases"
            title="How Catalog releases work"
          />

          <div
            className="credit-fleet-grid release-fleet-grid"
            role="tablist"
            aria-label="Release views"
          >
            <button
              type="button"
              role="tab"
              aria-selected={view === "apps"}
              className={`credit-fleet-card${view === "apps" ? " active" : ""}`}
              onClick={() => setView("apps")}
            >
              <span className="credit-stat-label">Apps</span>
              <strong>{totalApps.toLocaleString()}</strong>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={view === "queue"}
              className={`credit-fleet-card${view === "queue" ? " active" : ""}${queueCount > 0 ? " warn" : ""}`}
              onClick={() => setView("queue")}
            >
              <span className="credit-stat-label">Review Queue</span>
              <strong>{queueCount.toLocaleString()}</strong>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={view === "all"}
              className={`credit-fleet-card${view === "all" ? " active" : ""}`}
              onClick={() => setView("all")}
            >
              <span className="credit-stat-label">All releases</span>
              <strong>{totalReleases.toLocaleString()}</strong>
            </button>
          </div>

          {error && <p role="alert">{error}</p>}
          {status && <p role="status">{status}</p>}

          {view === "apps" && (
            <>
              <div className="release-filters">
                <label className="release-search-field">
                  Search apps
                  <input
                    type="search"
                    placeholder="Name, slug, prefix, or version…"
                    value={appSearch}
                    onChange={(e) => {
                      setAppSearch(e.target.value);
                      setAppPage(1);
                    }}
                  />
                </label>
                <label>
                  Status
                  <select
                    value={appStatus}
                    onChange={(e) => {
                      setAppStatus(e.target.value);
                      setAppPage(1);
                    }}
                  >
                    <option value="">All apps ({totalApps.toLocaleString()})</option>
                    <option value="staged">
                      Has staged build ({summary?.staged_apps ?? 0})
                    </option>
                    <option value="active">
                      Active in catalog ({summary?.active_apps ?? 0})
                    </option>
                    <option value="retired">
                      Retired ({summary?.retired_apps ?? 0})
                    </option>
                  </select>
                </label>
                <label>
                  Sort by
                  <select
                    value={appSort}
                    onChange={(e) => {
                      setAppSort(e.target.value);
                      setAppPage(1);
                    }}
                  >
                    <option value="updated">Recently updated</option>
                    <option value="order">Catalog order</option>
                    <option value="name">Name (A–Z)</option>
                    <option value="installs">Most installed apps</option>
                    <option value="behind">Most pending upgrades</option>
                  </select>
                </label>
              </div>

              {appsData && (
                <>
                  <Pager
                    page={appPage}
                    total={appsData.total}
                    pageSize={PAGE_SIZE}
                    unit="apps"
                    onPage={setAppPage}
                  />

                  <div className="release-table-wrap">
                    <table className="release-table">
                      <thead>
                        <tr>
                          <th>App</th>
                          <th>Current release</th>
                          <th>Status</th>
                          <th>Installs</th>
                          <th>History</th>
                          <th />
                        </tr>
                      </thead>
                      <tbody>
                        {appsData.apps.map((a) => (
                          <tr
                            key={a.product}
                            className="clickable"
                            onClick={() => openAppDetail(a.product)}
                          >
                            <td>
                              <div className="listing-table-app">
                                <CatalogAppIcon kind={a.icon} />
                                <div>
                                  <strong>{a.display_name || productName(a.product)}</strong>
                                  <div className="quiet mono">
                                    {a.product}
                                    {a.category ? ` · ${a.category}` : ""}
                                    {a.prefix ? ` · prefix ${a.prefix}` : ""}
                                    {typeof a.sort_order === "number" ? ` · #${a.sort_order}` : ""}
                                  </div>
                                </div>
                              </div>
                            </td>
                            <td>
                              {a.current_version ? (
                                <>
                                  <code className="mono">{a.current_version}</code>
                                  <div className="quiet">
                                    {a.current_size_bytes
                                      ? `${formatMiB(a.current_size_bytes)} · `
                                      : ""}
                                    {formatEpoch(a.current_published)}
                                  </div>
                                </>
                              ) : (
                                <span className="quiet">Not published yet</span>
                              )}
                            </td>
                            <td>
                              <div className="release-pill-group">
                                {a.retired ? (
                                  <span className="release-pill retired">
                                    {a.current_version ? "Retired" : "Unpublished"}
                                  </span>
                                ) : (
                                  <span className="release-pill published">Active</span>
                                )}
                                {(a.staged_count ?? 0) > 0 && (
                                  <span className="release-pill staged">
                                    {a.staged_count} staged
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="tabular">
                              <strong>{a.active_installs ?? 0}</strong>
                              <div className="quiet">
                                {(a.behind_count ?? 0) > 0
                                  ? `${a.behind_count} can upgrade`
                                  : "all current"}
                              </div>
                            </td>
                            <td className="quiet tabular">
                              {(a.total_releases ?? 0).toLocaleString()}{" "}
                              {a.total_releases === 1 ? "release" : "releases"}
                            </td>
                            <td className="release-action-cell">
                              <button
                                type="button"
                                className="secondary release-btn-sm"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  openAppDetail(a.product);
                                }}
                              >
                                Open →
                              </button>
                            </td>
                          </tr>
                        ))}
                        {appsData.apps.length === 0 && (
                          <tr>
                            <td colSpan={6} className="quiet" style={{ textAlign: "center", padding: "24px" }}>
                              No catalog apps yet. Use <strong>Stage release</strong> to upload the first reviewed build.
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </div>

                  <ul className="release-mobile-list">
                    {appsData.apps.map((a) => (
                      <li key={a.product} className="release-m-card">
                        <div className="release-m-top">
                          <div>
                            <strong>{productName(a.product)}</strong>
                            <div className="quiet mono">
                              {a.product}
                              {a.current_version ? ` · ${a.current_version}` : ""}
                            </div>
                          </div>
                          <div className="release-pill-group">
                            {(a.staged_count ?? 0) > 0 && (
                              <span className="release-pill staged">
                                {a.staged_count} staged
                              </span>
                            )}
                            {a.retired ? (
                              <span className="release-pill retired">
                                {a.current_version ? "Retired" : "Unpublished"}
                              </span>
                            ) : (
                              <span className="release-pill published">Active</span>
                            )}
                          </div>
                        </div>
                        <div className="release-m-foot">
                          <span className="quiet tabular">
                            <strong>{a.active_installs ?? 0}</strong> installs
                            {(a.behind_count ?? 0) > 0
                              ? ` (${a.behind_count} behind)`
                              : ""}{" "}
                            · {(a.total_releases ?? 0).toLocaleString()} releases
                          </span>
                          <button
                            type="button"
                            className="secondary release-btn-sm"
                            onClick={() => openAppDetail(a.product)}
                          >
                            Open →
                          </button>
                        </div>
                      </li>
                    ))}
                  </ul>
                </>
              )}
            </>
          )}

          {view === "queue" && (
            <>
              <div className="release-filters">
                <label className="release-search-field">
                  Filter review queue
                  <input
                    type="search"
                    placeholder="App, version, submitter, or commit URL…"
                    value={queueSearch}
                    onChange={(e) => {
                      setQueueSearch(e.target.value);
                      setQueueStagedPage(1);
                      setQueueSubPage(1);
                    }}
                  />
                </label>
              </div>

              <section aria-labelledby="queue-staged-title" className="release-queue-section">
                <h3 id="queue-staged-title">
                  Staged &amp; ready to publish{" "}
                  <span className="release-count attention">
                    {queueStaged?.total ?? 0}
                  </span>
                </h3>
                {queueStaged && (
                  <>
                    <Pager
                      page={queueStagedPage}
                      total={queueStaged.total}
                      pageSize={PAGE_SIZE}
                      unit="staged builds"
                      onPage={setQueueStagedPage}
                    />
                    <ul className="release-list">
                      {queueStaged.releases.map((r) => (
                        <li key={r.sha256} className="release-card">
                          <div className="release-info">
                            <h4>
                              <button
                                type="button"
                                className="link"
                                onClick={() => openAppDetail(r.product)}
                              >
                                {productName(r.product)}
                              </button>{" "}
                              <code>{r.version}</code>
                            </h4>
                            <p className="release-meta">
                              <StatePill state={r.state} />
                              <span>{formatMiB(r.size_bytes)}</span>
                              <span className="release-digest">
                                <code title={r.sha256}>
                                  sha256: {shortDigest(r.sha256)}
                                </code>
                                <CopyButton
                                  text={r.sha256}
                                  icon
                                  label={`Copy SHA-256 for ${productName(r.product)} ${r.version}`}
                                />
                              </span>
                            </p>
                          </div>
                          <div className="release-actions">
                            {r.commit_url && (
                              <a href={r.commit_url}>Reviewed commit</a>
                            )}
                            <button
                              type="button"
                              className="primary"
                              disabled={busy || !r.commit_url}
                              onClick={() => void openPublishDialog(r)}
                            >
                              Publish release
                            </button>
                          </div>
                        </li>
                      ))}
                      {queueStaged.releases.length === 0 && (
                        <li className="quiet">No staged builds awaiting publish.</li>
                      )}
                    </ul>
                  </>
                )}
              </section>

              <section aria-labelledby="submitted-title" className="release-queue-section">
                <h3 id="submitted-title">
                  Submitted for review{" "}
                  <span className="release-count">
                    {submissions.total ?? submissions.submissions.length}
                  </span>
                </h3>
                {submissionsError && (
                  <p role="alert">
                    Could not load submitted releases. {submissionsError}{" "}
                    <button
                      type="button"
                      className="link"
                      onClick={() => setRevision((n) => n + 1)}
                    >
                      Retry
                    </button>
                  </p>
                )}
                <Pager
                  page={queueSubPage}
                  total={submissions.total ?? submissions.submissions.length}
                  pageSize={PAGE_SIZE}
                  unit="submissions"
                  onPage={setQueueSubPage}
                />
                <ul className="release-list">
                  {submissions.submissions.map((candidate) => (
                    <li className="release-card" key={candidate.commit_url}>
                      <div className="release-info">
                        <a href={candidate.commit_url}>{candidate.commit_url}</a>
                        <p className="release-meta">
                          <span>
                            {candidate.submitted_by_email || candidate.submitted_by}
                          </span>
                          {candidate.submitted_at ? (
                            <span>· {formatEpoch(candidate.submitted_at)}</span>
                          ) : null}
                        </p>
                      </div>
                      <div className="release-actions">
                        <button
                          type="button"
                          className="secondary"
                          onClick={() => openStageDialog("", candidate.commit_url)}
                        >
                          Use reviewed commit
                        </button>
                      </div>
                    </li>
                  ))}
                  {submissions.submissions.length === 0 && !submissionsError && (
                    <li className="quiet">No submitted commits awaiting review.</li>
                  )}
                </ul>
              </section>
            </>
          )}

          {view === "all" && (
            <>
              <div className="release-filters">
                <label className="release-search-field">
                  Global lookup (SHA-256, version, app, or commit)
                  <input
                    type="search"
                    placeholder="Paste SHA-256 prefix, version, or app slug…"
                    value={allSearch}
                    onChange={(e) => {
                      setAllSearch(e.target.value);
                      setAllPage(1);
                    }}
                  />
                </label>
                <label>
                  State
                  <select
                    value={allState}
                    onChange={(e) => {
                      setAllState(e.target.value);
                      setAllPage(1);
                    }}
                  >
                    <option value="all">All states</option>
                    <option value="staged">Staged</option>
                    <option value="current">Current</option>
                    <option value="previous">Previous</option>
                  </select>
                </label>
              </div>

              {allRels && (
                <>
                  <Pager
                    page={allPage}
                    total={allRels.total}
                    pageSize={PAGE_SIZE}
                    unit="releases"
                    onPage={setAllPage}
                  />
                  <div className="release-table-wrap">
                    <table className="release-table">
                      <thead>
                        <tr>
                          <th>App &amp; Version</th>
                          <th>State</th>
                          <th>Running</th>
                          <th>Size</th>
                          <th>SHA-256</th>
                          <th>Date</th>
                          <th />
                        </tr>
                      </thead>
                      <tbody>
                        {allRels.releases.map((r) => (
                          <tr key={r.sha256}>
                            <td>
                              <button
                                type="button"
                                className="link"
                                onClick={() => openAppDetail(r.product)}
                              >
                                {productName(r.product)}
                              </button>{" "}
                              <code>{r.version}</code>
                            </td>
                            <td>
                              <StatePill state={r.state} />
                            </td>
                            <td className="tabular">{r.installs}</td>
                            <td className="quiet tabular">{formatMiB(r.size_bytes)}</td>
                            <td>
                              <span className="release-digest">
                                <code title={r.sha256}>
                                  sha256: {shortDigest(r.sha256)}
                                </code>
                                <CopyButton
                                  text={r.sha256}
                                  icon
                                  label={`Copy SHA-256 for ${productName(r.product)} ${r.version}`}
                                />
                              </span>
                            </td>
                            <td className="quiet">{formatEpoch(r.published)}</td>
                            <td className="release-action-cell">
                              {r.state === "staged" ? (
                                <button
                                  type="button"
                                  className="primary release-btn-sm"
                                  disabled={busy || !r.commit_url}
                                  onClick={() => void openPublishDialog(r)}
                                >
                                  Publish release
                                </button>
                              ) : (
                                <button
                                  type="button"
                                  className="secondary release-btn-sm"
                                  onClick={() => openAppDetail(r.product)}
                                >
                                  Open app
                                </button>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                  <ul className="release-mobile-list">
                    {allRels.releases.map((r) => (
                      <li key={r.sha256} className="release-m-card">
                        <div className="release-m-top">
                          <strong>
                            {productName(r.product)} <code>{r.version}</code>
                          </strong>
                          <StatePill state={r.state} />
                        </div>
                        <div className="release-m-meta">
                          <span>{formatMiB(r.size_bytes)}</span>
                          <span>·</span>
                          <code title={r.sha256}>sha256: {shortDigest(r.sha256)}</code>
                        </div>
                        <div className="release-m-foot">
                          <span className="quiet">{formatEpoch(r.published)}</span>
                          <button
                            type="button"
                            className="secondary release-btn-sm"
                            onClick={() => openAppDetail(r.product)}
                          >
                            Open app
                          </button>
                        </div>
                      </li>
                    ))}
                  </ul>
                </>
              )}
            </>
          )}
        </>
      )}

      {/* Stage a release modal */}
      {stageOpen && (
        <div
          className="release-modal-backdrop"
          data-pc-scroll-lock="true"
          role="dialog"
          aria-modal="true"
          aria-labelledby="stage-dialog-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !busy) setStageOpen(false);
          }}
        >
          <div className="release-modal">
            <div className="release-modal-head">
              <div>
                <h3 id="stage-dialog-title">Stage a release</h3>
                <p className="quiet">
                  Upload a reviewed Linux build for manifest inspection.
                </p>
              </div>
              <button
                type="button"
                className="secondary release-btn-sm"
                disabled={busy}
                onClick={() => setStageOpen(false)}
              >
                Close
              </button>
            </div>
            <form
              className="release-modal-form"
              onSubmit={(e) => {
                e.preventDefault();
                const targetProduct = stageProduct.trim();
                void act(async () => {
                  if (!stageFile) throw new Error("Choose a release file.");
                  const { path } = await op<{ path: string }>("catalog.upload", {
                    product: targetProduct,
                    version: stageVersion.trim(),
                    commit_url: stageCommit.trim(),
                  });
                  const res = await fetch(path, {
                    method: "PUT",
                    body: stageFile,
                    credentials: "omit",
                    redirect: "error",
                  });
                  if (!res.ok) {
                    const body = await res.json().catch(() => ({}));
                    throw new Error(body.message || "The release check failed.");
                  }
                  setStageOpen(false);
                  openAppDetail(targetProduct);
                  return "Admin build checked.";
                });
              }}
            >
              <div className="release-modal-scroll">
                <label>
                  App
                  <input
                    value={stageProduct}
                    required
                    maxLength={32}
                    placeholder="Search existing app or enter new slug (e.g. crew-v2)"
                    onChange={(e) => setStageProduct(e.target.value)}
                  />
                </label>
                {stageSuggestions.length > 0 && (
                  <div className="release-combo-list" aria-label="Matching catalog apps">
                    {stageSuggestions.map((a) => (
                      <button
                        key={a.product}
                        type="button"
                        className={`release-combo-item ${
                          a.product === stageProduct.trim() ? "selected" : ""
                        }`}
                        onClick={() => setStageProduct(a.product)}
                      >
                        <span>
                          <strong>{productName(a.product)}</strong>{" "}
                          <span className="quiet mono">{a.product}</span>
                        </span>
                        <span className="quiet mono">
                          {a.current_version || "staged"}
                        </span>
                      </button>
                    ))}
                  </div>
                )}
                {stageProduct.trim() && !exactStageMatch && (
                  <p className="quiet" style={{ margin: 0 }}>
                    New catalog app <code>{stageProduct.trim()}</code> — you will
                    assign its permanent hostname prefix when publishing.
                  </p>
                )}
                <label>
                  Reviewed GitHub commit
                  <input
                    type="url"
                    required
                    value={stageCommit}
                    placeholder="https://github.com/pocketcontext-labs/..."
                    onChange={(e) => setStageCommit(e.target.value)}
                  />
                </label>
                <label>
                  <span>
                    Version{" "}
                    {exactStageMatch?.current_version && (
                      <span className="quiet">
                        (current: {exactStageMatch.current_version})
                      </span>
                    )}
                  </span>
                  <input
                    required
                    placeholder="e.g. 0.45.5-drop.1"
                    value={stageVersion}
                    onChange={(e) => setStageVersion(e.target.value)}
                    maxLength={80}
                  />
                </label>
                <label>
                  Linux executable or archive
                  <span className="release-file">
                    <span className="release-file-button" aria-hidden="true">
                      Choose file
                    </span>
                    <span
                      className="release-file-name"
                      aria-hidden="true"
                      title={stageFile?.name}
                    >
                      {stageFile?.name || "No file selected"}
                    </span>
                    <input
                      aria-label="Linux executable"
                      type="file"
                      required
                      onChange={(e) => setStageFile(e.target.files?.[0])}
                    />
                  </span>
                </label>
              </div>
              <div className="release-modal-foot">
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() => setStageOpen(false)}
                >
                  Cancel
                </button>
                <button className="primary" disabled={busy}>
                  Upload reviewed build
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Simplified 1-step Forward-Only Publish modal */}
      {publishTarget && (
        <div
          className="release-modal-backdrop"
          data-pc-scroll-lock="true"
          role="dialog"
          aria-modal="true"
          aria-labelledby="publish-dialog-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !busy) setPublishTarget(null);
          }}
        >
          <div className="release-modal">
            <div className="release-modal-head">
              <div>
                <h3 id="publish-dialog-title">
                  Publish {productName(publishTarget.product)}{" "}
                  {publishTarget.version}
                </h3>
                <p className="quiet">
                  {formatMiB(publishTarget.size_bytes)} ·{" "}
                  <code>sha256: {shortDigest(publishTarget.sha256)}</code>
                </p>
              </div>
              <button
                type="button"
                className="secondary release-btn-sm"
                disabled={busy}
                onClick={() => setPublishTarget(null)}
              >
                Close
              </button>
            </div>
            <div className="release-modal-scroll">
              {!publishTarget.prefix && !publishHasPrior && (
                <label>
                  Catalog prefix
                  <input
                    value={publishPrefix}
                    maxLength={16}
                    onChange={(e) => setPublishPrefix(e.target.value)}
                  />
                </label>
              )}

              <div className="release-rule-box">
                <strong>What happens when you publish</strong>
                <div>
                  • New installs get <code>{publishTarget.version}</code> as the
                  current release.
                </div>
                {publishCurrentVersion && (
                  <div>
                    • Previous current release <code>{publishCurrentVersion}</code>{" "}
                    automatically moves to <strong>Previous</strong> history.
                  </div>
                )}
                {publishInstalls > 0 && (
                  <div>
                    • All{" "}
                    <strong>
                      {publishInstalls.toLocaleString()} existing{" "}
                      {productName(publishTarget.product)}{" "}
                      {publishInstalls === 1 ? "app" : "apps"}
                    </strong>{" "}
                    (on any prior version) immediately see one-click{" "}
                    <strong>Upgrade</strong>.
                  </div>
                )}
                <div>
                  • Upgrades are <strong>forward-only</strong> and started
                  manually by each owner.
                </div>
              </div>

              {publishHasPrior && (
                <label className="release-confirm-check">
                  <input
                    type="checkbox"
                    checked={publishConfirmed}
                    onChange={(e) => setPublishConfirmed(e.target.checked)}
                  />
                  <span>
                    <strong>
                      Forward-compatible with all prior{" "}
                      {productName(publishTarget.product)} releases
                    </strong>
                    <span className="quiet" style={{ display: "block" }}>
                      For breaking changes that cannot migrate in place, publish
                      a new catalog app instead (for example{" "}
                      <code>{publishTarget.product}-v2</code>).
                    </span>
                  </span>
                </label>
              )}

              {!publishTarget.commit_url && (
                <p role="alert" style={{ margin: 0 }}>
                  A reviewed GitHub commit build is required before publishing.
                </p>
              )}
            </div>
            <div className="release-modal-foot">
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => setPublishTarget(null)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="primary"
                disabled={
                  busy ||
                  !publishTarget.commit_url ||
                  (!publishTarget.prefix &&
                    !publishHasPrior &&
                    !validCatalogPrefix(publishPrefix)) ||
                  (publishHasPrior && !publishConfirmed)
                }
                onClick={() => {
                  const target = publishTarget;
                  void act(async () => {
                    await op("catalog.publish", {
                      sha256: target.sha256,
                      ...(!target.prefix &&
                        !publishHasPrior && { prefix: publishPrefix }),
                    });
                    setPublishTarget(null);
                    return `Published ${productName(target.product)} ${target.version} as current release.`;
                  });
                }}
              >
                Publish release
              </button>
            </div>
          </div>
        </div>
      )}

      {upgradeModal && (
        <div
          className="release-modal-backdrop"
          data-pc-scroll-lock="true"
          onClick={(e) => {
            if (e.target === e.currentTarget && !busy) setUpgradeModal(null);
          }}
        >
          <div
            className="release-modal"
            role="dialog"
            aria-modal="true"
            aria-labelledby="force-upgrade-title"
          >
            <div className="release-modal-head">
              <div>
                <h3 id="force-upgrade-title">
                  Force upgrade {productName(upgradeModal.product)} apps to{" "}
                  <code>{upgradeModal.version}</code>
                </h3>
                <p className="quiet" style={{ margin: "4px 0 0" }}>
                  Upgrades each selected official app forward on its existing data
                  volume on behalf of its owner.
                </p>
              </div>
              <button
                type="button"
                className="secondary release-btn-sm"
                disabled={busy}
                onClick={() => setUpgradeModal(null)}
              >
                Close
              </button>
            </div>
            <div className="release-modal-scroll">
              {behindError && (
                <p role="alert" style={{ margin: 0 }}>
                  {behindError}
                </p>
              )}
              {behindLoading ? (
                <p className="quiet">Loading apps behind {upgradeModal.version}…</p>
              ) : behindApps.length === 0 ? (
                <p className="quiet">
                  All active {productName(upgradeModal.product)} apps are already targeting{" "}
                  <code>{upgradeModal.version}</code>.
                </p>
              ) : (
                <div className="release-table-wrap">
                  <table className="release-table">
                    <thead>
                      <tr>
                        <th>App</th>
                        <th>Owner</th>
                        <th>Installed</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {behindApps.map((item) => (
                        <tr key={item.id}>
                          <td>
                            <strong>{item.name}</strong>
                            <div className="quiet">
                              <code>{item.slug}</code>
                            </div>
                          </td>
                          <td>{item.owner_email}</td>
                          <td>
                            <code>{item.installed_version || "pending"}</code>
                          </td>
                          <td className="release-actions-cell">
                            <button
                              type="button"
                              className="secondary release-btn-sm"
                              disabled={busy}
                              onClick={() => {
                                const target = upgradeModal;
                                void act(async () => {
                                  await op("catalog.upgrade_app", {
                                    app: item.id,
                                    sha256: target.sha256,
                                  });
                                  setBehindApps((prev) =>
                                    prev.filter((a) => a.id !== item.id),
                                  );
                                  return `Queued upgrade for ${item.slug} to ${target.version}.`;
                                });
                              }}
                            >
                              Upgrade
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
            <div className="release-modal-foot">
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() => setUpgradeModal(null)}
              >
                Close
              </button>
              {behindApps.length > 0 && (
                <button
                  type="button"
                  className="primary"
                  disabled={busy || behindLoading}
                  onClick={() => {
                    const target = upgradeModal;
                    const batch = [...behindApps];
                    void act(async () => {
                      let upgraded = 0;
                      const failed: string[] = [];
                      for (const item of batch) {
                        try {
                          await op("catalog.upgrade_app", {
                            app: item.id,
                            sha256: target.sha256,
                          });
                          upgraded++;
                          setBehindApps((prev) =>
                            prev.filter((a) => a.id !== item.id),
                          );
                        } catch (e) {
                          failed.push(`${item.slug}: ${message(e)}`);
                        }
                      }
                      if (failed.length > 0) {
                        throw new Error(
                          `Upgraded ${upgraded} of ${batch.length}; failed: ${failed.join("; ")}`,
                        );
                      }
                      setUpgradeModal(null);
                      return `Queued upgrades for ${upgraded} ${productName(target.product)} ${upgraded === 1 ? "app" : "apps"} to ${target.version}.`;
                    });
                  }}
                >
                  Upgrade all ({behindApps.length})
                </button>
              )}
            </div>
          </div>
        </div>
      )}
      {editListingOpen && appRels?.app && (
        <CatalogListingEditorModal
          product={selectedProduct}
          currentVersion={appRels.current?.version}
          listing={appRels.app.listing}
          defaults={appRels.app.manifest_defaults}
          resolved={appRels.app.resolved}
          onClose={() => setEditListingOpen(false)}
          onSaved={(msg) => {
            setEditListingOpen(false);
            setStatus(msg);
            setError("");
            setRevision((n) => n + 1);
          }}
        />
      )}

      {importListingsOpen && (
        <CatalogListingsImportModal
          onClose={() => setImportListingsOpen(false)}
          onImported={(msg) => {
            setImportListingsOpen(false);
            setStatus(msg);
            setError("");
            setRevision((n) => n + 1);
          }}
        />
      )}
    </section>
  );
}
