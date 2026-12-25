import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { pb } from "./api";
import { appURL } from "./AppAddress";
import { Size } from "./Catalog";
import { CronSchedulePicker } from "./CronSchedulePicker";
import { describeCron, localTimezone, previewCron } from "./cron";
import DeleteSlider from "./DeleteSlider";
import { closeOnBackdropClick } from "./dialog";
import { op, type BillingMode } from "./dropApi";
import { appHash } from "./routes";
import { RuntimeSpinner } from "./RuntimeState";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import "./backups.css";

interface Workspace {
  id: string;
  name: string;
  slug: string;
  product?: string;
  max_bytes?: number;
}
interface ImportProduct {
  product: string;
  minimum_multiplier?: number;
}
interface Backup {
  id: string;
  app: string;
  name: string;
  state: string;
  created: number;
  bytes: number;
  product?: string;
  origin?: string;
  microcredits_per_gib_month?: number;
  ready_at?: number;
}
interface BackupPolicy {
  app: string;
  next_at: number;
  cron_expr?: string;
  timezone?: string;
}
interface BackupList {
  eligible_apps: Workspace[];
  import_products?: ImportProduct[];
  backups: Backup[];
  policies: BackupPolicy[];
  jobs: {
    id: string;
    backup: string;
    app: string;
    kind: string;
    state: string;
    error?: string;
  }[];
  pricing: {
    microcredits_per_gib_month: number;
    available_microcredits: number;
    metered?: boolean;
  };
}

const credits = (micro: number) =>
  (micro / 1e6).toLocaleString(undefined, { maximumFractionDigits: 6 });
const date = (seconds: number) => new Date(seconds * 1000).toLocaleString();
const size = (bytes: number) => {
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(1)} GiB`;
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
  return `${Math.max(1, Math.ceil(bytes / 1024))} KiB`;
};
const message = (error: unknown) =>
  error instanceof Error ? error.message : "The request failed. Please retry.";

function failureReason(code?: string) {
  switch (code) {
    case "archive_too_large":
      return "Archive exceeds the app backup size limit.";
    case "guest_rejected":
      return "The app could not complete the operation.";
    case "target_unavailable":
      return "The app was unavailable.";
    default:
      return "";
  }
}

function retentionEstimate(backup: Backup, rate: number) {
  let cursor = (backup.ready_at || backup.created) * 1000;
  const end = (backup.created + 604800) * 1000;
  let fraction = 0;
  while (cursor < end) {
    const now = new Date(cursor);
    const start = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1);
    const next = Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1);
    const boundary = Math.min(end, next);
    fraction += (boundary - cursor) / (next - start);
    cursor = boundary;
  }
  return credits((backup.bytes / 1024 ** 3) * rate * fraction);
}

function useBackups() {
  const [data, setData] = useState<BackupList | null>(null);
  const [error, setError] = useState("");
  const sequence = useRef(0);
  const refresh = useCallback(async () => {
    const request = ++sequence.current;
    try {
      const result = await op<BackupList>("backup.list");
      if (request === sequence.current) {
        setData(result);
        setError("");
      }
    } catch (e) {
      if (request === sequence.current) setError(message(e));
    }
  }, []);
  useEffect(() => {
    void refresh();
    return () => {
      sequence.current++;
    };
  }, [refresh]);
  return { data, error, refresh };
}

function BackupSchedulePanel({
  app,
  data,
  refresh,
  compact = false,
  billingMode,
}: {
  app: Workspace;
  data: BackupList;
  refresh: () => Promise<void>;
  compact?: boolean;
  billingMode?: BillingMode;
}) {
  const metered = billingMode === "metered" || Boolean(data.pricing.metered);
  const needsCredits = !metered && data.pricing.available_microcredits <= 0;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState("");
  const policy = data.policies.find((p) => p.app === app.id);
  const savedCron = policy?.cron_expr || "0 3 * * *";
  const savedTz = policy?.timezone || "UTC";

  const [cronExpr, setCronExpr] = useState(savedCron);
  const [timezone, setTimezone] = useState(savedTz);

  useEffect(() => {
    setCronExpr(savedCron);
    setTimezone(savedTz);
  }, [app.id, savedCron, savedTz]);

  const dirty =
    Boolean(policy) &&
    (cronExpr.trim() !== savedCron || timezone.trim() !== savedTz);
  const preview = previewCron(cronExpr, timezone, 3);
  const summary = policy ? describeCron(savedCron) : "";

  async function toggle(enabled: boolean) {
    setBusy(true);
    setError("");
    setSaved("");
    try {
      await op("backup.configure", { app: app.id, enabled });
      await refresh();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  async function saveSchedule(event: React.FormEvent) {
    event.preventDefault();
    if (!preview.valid) return;
    setBusy(true);
    setError("");
    setSaved("");
    try {
      await op("backup.configure", {
        app: app.id,
        enabled: true,
        cron_expr: cronExpr.trim(),
        timezone: timezone.trim() || localTimezone(),
      });
      await refresh();
      setSaved("Backup schedule saved.");
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  function resetDraft() {
    setCronExpr(savedCron);
    setTimezone(savedTz);
    setError("");
    setSaved("");
  }

  const switchRow = (
    <div className="backup-switch-row">
      <label className="backup-switch-label">
        <input
          type="checkbox"
          role="switch"
          className="backup-switch-input"
          checked={!!policy}
          disabled={busy || (!policy && needsCredits)}
          onChange={(event) => void toggle(event.target.checked)}
        />
        <span className="backup-switch-track" aria-hidden="true" />
        <span className="backup-switch-copy">
          <strong>Automatic backups</strong>
          <span className="quiet">
            Kept for 7 days · {credits(data.pricing.microcredits_per_gib_month)}{" "}
            credits per GiB-month{metered ? " (metered)" : ""}
          </span>
        </span>
      </label>
    </div>
  );

  if (compact) {
    return (
      <div className="backup-compact">
        {switchRow}
        {policy && (
          <p className="quiet">
            {summary} ({savedTz}) · Next scheduled backup ·{" "}
            {date(policy.next_at)}
          </p>
        )}
        {needsCredits && (
          <p>
            <a href="#/credits">Add credits</a> to create backups.
          </p>
        )}
        {error && <p role="alert">{error}</p>}
      </div>
    );
  }

  return (
    <section className="panel backup-panel">
      <div className="backup-panel-head">
        <div className="inline-flex items-center gap-1.5">
          <h2>Schedule</h2>
          <Help topic="backup-schedule" />
        </div>
        {policy ? (
          <span className="status-pill status-pill-ok">
            <span className="status-dot" aria-hidden="true" />
            Active · {summary}
          </span>
        ) : (
          <span className="status-pill status-pill-muted">Paused</span>
        )}
      </div>

      {switchRow}

      {needsCredits && (
        <p>
          <a href="#/credits">Add credits</a> to create backups.
        </p>
      )}

      {policy && (
        <form
          className="backup-schedule-form"
          onSubmit={(e) => void saveSchedule(e)}
        >
          <CronSchedulePicker
            cronExpr={cronExpr}
            timezone={timezone}
            disabled={busy}
            allowHourly={false}
            idPrefix="backup"
            onChange={(next) => {
              setCronExpr(next.cronExpr);
              setTimezone(next.timezone);
              setSaved("");
              setError("");
            }}
          />
          <div className="backup-footer-bar">
            <span className="quiet">
              {dirty
                ? "Unsaved schedule changes."
                : `Next scheduled backup · ${date(policy.next_at)}`}
            </span>
            <div className="backup-actions">
              {dirty && (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={resetDraft}
                >
                  Reset
                </button>
              )}
              <button
                type="submit"
                className={dirty ? "primary" : "secondary"}
                disabled={busy || !dirty || !preview.valid}
              >
                Save schedule
              </button>
            </div>
          </div>
        </form>
      )}

      {saved && <p role="status">{saved}</p>}
      {error && <p role="alert">{error}</p>}
    </section>
  );
}

export function AppBackupSetting({
  app,
  billingMode,
}: {
  app: string;
  billingMode?: BillingMode;
}) {
  const { data, refresh, error } = useBackups();
  const target = data?.eligible_apps?.find((a) => a.id === app);
  if (!target)
    return error ? (
      <p>
        <a href="#/backups">Manage backups</a>
      </p>
    ) : null;
  return (
    <section className="app-backup-setting">
      <div className="backup-panel-head">
        <h3>Backups</h3>
        <a href={`#/backups?app=${encodeURIComponent(app)}`}>Manage backups</a>
      </div>
      <BackupSchedulePanel
        key={app}
        app={target}
        data={data!}
        refresh={refresh}
        compact
        billingMode={billingMode}
      />
    </section>
  );
}

async function download(backup: Backup) {
  const owner = pb.authStore.record?.id;
  const res = await fetch(
    `/api/drop/backups/${encodeURIComponent(backup.id)}/download`,
    {
      headers: {
        Authorization: `Bearer ${pb.authStore.token}`,
        Accept: "application/json, application/zip",
      },
      credentials: "same-origin",
      redirect: "error",
    },
  );
  if (!res.ok)
    throw new Error(
      "The backup could not be downloaded. Refresh and try again.",
    );
  const contentType = res.headers.get("content-type") || "";
  if (contentType.includes("application/json")) {
    const signed = (await res.json()) as { url?: string; filename?: string };
    if (!owner || pb.authStore.record?.id !== owner)
      throw new Error("Sign in again to download your backup.");
    if (!signed.url)
      throw new Error(
        "The backup download link was invalid. Refresh and try again.",
      );
    const link = document.createElement("a");
    link.href = signed.url;
    link.rel = "noreferrer";
    link.download = signed.filename || `backup-${backup.id}.zip`;
    document.body.append(link);
    link.click();
    link.remove();
    return;
  }
  const blob = await res.blob();
  if (!owner || pb.authStore.record?.id !== owner)
    throw new Error("Sign in again to download your backup.");
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = `backup-${backup.id}.zip`;
  document.body.append(link);
  link.click();
  link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 30_000);
}

interface ImportBeginResult {
  backup: string;
  product: string;
  max_bytes: number;
  expires_at: string;
  proxy_upload?: {
    path: string;
    method: string;
    max_bytes: number;
    chunk_bytes?: number;
  };
  upload?: {
    url: string;
    method: string;
    headers?: Record<string, string>;
  };
}

async function readUploadError(res: Response): Promise<string> {
  let detail = `Upload failed (${res.status}).`;
  try {
    const body = (await res.json()) as { message?: string };
    if (body?.message) detail = body.message;
  } catch {
    // Keep default detail.
  }
  return detail;
}

function formatEta(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 2) return "";
  if (seconds < 60) return ` · ~${Math.ceil(seconds)}s left`;
  const mins = Math.floor(seconds / 60);
  const secs = Math.ceil(seconds % 60);
  return secs > 0 ? ` · ~${mins}m ${secs}s left` : ` · ~${mins}m left`;
}

type RestoreQueueResult = {
  backup: string;
  job: string;
  app: string;
  hostname?: string;
};

type ActiveRestoreState = {
  jobId: string;
  appId: string;
  hostname: string;
  state: "pending" | "complete" | "failed";
  error?: string;
};

function useTrackedRestore(
  active: ActiveRestoreState | null,
  setActive: Dispatch<SetStateAction<ActiveRestoreState | null>>,
  onUpdated: () => void,
) {
  useEffect(() => {
    if (!active || active.state !== "pending") return;
    let cancelled = false;
    async function poll() {
      try {
        const list = await op<BackupList>("backup.list");
        if (cancelled) return;
        const job = list.jobs.find((j) => j.id === active?.jobId);
        if (!job) return;
        if (job.state === "complete" || job.state === "failed") {
          setActive((prev) =>
            prev && prev.jobId === job.id
              ? {
                  ...prev,
                  state: job.state as "complete" | "failed",
                  error: job.error,
                }
              : prev,
          );
          onUpdated();
        }
      } catch {
        // Retry on next tick.
      }
    }
    const timer = window.setInterval(() => { if (!document.hidden) void poll(); }, 2000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [active?.jobId, active?.state, setActive, onUpdated]);
}

function RestoreProgressView({
  active,
  onBackground,
  onClose,
}: {
  active: ActiveRestoreState;
  onBackground: () => void;
  onClose: () => void;
}) {
  const url = appURL(active.hostname);
  if (active.state === "pending") {
    return (
      <div className="backup-progress-step">
        <div className="backup-progress-row" role="status">
          <RuntimeSpinner className="deploy-spinner badge-spinner" />
          <strong>Restoring…</strong>
        </div>
        <p className="quiet">
          Setting up your app and restoring your backup. You can stay here or
          continue in the background.
        </p>
        <div className="backup-actions">
          <button type="button" className="secondary" onClick={onBackground}>
            Continue in background
          </button>
        </div>
      </div>
    );
  }
  if (active.state === "complete") {
    return (
      <div className="backup-progress-step">
        <div className="backup-progress-row" role="status">
          <span className="status-pill status-pill-ok">Ready</span>
          <strong>Your app is restored.</strong>
        </div>
        <p className="quiet">Sign in to open your restored app.</p>
        <div className="backup-actions">
          <button type="button" className="secondary" onClick={onClose}>
            Done
          </button>
          <a
            className="button secondary"
            href={appHash(active.appId)}
            onClick={onClose}
          >
            View app
          </a>
          {url && (
            <a
              className="button primary"
              href={url}
              target="_blank"
              rel="noreferrer"
              onClick={onClose}
            >
              Open app →
            </a>
          )}
        </div>
      </div>
    );
  }
  return (
    <div className="backup-progress-step">
      <div className="backup-progress-row" role="alert">
        <span className="status-pill status-pill-err">Failed</span>
        <strong>{failureReason(active.error) || "Restore could not finish."}</strong>
      </div>
      <div className="backup-actions">
        <button type="button" className="secondary" onClick={onClose}>
          Close
        </button>
      </div>
    </div>
  );
}

function ImportBackupDialog({
  apps,
  products,
  initialAppId,
  developer,
  close,
  onImported,
}: {
  apps: Workspace[];
  products: ImportProduct[];
  initialAppId: string;
  developer: boolean;
  close: () => void;
  onImported: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [mode, setMode] = useState<"existing" | "new">(
    apps.length > 0 ? "existing" : "new",
  );
  const [targetAppId, setTargetAppId] = useState(
    initialAppId || apps[0]?.id || "",
  );
  const [product, setProduct] = useState(products[0]?.product || "");
  const [newName, setNewName] = useState("");
  const [multiplier, setMultiplier] = useState(
    products[0]?.minimum_multiplier || 2,
  );
  const [file, setFile] = useState<File | null>(null);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState("");
  const [progress, setProgress] = useState<{
    uploaded: number;
    total: number;
  } | null>(null);
  const [error, setError] = useState("");
  const [activeRestore, setActiveRestore] = useState<ActiveRestoreState | null>(
    null,
  );

  useTrackedRestore(activeRestore, setActiveRestore, onImported);

  useEffect(() => {
    dialog.current?.showModal();
  }, []);

  useEffect(() => {
    if (!busy || activeRestore) return;
    const handler = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", handler);
    return () => window.removeEventListener("beforeunload", handler);
  }, [busy, activeRestore]);

  const selectedApp = apps.find((a) => a.id === targetAppId) || apps[0];
  const minMultiplier =
    products.find((p) => p.product === product)?.minimum_multiplier || 2;

  async function applyImport(backupId: string) {
    setStatus("Starting restore…");
    const applyInput =
      mode === "existing" && selectedApp
        ? {
            backup: backupId,
            target_app: selectedApp.id,
            same_app: selectedApp.slug,
          }
        : {
            backup: backupId,
            new_name: newName.trim(),
            ...(developer ? { multiplier } : {}),
          };
    const queued = await op<RestoreQueueResult>(
      "backup.import_apply",
      applyInput,
      crypto.randomUUID(),
    );
    onImported();
    if (queued?.job && queued?.app) {
      setActiveRestore({
        jobId: queued.job,
        appId: queued.app,
        hostname: queued.hostname || "",
        state: "pending",
      });
      setStatus("");
      setProgress(null);
      return;
    }
    dialog.current?.close();
  }

  async function submit() {
    if (!file) return;
    setBusy(true);
    setError("");
    setProgress(null);
    try {
      setStatus("Preparing upload…");
      const beginInput =
        mode === "existing" && selectedApp
          ? {
              target_app: selectedApp.id,
              bytes: file.size,
            }
          : {
              product,
              name: newName.trim(),
              bytes: file.size,
              ...(developer ? { multiplier } : {}),
            };
      const began = await op<ImportBeginResult>(
        "backup.import_begin",
        beginInput,
      );

      if (began.proxy_upload && file.size <= began.proxy_upload.max_bytes) {
        const method = began.proxy_upload.method || "PUT";
        const chunkBytes = Math.min(
          began.proxy_upload.chunk_bytes || 16 * 1024 * 1024,
          90 * 1024 * 1024,
        );
        setProgress({ uploaded: 0, total: file.size });

        if (file.size <= chunkBytes) {
          setStatus(`Uploading ${size(file.size)}…`);
          const res = await fetch(began.proxy_upload.path, {
            method,
            headers: { "Content-Type": "application/zip" },
            body: file,
          });
          if (!res.ok) {
            throw new Error(await readUploadError(res));
          }
          setProgress({ uploaded: file.size, total: file.size });
        } else {
          const startedAt = Date.now();
          let resumedCount = 0;
          for (let offset = 0; offset < file.size; ) {
            const end = Math.min(offset + chunkBytes, file.size);
            const pct = Math.floor((offset / file.size) * 100);
            const elapsedSec = (Date.now() - startedAt) / 1000;
            const eta =
              offset > 0 && elapsedSec > 1
                ? formatEta(((file.size - offset) * elapsedSec) / offset)
                : "";
            setStatus(
              `Uploading ${size(offset)} of ${size(file.size)} (${pct}%)${eta}…`,
            );
            const chunk = file.slice(offset, end);
            let res: Response | null = null;
            for (let attempt = 0; attempt < 3; attempt++) {
              try {
                res = await fetch(began.proxy_upload.path, {
                  method,
                  headers: {
                    "Content-Type": "application/octet-stream",
                    "Content-Range": `bytes ${offset}-${end - 1}/${file.size}`,
                  },
                  body: chunk,
                });
                if (res.status === 429 && attempt < 2) {
                  const retryAfter =
                    Number(res.headers.get("Retry-After")) || 2;
                  await new Promise((r) =>
                    setTimeout(r, Math.min(retryAfter, 10) * 1000),
                  );
                  continue;
                }
                if (res.status < 500 || attempt === 2) break;
              } catch (err) {
                if (attempt === 2) throw err;
              }
              await new Promise((r) => setTimeout(r, (attempt + 1) * 750));
            }
            if (res && res.status === 409 && resumedCount < 5) {
              const payload = (await res.json().catch(() => null)) as {
                code?: string;
                data?: { received_bytes?: number };
              } | null;
              const serverOffset = payload?.data?.received_bytes;
              if (
                payload?.code === "upload_offset_mismatch" &&
                typeof serverOffset === "number" &&
                serverOffset >= 0 &&
                serverOffset <= file.size
              ) {
                resumedCount++;
                offset = serverOffset;
                setProgress({ uploaded: offset, total: file.size });
                continue;
              }
              throw new Error("Upload offset mismatch. Please try again.");
            }
            if (!res || (!res.ok && res.status !== 202)) {
              throw new Error(
                res ? await readUploadError(res) : "Upload failed.",
              );
            }
            offset = end;
            setProgress({ uploaded: offset, total: file.size });
          }
        }
        await applyImport(began.backup);
        return;
      }

      if (began.upload) {
        setStatus(`Uploading ${size(file.size)}…`);
        const headers: Record<string, string> = {};
        for (const [k, v] of Object.entries(began.upload.headers || {})) {
          if (k.toLowerCase() !== "content-length") headers[k] = v;
        }
        const res = await fetch(began.upload.url, {
          method: began.upload.method || "PUT",
          headers,
          body: file,
        });
        if (!res.ok && res.status !== 412) {
          throw new Error(`Storage upload failed (${res.status}).`);
        }
        await applyImport(began.backup);
        return;
      }

      throw new Error("No upload channel is available for this archive size.");
    } catch (e) {
      setError(message(e));
      setStatus("");
      setProgress(null);
    } finally {
      setBusy(false);
    }
  }

  const canSubmitNew =
    !!file && !busy && mode === "new" && !!product && newName.trim().length > 0;

  return (
    <dialog
      ref={dialog}
      className="backup-dialog"
      aria-labelledby="backup-import-title"
      onClose={close}
      onClick={busy ? undefined : closeOnBackdropClick}
      onCancel={(event) => {
        if (busy) event.preventDefault();
      }}
    >
      <h2 id="backup-import-title" className="inline-flex items-center gap-1.5">
        Import backup (.zip) <Help topic="backup-import" />
      </h2>
      {activeRestore ? (
        <RestoreProgressView
          active={activeRestore}
          onBackground={() => {
            onImported();
            dialog.current?.close();
          }}
          onClose={() => dialog.current?.close()}
        />
      ) : (
        <>
          <p className="quiet">
            Upload a portable backup ZIP exported from a self-hosted instance or
            another Drop workspace.
          </p>
          <form
        className="backup-restore-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (mode === "new" && canSubmitNew) void submit();
        }}
      >
        <label>
          Backup archive (.zip)
          <input
            type="file"
            accept=".zip,application/zip"
            disabled={busy}
            onChange={(e) => {
              const f = e.target.files?.[0] ?? null;
              setFile(f);
              setError("");
            }}
            required
          />
        </label>
        {file && (
          <p className="quiet">
            Selected {file.name} ({size(file.size)})
          </p>
        )}
        <label>
          Destination
          <select
            value={mode}
            disabled={busy}
            onChange={(e) => {
              setMode(e.target.value as "existing" | "new");
              setError("");
            }}
          >
            {apps.length > 0 && (
              <option value="existing">Replace an existing app</option>
            )}
            {products.length > 0 && (
              <option value="new">Create a new app</option>
            )}
          </select>
        </label>
        {mode === "existing" && selectedApp ? (
          <>
            <label>
              Target app
              <select
                value={selectedApp.id}
                disabled={busy}
                onChange={(e) => {
                  setTargetAppId(e.target.value);
                  setError("");
                }}
              >
                {apps.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name} · {a.slug}
                  </option>
                ))}
              </select>
            </label>
            <p>
              This replaces the current contents of {selectedApp.name} (
              <code>{selectedApp.slug}</code>) with the uploaded backup.
            </p>
            <DeleteSlider
              disabled={busy || !file}
              ariaLabel="Slide to replace app with backup"
              label={busy ? "Importing…" : "Slide to replace app"}
              onConfirm={() => void submit()}
            />
          </>
        ) : (
          <>
            <label>
              Product
              <select
                value={product}
                disabled={busy}
                onChange={(e) => {
                  const next = e.target.value;
                  setProduct(next);
                  const found = products.find((p) => p.product === next);
                  if (found?.minimum_multiplier)
                    setMultiplier(found.minimum_multiplier);
                }}
              >
                {products.map((p) => (
                  <option key={p.product} value={p.product}>
                    {p.product}
                  </option>
                ))}
              </select>
            </label>
            <label>
              New app name
              <input
                value={newName}
                disabled={busy}
                placeholder="My Workspace"
                onChange={(e) => setNewName(e.target.value)}
                required
              />
            </label>
            {developer && (
              <Size
                value={multiplier}
                recommended={minMultiplier}
                onChange={setMultiplier}
              />
            )}
          </>
        )}
        {progress && (
          <progress
            className="backup-upload-progress"
            max={progress.total}
            value={progress.uploaded}
          />
        )}
        {status && <p role="status">{status}</p>}
        {error && <p role="alert">{error}</p>}
        <div className="backup-actions">
          <button
            type="button"
            className="secondary"
            disabled={busy}
            onClick={() => dialog.current?.close()}
          >
            Cancel
          </button>
          {mode === "new" && (
            <button type="submit" className="primary" disabled={!canSubmitNew}>
              {busy ? "Importing…" : "Upload & import"}
            </button>
          )}
        </div>
      </form>
        </>
      )}
    </dialog>
  );
}

function RestoreDialog({
  backup,
  source,
  products,
  developer,
  close,
  onQueued,
}: {
  backup: Backup;
  source?: Workspace;
  products: ImportProduct[];
  developer: boolean;
  close: () => void;
  onQueued: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [target, setTarget] = useState("new");
  const [name, setName] = useState(backup.name + " restored");
  const minMultiplier =
    products.find((p) => p.product === (backup.product || source?.product))
      ?.minimum_multiplier || 2;
  const [multiplier, setMultiplier] = useState(minMultiplier);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [activeRestore, setActiveRestore] = useState<ActiveRestoreState | null>(
    null,
  );
  const attempt = useRef({ input: "", key: "" });
  useTrackedRestore(activeRestore, setActiveRestore, onQueued);
  useEffect(() => {
    dialog.current?.showModal();
  }, []);
  const same = target === "same";
  async function restore() {
    if (busy) return;
    if (same && !source) return;
    setBusy(true);
    setError("");
    const input =
      same && source
        ? { backup: backup.id, same_app: source.slug }
        : {
            backup: backup.id,
            new_name: name.trim(),
            ...(developer ? { multiplier } : {}),
          };
    const serialized = JSON.stringify(input);
    if (attempt.current.input !== serialized)
      attempt.current = { input: serialized, key: crypto.randomUUID() };
    try {
      const queued = await op<RestoreQueueResult>(
        "backup.restore",
        input,
        attempt.current.key,
      );
      onQueued();
      if (queued?.job && queued?.app) {
        setActiveRestore({
          jobId: queued.job,
          appId: queued.app,
          hostname: queued.hostname || "",
          state: "pending",
        });
        return;
      }
      dialog.current?.close();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <dialog
      ref={dialog}
      className="backup-dialog"
      aria-labelledby="backup-restore-title"
      onClose={close}
      onClick={busy ? undefined : closeOnBackdropClick}
      onCancel={(event) => {
        if (busy) event.preventDefault();
      }}
    >
      <h2 id="backup-restore-title">Restore {backup.name}</h2>
      {activeRestore ? (
        <RestoreProgressView
          active={activeRestore}
          onBackground={() => {
            onQueued();
            dialog.current?.close();
          }}
          onClose={() => dialog.current?.close()}
        />
      ) : (
        <>
          <p className="quiet">Backup from {date(backup.created)}</p>
          <form
        className="backup-restore-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (!same) void restore();
        }}
      >
        <label>
          Destination
          <select
            value={target}
            onChange={(event) => setTarget(event.target.value)}
            disabled={busy}
          >
            <option value="new">New app</option>
            {source && <option value="same">Original app</option>}
          </select>
        </label>
        {same && source ? (
          <>
            <p>
              This replaces the current contents of {source.name} (
              <code>{source.slug}</code>) with this backup.
            </p>
            <DeleteSlider
              disabled={busy}
              ariaLabel="Slide to replace original app"
              label={busy ? "Restoring…" : "Slide to replace original app"}
              onConfirm={() => void restore()}
            />
          </>
        ) : (
          <>
            <label>
              New app name
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                required
                disabled={busy}
              />
            </label>
            {developer && (
              <Size
                value={multiplier}
                recommended={minMultiplier}
                onChange={setMultiplier}
              />
            )}
          </>
        )}
        {error && <p role="alert">{error}</p>}
        <div className="backup-actions">
          <button
            type="button"
            className="secondary"
            disabled={busy}
            onClick={() => dialog.current?.close()}
          >
            Cancel
          </button>
          {!same && (
            <button
              type="submit"
              className="primary"
              disabled={busy || !name.trim()}
            >
              Restore into new app
            </button>
          )}
        </div>
      </form>
        </>
      )}
    </dialog>
  );
}

function DeleteBackupDialog({
  backup,
  close,
  onDeleted,
}: {
  backup: Backup;
  close: () => void;
  onDeleted: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const attempt = useRef({ id: "", key: "" });
  useEffect(() => {
    dialog.current?.showModal();
  }, []);
  async function remove() {
    if (busy) return;
    if (attempt.current.id !== backup.id)
      attempt.current = { id: backup.id, key: crypto.randomUUID() };
    setBusy(true);
    setError("");
    try {
      await op("backup.delete", { backup: backup.id }, attempt.current.key);
      window.dispatchEvent(new Event("drop-credits-changed"));
      onDeleted();
      dialog.current?.close();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <dialog
      ref={dialog}
      className="backup-dialog"
      aria-labelledby="backup-delete-title"
      onClose={close}
      onClick={busy ? undefined : closeOnBackdropClick}
      onCancel={(event) => {
        if (busy) event.preventDefault();
      }}
    >
      <h2 id="backup-delete-title">Delete backup of {backup.name}?</h2>
      <p className="quiet">
        Backup from {date(backup.created)}
        {backup.state === "ready" && ` · ${size(backup.bytes)}`}
      </p>
      <p>
        {backup.state === "ready"
          ? "This permanently removes the backup archive and stops future storage charges for it."
          : "This removes the failed backup record."}
      </p>
      <form
        className="backup-delete-form"
        onSubmit={(event) => event.preventDefault()}
      >
        <DeleteSlider
          disabled={busy}
          ariaLabel="Slide to delete backup"
          onConfirm={() => void remove()}
        />
        {error && <p role="alert">{error}</p>}
        <div className="backup-actions">
          <button
            autoFocus
            type="button"
            className="secondary"
            disabled={busy}
            onClick={() => dialog.current?.close()}
          >
            Keep backup
          </button>
        </div>
      </form>
    </dialog>
  );
}

export default function Backups({
  initialApp = "",
  developer = false,
  billingMode,
}: {
  initialApp?: string;
  developer?: boolean;
  billingMode?: BillingMode;
}) {
  const { data, error, refresh } = useBackups();
  const metered = billingMode === "metered" || Boolean(data?.pricing?.metered);
  const needsCredits = !metered && (data?.pricing.available_microcredits ?? 0) <= 0;
  const [selected, setSelected] = useState(initialApp);
  const [restore, setRestore] = useState<Backup | null>(null);
  const [deleting, setDeleting] = useState<Backup | null>(null);
  const [importing, setImporting] = useState(false);
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [failure, setFailure] = useState("");
  const captureKey = useRef({ app: "", key: "" });
  const apps = data?.eligible_apps ?? [];
  const app = apps.find((a) => a.id === selected) ?? apps[0];
  const pending = !!data?.jobs.some((j) => j.state === "pending");
  useEffect(() => {
    if (!pending) return;
    const timer = window.setInterval(() => { if (!document.hidden) void refresh(); }, 3000);
    return () => window.clearInterval(timer);
  }, [pending, refresh]);

  async function capture() {
    if (!app) return;
    if (captureKey.current.app !== app.id)
      captureKey.current = { app: app.id, key: crypto.randomUUID() };
    setBusy(true);
    setFailure("");
    setFeedback("");
    try {
      await op("backup.create", { app: app.id }, captureKey.current.key);
      captureKey.current.app = "";
      setFeedback("Backup queued.");
      await refresh();
    } catch (e) {
      setFailure(message(e));
    } finally {
      setBusy(false);
    }
  }

  const totalBytes = (data?.backups ?? [])
    .filter((b) => b.state === "ready")
    .reduce((sum, b) => sum + b.bytes, 0);

  return (
    <div className="backups-page">
      <div className="backups-page-head">
        <div>
          <div className="inline-flex items-center gap-1">
            <h1>Backups</h1>
            <Help topic="backups" />
          </div>
          <p className="quiet">
            Automatic copies kept for 7 days. Restore anytime or download a ZIP.
          </p>
        </div>
        {data && (app || (data.import_products?.length ?? 0) > 0) && (
          <div className="backups-header-controls">
            {app && (
              <>
                <select
                  aria-label="App"
                  value={app.id}
                  onChange={(e) => {
                    setSelected(e.target.value);
                    setFailure("");
                    setFeedback("");
                  }}
                >
                  {apps.map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name} · {a.slug}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  className="primary"
                  disabled={
                    busy ||
                    needsCredits ||
                    data.jobs.some(
                      (j) => j.app === app.id && j.state === "pending",
                    )
                  }
                  onClick={() => void capture()}
                >
                  Back up now
                </button>
              </>
            )}
            <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={() => setImporting(true)}
            >
              Import backup
            </button>
          </div>
        )}
      </div>

      <PageExplainer id={helpIds.page("backups")} topic="backups" />

      {error && (
        <p role="alert">
          {error}{" "}
          <button className="secondary" onClick={() => void refresh()}>
            Retry
          </button>
        </p>
      )}
      {!data && !error && <p role="status">Loading backups…</p>}
      {data && (
        <>
          {data.jobs.some(
            (j) => j.kind === "restore" && j.state === "pending",
          ) && (
            <section className="panel backup-panel backup-active-restores">
              <h2>Restoring</h2>
              {data.jobs
                .filter((j) => j.kind === "restore" && j.state === "pending")
                .map((j) => (
                  <div className="backup-record" key={j.id}>
                    <div className="backup-record-title">
                      <strong>
                        {data.backups.find((b) => b.id === j.backup)?.name ||
                          "App backup"}
                      </strong>
                      <span className="status-pill status-pill-warn">
                        <span className="status-dot" aria-hidden="true" />
                        Restoring…
                      </span>
                    </div>
                    <div className="backup-actions">
                      <a href={appHash(j.app)}>View app</a>
                      <button
                        type="button"
                        className="secondary"
                        disabled={busy}
                        onClick={async () => {
                          setBusy(true);
                          setFailure("");
                          try {
                            await op("backup.job_cancel", { job: j.id });
                            await refresh();
                          } catch (e) {
                            setFailure(message(e));
                          } finally {
                            setBusy(false);
                          }
                        }}
                      >
                        Cancel
                      </button>
                    </div>
                  </div>
                ))}
            </section>
          )}
          {app ? (
            <BackupSchedulePanel
              key={app.id}
              app={app}
              data={data}
              refresh={refresh}
              billingMode={billingMode}
            />
          ) : (
            <section className="panel backup-panel">
              <h2>Schedule</h2>
              <p className="quiet">
                Backups are available for apps that support automatic copies.
              </p>
            </section>
          )}

          <section className="panel backup-panel">
            <div className="backup-panel-head">
              <div className="inline-flex items-center gap-1">
                <h2>
                  Saved backups{" "}
                  {data.backups.length > 0 && (
                    <span className="quiet">({data.backups.length})</span>
                  )}
                </h2>
                <Help topic="backups-restore" />
              </div>
              {totalBytes > 0 && (
                <span className="quiet">{size(totalBytes)} stored</span>
              )}
            </div>
            {data.backups.length === 0 && (
              <p className="quiet">No backups yet.</p>
            )}
            {data.backups.map((b) => (
              <article className="backup-record" key={b.id}>
                <div>
                  <div className="backup-record-title">
                    <strong>{b.name}</strong>
                    {b.state === "ready" && (
                      <span className="status-pill status-pill-ok">Ready</span>
                    )}
                    {b.state === "pending" && (
                      <span className="status-pill status-pill-warn">
                        <span className="status-dot" aria-hidden="true" />
                        Backing up…
                      </span>
                    )}
                    {b.state === "failed" && (
                      <span className="status-pill status-pill-err">Failed</span>
                    )}
                  </div>
                  <p className="quiet">
                    {date(b.created)}
                    {b.state === "ready" && ` · ${size(b.bytes)}`}
                    {b.state === "ready" && ` · Expires ${date(b.created + 604800)}`}
                    {b.state === "ready" &&
                      b.microcredits_per_gib_month !== undefined && (
                        <>
                          {" "}
                          · Estimated storage through expiry ·{" "}
                          {retentionEstimate(b, b.microcredits_per_gib_month)}{" "}
                          credits
                        </>
                      )}
                  </p>
                  {b.state === "failed" && (
                    <p>
                      {failureReason(
                        data.jobs.find(
                          (j) => j.kind === "capture" && j.backup === b.id,
                        )?.error,
                      )}
                    </p>
                  )}
                </div>
                {(b.state === "ready" || b.state === "failed") && (
                  <div className="backup-actions">
                    {b.state === "ready" && (
                      <>
                        <button
                          className="secondary"
                          disabled={busy}
                          onClick={async () => {
                            setBusy(true);
                            setFailure("");
                            try {
                              await download(b);
                            } catch (e) {
                              setFailure(message(e));
                            } finally {
                              setBusy(false);
                            }
                          }}
                        >
                          Download ZIP
                        </button>
                        <button
                          className="secondary"
                          onClick={() => setRestore(b)}
                        >
                          Restore
                        </button>
                      </>
                    )}
                    <button
                      type="button"
                      className="secondary backup-delete"
                      disabled={
                        busy ||
                        data.jobs.some(
                          (j) => j.backup === b.id && j.state === "pending",
                        )
                      }
                      onClick={() => setDeleting(b)}
                    >
                      Delete
                    </button>
                  </div>
                )}
              </article>
            ))}
          </section>

          {data.jobs.some(
            (j) => j.kind === "restore" && j.state !== "pending",
          ) && (
            <section className="panel backup-panel">
              <h2>Recent restores</h2>
              {data.jobs
                .filter((j) => j.kind === "restore" && j.state !== "pending")
                .map((j) => (
                  <div className="backup-record" key={j.id}>
                    <div className="backup-record-title">
                      <strong>
                        {data.backups.find((b) => b.id === j.backup)?.name ||
                          "App backup"}
                      </strong>
                      {j.state === "complete" && (
                        <span className="status-pill status-pill-ok">
                          Restored
                        </span>
                      )}
                      {j.state === "failed" && (
                        <span className="status-pill status-pill-err">
                          Failed
                        </span>
                      )}
                      {j.state === "failed" && failureReason(j.error) && (
                        <span className="quiet">{failureReason(j.error)}</span>
                      )}
                    </div>
                    <a href={appHash(j.app)}>View destination app</a>
                  </div>
                ))}
            </section>
          )}
        </>
      )}
      {feedback && <p role="status">{feedback}</p>}
      {failure && <p role="alert">{failure}</p>}
      {restore && (
        <RestoreDialog
          backup={restore}
          source={apps.find((a) => a.id === restore.app)}
          products={data?.import_products ?? []}
          developer={developer}
          close={() => setRestore(null)}
          onQueued={() => {
            setFeedback("Restore queued.");
            setFailure("");
            void refresh();
          }}
        />
      )}
      {importing && data && (
        <ImportBackupDialog
          apps={apps}
          products={data.import_products ?? []}
          initialAppId={app?.id ?? ""}
          developer={developer}
          close={() => setImporting(false)}
          onImported={() => {
            setFeedback("Import queued.");
            setFailure("");
            void refresh();
          }}
        />
      )}
      {deleting && (
        <DeleteBackupDialog
          backup={deleting}
          close={() => setDeleting(null)}
          onDeleted={() => {
            setFeedback("Backup deleted.");
            setFailure("");
            void refresh();
          }}
        />
      )}
    </div>
  );
}
