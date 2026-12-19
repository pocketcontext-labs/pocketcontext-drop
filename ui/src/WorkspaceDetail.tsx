import { useEffect, useRef, useState } from "react";
import { Check, Pencil, X } from "lucide-react";
import { NAME_LIMIT, validName } from "./api";
import { AppBackupSetting } from "./Backups";
import { AppCustomDomainPanel } from "./CustomDomain";
import { AppSchedulesPanel } from "./Schedules";
import { formatApproxCredits, formatCredits, formatCreditsExact } from "./creditRunway";
import { dropApi, op, type App, type AppCreditSummary, type AppMemorySummary, type AppS3Summary } from "./dropApi";
import { message } from "./errors";
import Help from "./Help";
import { supportNewHash, viewHashes } from "./routes";
import { formatBytes } from "./Usage";
import {
  clearDeploymentStarted,
  deploymentFailed,
  deploymentInProgress,
  markDeploymentStarted,
  openAppUnavailableReason,
  readDeploymentStarted,
  RuntimeBadge,
  useRuntimeStatusDetail,
} from "./RuntimeState";
import AppAddress, { appOpenURL, appURL, type AddressStatusChip } from "./AppAddress";
import DeploymentProgress from "./DeploymentProgress";
import OpenArrow from "./OpenArrow";
import { DeleteApp } from "./AppDeletion";
import { productName, Size, useCatalog, type Published } from "./Catalog";

export function OfficialWorkspace({
  app,
  credits,
  s3Summary,
  memory,
  reload,
  showSettings = true,
}: {
  app: App;
  credits?: AppCreditSummary;
  s3Summary?: AppS3Summary;
  memory?: AppMemorySummary;
  reload: () => void;
  showSettings?: boolean;
}) {
  const { catalog, error: loadError } = useCatalog(false, app.product || "");
  const latest = catalog?.releases.find((r) => r.product === app.product && !r.archived);
  return (
    <WorkspaceDetail
      app={app}
      credits={credits}
      s3Summary={s3Summary}
      memory={memory}
      reload={reload}
      latest={latest}
      loadError={loadError}
      showSettings={showSettings}
    />
  );
}

export function WorkspaceDetail({
  app,
  credits,
  s3Summary,
  memory,
  reload,
  latest,
  loadError,
  children,
  showSettings = true,
}: {
  app: App;
  credits?: AppCreditSummary;
  s3Summary?: AppS3Summary;
  memory?: AppMemorySummary;
  reload: () => void;
  latest?: Published;
  loadError?: string;
  children?: React.ReactNode;
  showSettings?: boolean;
}) {
  const [size, setSize] = useState(app.memory_mib / 256),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [review, setReview] = useState(false),
    [renaming, setRenaming] = useState(false),
    [draftName, setDraftName] = useState(app.name),
    [renameBusy, setRenameBusy] = useState(false),
    [renameError, setRenameError] = useState("");

  const startedMeta = readDeploymentStarted(app.id);
  const { status, stream, refresh, transitions } = useRuntimeStatusDetail(app.id, app.deployment_id);
  const deploying = status
    ? deploymentInProgress(status)
    : status === undefined && Boolean(startedMeta || (app.product && !app.installed_version && !app.archived));
  const failed = Boolean(status && deploymentFailed(status));

  const [sawDeploying, setSawDeploying] = useState(() => Boolean(startedMeta));
  const [justUnlocked, setJustUnlocked] = useState(false);
  const [lockedNudge, setLockedNudge] = useState(false);
  const [startedAt, setStartedAt] = useState(() => {
    if (startedMeta) return startedMeta.startedAt;
    const parsed = app.updated ? Date.parse(app.updated.replace(" ", "T")) : NaN;
    if (!Number.isNaN(parsed) && Date.now() - parsed < 10 * 60 * 1000) return parsed;
    return Date.now();
  });

  const prevDeploying = useRef(deploying);
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  useEffect(() => {
    setSize(app.memory_mib / 256);
  }, [app.id, app.memory_mib]);

  useEffect(() => {
    setRenaming(false);
    setDraftName(app.name);
    setRenameError("");
  }, [app.id]);

  function cancelRename() {
    setRenaming(false);
    setDraftName(app.name);
    setRenameError("");
  }

  async function submitRename() {
    if (renameBusy) return;
    let trimmed: string;
    try {
      trimmed = validName(draftName);
    } catch (e) {
      setRenameError(message(e));
      return;
    }
    if (trimmed === app.name) {
      setRenaming(false);
      setRenameError("");
      return;
    }
    setRenameBusy(true);
    setRenameError("");
    try {
      await dropApi.renameApp(app.id, trimmed);
      setRenaming(false);
      reload();
    } catch (e) {
      setRenameError(message(e));
    } finally {
      setRenameBusy(false);
    }
  }

  useEffect(() => {
    const meta = readDeploymentStarted(app.id);
    if (meta) {
      setSawDeploying(true);
      setStartedAt(meta.startedAt);
    }
  }, [app.id, app.deployment_id]);

  useEffect(() => {
    if (deploying) {
      setSawDeploying(true);
      setJustUnlocked(false);
    } else if (prevDeploying.current && status && !deploymentFailed(status)) {
      setJustUnlocked(true);
      clearDeploymentStarted(app.id);
      reloadRef.current();
    } else if (status && deploymentFailed(status)) {
      clearDeploymentStarted(app.id);
    }
    prevDeploying.current = deploying;
  }, [deploying, status, app.id]);

  const resizing = app.disk_resize?.outcome === "pending";
  const restoring = Boolean(status?.restoring || (!status && app.restoring));
  const openUnavailable = openAppUnavailableReason(status, app, Boolean(startedMeta));
  const showProgress = Boolean(deploying || failed || sawDeploying);

  let addressStatusChip: AddressStatusChip | undefined;
  if (restoring) {
    addressStatusChip = { label: "Restoring", tone: "pending" };
  } else if (showProgress) {
    if (failed) addressStatusChip = { label: "Not serving", tone: "failed" };
    else if (deploying) addressStatusChip = { label: "Route pending", tone: "pending" };
    else if (status?.phase === "running" || status?.phase === "sleeping") {
      addressStatusChip = { label: "Serving", tone: "serving" };
    }
  }

  function nudgeLockedOpen() {
    setLockedNudge(false);
    window.setTimeout(() => setLockedNudge(true), 0);
    window.setTimeout(() => setLockedNudge(false), 1400);
  }

  async function mutate(fn: () => Promise<unknown>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await fn();
      setReview(false);
      reload();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  const upgradeAvailable = Boolean(
    latest &&
      !latest.archived &&
      !app.archived &&
      !resizing &&
      !restoring &&
      app.target_sha256 &&
      latest.sha256 !== app.target_sha256,
  );
  const upgradeBanner =
    upgradeAvailable && latest ? (
      <div className="upgrade-banner">
        <div>
          <strong>
            {productName(latest.product)} <code>{latest.version}</code> is available
          </strong>
          <p className="quiet">
            {review
              ? `Upgrade ${app.name} to ${latest.version}? Your app will restart on its existing data volume. Upgrades move forward only.`
              : "Your app will restart on its existing data volume. Upgrades move forward only."}
          </p>
        </div>
        <div className="row">
          {!review ? (
            <button type="button" className="primary" disabled={busy || restoring} onClick={() => setReview(true)}>
              Upgrade
            </button>
          ) : (
            <>
              <button
                type="button"
                className="primary"
                disabled={busy || restoring}
                onClick={() =>
                  void mutate(async () => {
                    await op("app.upgrade", {
                      app: app.id,
                      sha256: latest.sha256,
                    });
                    markDeploymentStarted(app.id, { startedAt: Date.now(), label: latest.version });
                    setStartedAt(Date.now());
                    setSawDeploying(true);
                  })
                }
              >
                {busy ? "Upgrading…" : "Confirm upgrade"}
              </button>
              <button type="button" className="secondary" disabled={busy} onClick={() => setReview(false)}>
                Cancel
              </button>
            </>
          )}
        </div>
      </div>
    ) : null;

  const isSites = app.product === "sites";
  const sitesAwaitingCustomDomain = Boolean(
    isSites && !app.archived && app.custom_domain?.state !== "active",
  );

  return (
    <div className="workspace-detail">
      <section className="panel app-status-card">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <a className="status-back" href="#/apps">
            ← Apps
          </a>
          <a
            className="text-xs text-[var(--pc-text-muted)] hover:text-[var(--pc-accent)]"
            href={supportNewHash({ app: app.id, kind: "bug", source: "drop_app" })}
          >
            Report issue / Get help
          </a>
        </div>
        <header className="status-header">
          <div className="status-identity">
            {renaming ? (
              <form
                className="app-rename-form"
                aria-label="Rename app"
                onSubmit={(event) => {
                  event.preventDefault();
                  void submitRename();
                }}
              >
                <input
                  name="app_name"
                  aria-label="App name"
                  value={draftName}
                  maxLength={NAME_LIMIT}
                  required
                  autoFocus
                  disabled={renameBusy}
                  onChange={(event) => {
                    setDraftName(event.target.value);
                    if (renameError) setRenameError("");
                  }}
                  onKeyDown={(event) => {
                    if (event.key === "Escape") {
                      event.preventDefault();
                      cancelRename();
                    }
                  }}
                />
                <button
                  type="submit"
                  className="primary app-rename-action"
                  disabled={renameBusy}
                >
                  <Check size={14} aria-hidden="true" />
                  <span>{renameBusy ? "Saving…" : "Save"}</span>
                </button>
                <button
                  type="button"
                  className="secondary app-rename-action"
                  disabled={renameBusy}
                  onClick={cancelRename}
                >
                  <X size={14} aria-hidden="true" />
                  <span>Cancel</span>
                </button>
              </form>
            ) : (
              <>
                <h1>{app.name}</h1>
                {!app.archived && (
                  <button
                    type="button"
                    className="app-rename-trigger"
                    aria-label="Rename app"
                    title="Rename app"
                    onClick={() => {
                      setDraftName(app.name);
                      setRenameError("");
                      setRenaming(true);
                    }}
                  >
                    <Pencil size={15} aria-hidden="true" />
                  </button>
                )}
              </>
            )}
            <RuntimeBadge status={status} />
            {app.developer_private && <span className="custom-app-label">Custom</span>}
          </div>
          {appURL(app.hostname) &&
            (openUnavailable ? (
              <span
                className={`open-app-wrap is-locked${lockedNudge ? " is-nudge is-tip-forced" : ""}`}
                onClick={nudgeLockedOpen}
              >
                <button
                  type="button"
                  className="button primary open-app-locked"
                  disabled
                  aria-disabled="true"
                >
                  Open app <OpenArrow />
                </button>
                <span className="open-app-tooltip" role="tooltip">
                  {openUnavailable}
                </span>
              </span>
            ) : (
              <a
                className={justUnlocked ? "button primary open-app-unlocked" : "button primary"}
                href={appOpenURL(app)}
                target="_blank"
                rel="noreferrer"
              >
                Open app <OpenArrow />
              </a>
            ))}
        </header>
        {renameError && (
          <p role="alert" className="error app-rename-error">
            {renameError}
          </p>
        )}
        {!app.archived &&
        app.custom_domain?.state === "active" &&
        appURL(app.custom_domain.hostname) ? (
          <div className="app-addresses">
            <AppAddress
              hostname={app.hostname}
              prefixLabel="Drop URL"
              statusChip={addressStatusChip}
            />
            <AppAddress
              hostname={app.custom_domain.hostname}
              prefixLabel={
                <>
                  <span className="app-address-dot" aria-hidden="true" />
                  {isSites ? "Public site" : "Custom domain"}
                </>
              }
              showOpenLink
              copyLabel={isSites ? "Copy public site URL" : "Copy custom domain URL"}
            />
          </div>
        ) : (
          <AppAddress
            hostname={app.hostname}
            statusChip={addressStatusChip}
          />
        )}
        {sitesAwaitingCustomDomain && (
          <div className="credit-note credit-banner-warn" role="note" style={{ marginTop: "0.75rem", marginBottom: 0 }}>
            <strong>Private PocketContext Sites app &amp; MCP only — custom domain required to go live:</strong>{" "}
            For domain security and accountability, PocketContext Sites never serves public static
            websites or previews on this Drop URL. Build and preview locally with your agent,
            publish via Sites MCP, then{" "}
            <button
              type="button"
              className="link-button"
              style={{ fontWeight: 600, textDecoration: "underline", background: "none", border: 0, padding: 0, cursor: "pointer", color: "inherit", font: "inherit" }}
              onClick={() =>
                document.getElementById("custom-domain")?.scrollIntoView({ behavior: "smooth", block: "center" })
              }
            >
              connect your custom domain below
            </button>{" "}
            (or ask your agent via Drop MCP; requires positive Drop credits).
          </div>
        )}
        {showProgress && (
          <DeploymentProgress
            app={app}
            status={status}
            stream={stream}
            transitions={transitions}
            startedAt={startedAt}
            onRefresh={refresh}
          />
        )}
        {showSettings && app.desired_state === "on-request" && !app.archived && (
          <p className="quiet">
            HTTP traffic wakes this app automatically. Compute pauses while it sleeps; S3 storage and backups accrue daily.
          </p>
        )}
      </section>
      {(app.volume_usage || s3Summary || credits || app.auto_resize || (app.disk_resize?.auto && resizing) || (showSettings && memory)) && (() => {
        const tier = Math.max(1, Math.round(app.disk_mib / 2048), Math.round(app.memory_mib / 256));
        const vu = app.volume_usage;
        const diskPct = vu && vu.total_bytes > 0 ? Math.min(100, Math.round((vu.used_bytes / vu.total_bytes) * 100)) : null;
        const diskHigh = diskPct !== null && diskPct >= 80;
        const isTiered = Boolean(app.product || app.private_tiered);
        const bytesIn = s3Summary ? Math.max(s3Summary.bytes_in, s3Summary.live_bytes_in_today ?? 0) : 0;
        const bytesOut = s3Summary ? Math.max(s3Summary.bytes_out, s3Summary.live_bytes_out_today ?? 0) : 0;
        const visibleMemory = showSettings ? memory : undefined;
        const memRec = visibleMemory?.recommendation;
        const memHasSamples = Boolean(
          visibleMemory &&
            (visibleMemory.observed_hours > 0 ||
              visibleMemory.peak_mib > 0 ||
              visibleMemory.oom_kills > 0 ||
              visibleMemory.thrash_kills > 0),
        );
        const memHigh = Boolean(
          memRec?.status === "upsize" || (visibleMemory && visibleMemory.peak_percent >= 85),
        );
        return (
          <section className="panel workspace-usage-card">
            <div className="workspace-usage-head">
              <h2>Usage &amp; storage</h2>
              {credits && <a href={viewHashes.credits}>Manage credits</a>}
            </div>
            {resizing && app.disk_resize?.auto && (
              <p className="credit-note" role="status">
                Scaling automatically from {app.disk_resize.from_multiplier ?? tier}× to {app.disk_resize.multiplier}× because local disk reached {app.disk_resize.used_percent ?? 80}%. Your app will restart briefly once the disk is ready.
              </p>
            )}
            {!resizing && app.auto_resize && (
              <p className="credit-note" role="status" title={app.auto_resize.at ? new Date(app.auto_resize.at * 1000).toLocaleString() : undefined}>
                Scaled automatically from {app.auto_resize.from_multiplier}× to {app.auto_resize.to_multiplier}× because local disk reached {app.auto_resize.used_percent}%. Compute is now {app.auto_resize.to_multiplier} credits per awake hour.
              </p>
            )}
            <div className={diskHigh ? "workspace-disk-block limit-hard" : "workspace-disk-block"}>
              <div className="limit-head">
                <strong>Local disk</strong>
                <span>
                  {vu
                    ? `${formatBytes(vu.used_bytes)} / ${formatBytes(vu.total_bytes)} (${diskPct}%)`
                    : `${(app.disk_mib / 1024).toFixed(app.disk_mib % 1024 === 0 ? 0 : 1)} GB allocated`}
                </span>
              </div>
              {vu && diskPct !== null && (
                <div
                  className="meter"
                  role="meter"
                  aria-label="Local disk"
                  aria-valuemin={0}
                  aria-valuemax={vu.total_bytes}
                  aria-valuenow={vu.used_bytes}
                >
                  <span className="meter-fill" style={{ width: `${diskPct}%` }} />
                  {isTiered && tier < 8 && (
                    <span className="meter-soft" style={{ left: "80%" }} title="Automatic upscale threshold (80%)" />
                  )}
                </div>
              )}
              <span className="quiet">
                {isTiered
                  ? tier >= 8
                    ? diskHigh
                      ? "Local disk is near the 16 GB maximum tier (8×)."
                      : "Maximum local disk tier (8× · 16 GB)."
                    : "Scales up one tier automatically at 80% disk usage (up to 8× · 16 GB)."
                  : "Local persistent volume."}
              </span>
            </div>
            {visibleMemory && (
              <div className={memHigh ? "workspace-disk-block limit-hard" : "workspace-disk-block"}>
                <div className="limit-head">
                  <strong className="inline-flex items-center gap-1">
                    Memory (7d peak) <Help topic="memory-rightsizing" />
                  </strong>
                  <span>
                    {memHasSamples
                      ? `${visibleMemory.peak_mib} MiB / ${visibleMemory.limit_mib} MiB (${visibleMemory.peak_percent}%)${
                          visibleMemory.current_mib > 0 ? ` · ${visibleMemory.current_mib} MiB last` : ""
                        }`
                      : `${app.memory_mib} MiB allocated (${visibleMemory.limit_mib} MiB tenant ceiling)`}
                  </span>
                </div>
                {memHasSamples && visibleMemory.limit_mib > 0 && (
                  <div
                    className="meter"
                    role="meter"
                    aria-label="Memory 7-day peak"
                    aria-valuemin={0}
                    aria-valuemax={visibleMemory.limit_mib}
                    aria-valuenow={Math.min(visibleMemory.peak_mib, visibleMemory.limit_mib)}
                  >
                    <span className="meter-fill" style={{ width: `${Math.min(100, visibleMemory.peak_percent)}%` }} />
                    <span className="meter-soft" style={{ left: "85%" }} title="Memory pressure threshold (85%)" />
                  </div>
                )}
                {memRec && (memRec.status === "upsize" || memRec.status === "downsize") ? (
                  <div
                    className={
                      memRec.status === "upsize"
                        ? "credit-note credit-banner-warn"
                        : "credit-note"
                    }
                    role={memRec.status === "upsize" ? "status" : "note"}
                    style={{ marginTop: "0.5rem", marginBottom: 0 }}
                  >
                    <strong>
                      {memRec.status === "upsize"
                        ? `Consider resizing to ${memRec.recommended_tier}×`
                        : `You can downsize to ${memRec.recommended_tier}×`}
                    </strong>{" "}
                    {memRec.reason}
                    {isTiered && !app.archived && memRec.recommended_tier && memRec.recommended_tier !== tier && (
                      <>
                        {" "}
                        <button
                          type="button"
                          className="link-button"
                          style={{ fontWeight: 600, textDecoration: "underline", background: "none", border: 0, padding: 0, cursor: "pointer", color: "inherit", font: "inherit" }}
                          onClick={() => {
                            setSize(memRec.recommended_tier!);
                            const el = document.getElementById("workspace-size");
                            if (el && typeof el.scrollIntoView === "function") {
                              el.scrollIntoView({ behavior: "smooth", block: "center" });
                            }
                          }}
                        >
                          Select {memRec.recommended_tier}× in Resources
                        </button>
                      </>
                    )}
                  </div>
                ) : (
                  <span className="quiet">{memRec?.reason ?? "Not enough usage data yet."}</span>
                )}
              </div>
            )}
            {s3Summary && (
              <div className="workspace-metrics-grid" aria-label="S3 storage and transfer">
                <div className="workspace-metric">
                  <span className="workspace-metric-label">S3 stored</span>
                  <strong>{formatBytes(s3Summary.stored_bytes)}</strong>
                  <span className="quiet">
                    {s3Summary.inventory_day ? `Inventory ${s3Summary.inventory_day}` : "Awaiting daily inventory"}
                  </span>
                </div>
                <div className="workspace-metric">
                  <span className="workspace-metric-label">S3 ingress (upload)</span>
                  <strong>{formatBytes(bytesIn)}</strong>
                  <span className="quiet">Free · {s3Summary.month}</span>
                </div>
                <div className="workspace-metric">
                  <span className="workspace-metric-label">S3 egress (download)</span>
                  <strong>{formatBytes(bytesOut)}</strong>
                  <span className="quiet">Billed daily · {s3Summary.month}</span>
                </div>
              </div>
            )}
            {credits && (
              <div className="workspace-metrics-grid" aria-label="Credits spent by this app">
                <div className="workspace-metric">
                  <span className="workspace-metric-label">Compute</span>
                  <strong title={`${formatCreditsExact(credits.compute)} credits`}>
                    {formatCredits(credits.compute)} credits
                  </strong>
                  <span className="quiet">Only while awake</span>
                </div>
                <div className="workspace-metric">
                  <span className="workspace-metric-label">S3 &amp; egress</span>
                  <strong title={`${formatCreditsExact(credits.s3)} credits settled`}>
                    {formatCredits(credits.s3)} credits
                  </strong>
                  <span className="quiet">
                    {(credits.live_s3_today ?? 0) > 0
                      ? `${formatApproxCredits(credits.live_s3_today!)} credits est. today`
                      : "Settled daily"}
                  </span>
                </div>
                <div className="workspace-metric">
                  <span className="workspace-metric-label">Backups</span>
                  <strong title={`${formatCreditsExact(credits.backup_storage)} credits`}>
                    {formatCredits(credits.backup_storage)} credits
                  </strong>
                  <span className="quiet">7-day retention</span>
                </div>
                {(credits.custom_domain ?? 0) > 0 && (
                  <div className="workspace-metric">
                    <span className="workspace-metric-label">Custom domain</span>
                    <strong title={`${formatCreditsExact(credits.custom_domain ?? 0)} credits`}>
                      {formatCredits(credits.custom_domain ?? 0)} credits
                    </strong>
                    <span className="quiet">Prepaid daily</span>
                  </div>
                )}
              </div>
            )}
          </section>
        );
      })()}
      {!showSettings && upgradeBanner && (
        <section className="panel">
          {upgradeBanner}
          {(error || loadError) && <p role="alert">{error || loadError}</p>}
        </section>
      )}
      {!app.archived && (app.custom_domain_supported || app.custom_domain) && (
        <section className="panel">
          <AppCustomDomainPanel app={app} onChanged={reload} />
        </section>
      )}
      {showSettings ? (
        <section className="panel official-page">
          <h2>App settings</h2>
          <p>
            {app.current_release || app.product ? (
              <>
                Installed · {productName(app.product || app.executable_name)}{" "}
                {app.installed_version || (app.product ? "· awaiting first healthy deployment" : "")}
              </>
            ) : (
              "Upload a release to run this app."
            )}
          </p>
          {upgradeBanner}
          {resizing && !app.disk_resize?.auto && (
            <p role="status">
              Resizing the disk for {app.disk_resize?.multiplier}× resources. Your current configuration stays in
              effect until the node confirms the change.
            </p>
          )}
          {app.disk_resize?.outcome === "refused" && (
            <p role="alert">
              The node could not resize the disk for {app.disk_resize.multiplier}× resources. Your original disk and
              resources are intact.
            </p>
          )}
          {(app.product || app.private_tiered) && (
            <>
              <Size
                value={size}
                recommended={
                  app.developer_private
                    ? memory && memory.recommendation.status !== "insufficient_data"
                      ? (memory.recommendation.recommended_tier ?? 0)
                      : 0
                    : memory &&
                        (memory.recommendation.status === "upsize" || memory.recommendation.status === "downsize") &&
                        memory.recommendation.recommended_tier
                      ? memory.recommendation.recommended_tier
                      : (app.minimum_multiplier || 4)
                }
                diskMiB={app.disk_resize_supported ? undefined : app.disk_mib}
                onChange={setSize}
              />
              {memory?.recommendation.manifest_note && (
                <p className="quiet" style={{ marginTop: "0.35rem" }}>
                  {memory.recommendation.manifest_note}
                </p>
              )}
              <button
                className="secondary"
                disabled={
                  busy ||
                  app.archived ||
                  resizing ||
                  restoring ||
                  (size === app.memory_mib / 256 &&
                    (!app.disk_resize_supported || size * 2048 === app.disk_mib))
                }
                onClick={() => void mutate(() => op("app.resize", { app: app.id, multiplier: size }))}
              >
                Save resources
              </button>
            </>
          )}
          {app.archived && app.developer_private && (
            <button
              className="secondary"
              disabled={busy}
              onClick={() => void mutate(() => op("app.restore", { app: app.id }))}
            >
              Restore app
            </button>
          )}
          {(error || loadError) && <p role="alert">{error || loadError}</p>}
          {app.backup_supported && !app.archived && <AppBackupSetting app={app.id} />}
          {app.cron_supported && !app.archived && <AppSchedulesPanel app={app.id} />}
          <div className="workspace-delete">
            <DeleteApp app={app} status={status} />
          </div>
        </section>
      ) : (
        <section className="panel">
          <DeleteApp app={app} status={status} />
        </section>
      )}
      {children}
    </div>
  );
}
