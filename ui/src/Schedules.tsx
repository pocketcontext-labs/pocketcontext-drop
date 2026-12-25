import { useCallback, useEffect, useRef, useState } from "react";
import { CronSchedulePicker } from "./CronSchedulePicker";
import { describeCron, localTimezone, previewCron } from "./cron";
import { closeOnBackdropClick } from "./dialog";
import { op } from "./dropApi";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { viewHashes } from "./routes";
import { ENTERPRISE_BUILDER_ROLE_HASH, ENTERPRISE_TRIAL_URL } from "./FlowPage";
import "./backups.css";

interface EligibleApp {
  id: string;
  name: string;
  slug: string;
}

interface ScheduleRecord {
  id: string;
  app: string;
  name: string;
  kind: string;
  cron_expr: string;
  timezone: string;
  job: string;
  params?: Record<string, unknown>;
  timeout_sec: number;
  enabled: boolean;
  next_at: number;
  next_runs?: number[];
  last_run_at?: number;
  last_status?: string;
  last_error?: string;
}

interface CronRun {
  id: string;
  schedule: string;
  app: string;
  trigger: string;
  job: string;
  scheduled_at: number;
  state: string;
  status_code?: number;
  duration_ms?: number;
  error?: string;
  created: number;
  finished_at?: number;
}

interface ScheduleList {
  eligible_apps: EligibleApp[];
  schedules: ScheduleRecord[];
  runs: CronRun[];
}

const formatDate = (seconds?: number) =>
  seconds ? new Date(seconds * 1000).toLocaleString() : "—";

const errText = (error: unknown) =>
  error instanceof Error ? error.message : "The request failed. Please retry.";

function friendlyOutcome(state: string, error?: string): {
  label: string;
  tone: "ok" | "warn" | "err";
} {
  if (state === "pending") return { label: "Running…", tone: "warn" };
  if (state === "complete" || state === "ok")
    return { label: "Succeeded", tone: "ok" };
  if (error === "timeout") return { label: "Timed out", tone: "err" };
  return { label: "Failed", tone: "err" };
}

function useSchedules(appFilter?: string) {
  const [data, setData] = useState<ScheduleList | null>(null);
  const [error, setError] = useState("");
  const seq = useRef(0);

  const refresh = useCallback(async () => {
    const id = ++seq.current;
    try {
      const res = await op<ScheduleList>(
        "schedule.list",
        appFilter ? { app: appFilter } : {},
      );
      if (id === seq.current) {
        setData(res);
        setError("");
      }
    } catch (e) {
      if (id === seq.current) setError(errText(e));
    }
  }, [appFilter]);

  useEffect(() => {
    void refresh();
    return () => {
      seq.current++;
    };
  }, [refresh]);

  const pending = !!data?.runs?.some((r) => r.state === "pending");
  useEffect(() => {
    if (!pending) return;
    const timer = window.setInterval(() => { if (!document.hidden) void refresh(); }, 3000);
    return () => window.clearInterval(timer);
  }, [pending, refresh]);

  return { data, error, refresh };
}

interface SchedulePrefill {
  app?: string;
  name?: string;
  job?: string;
  cron?: string;
  tz?: string;
}

function readSchedulePrefillFromHash(): SchedulePrefill | null {
  if (typeof window === "undefined") return null;
  const qIdx = window.location.hash.indexOf("?");
  if (qIdx < 0) return null;
  const params = new URLSearchParams(window.location.hash.slice(qIdx + 1));
  if (params.get("new") !== "1" && !params.get("job")) return null;
  return {
    app: params.get("app") || undefined,
    name: params.get("name") || undefined,
    job: params.get("job") || undefined,
    cron: params.get("cron") || undefined,
    tz: params.get("tz") || undefined,
  };
}

function ScheduleDialog({
  apps,
  initialApp,
  editing,
  prefill,
  close,
  onSaved,
}: {
  apps: EligibleApp[];
  initialApp?: string;
  editing?: ScheduleRecord | null;
  prefill?: SchedulePrefill | null;
  close: () => void;
  onSaved: (notice: string) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [appId, setAppId] = useState(
    editing?.app || prefill?.app || initialApp || apps[0]?.id || "",
  );
  const [name, setName] = useState(editing?.name || prefill?.name || "");
  const [job, setJob] = useState(editing?.job || prefill?.job || "");
  const [cronExpr, setCronExpr] = useState(
    editing?.cron_expr || prefill?.cron || "0 3 * * *",
  );
  const [timezone, setTimezone] = useState(
    editing?.timezone || prefill?.tz || localTimezone(),
  );
  const [paramsText, setParamsText] = useState(
    editing?.params ? JSON.stringify(editing.params) : "{}",
  );
  const [timeoutSec, setTimeoutSec] = useState(editing?.timeout_sec || 60);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    dialog.current?.showModal();
  }, []);

  const preview = previewCron(cronExpr, timezone, 3);
  const hasAdvanced =
    Boolean(editing?.params && Object.keys(editing.params).length > 0) ||
    Boolean(editing && editing.job !== editing.name) ||
    Boolean(editing && editing.timeout_sec !== 60) ||
    Boolean(prefill?.job && prefill.job !== (prefill.name || ""));

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!preview.valid) return;
    setBusy(true);
    setError("");
    try {
      let parsed: Record<string, unknown> = {};
      if (paramsText.trim()) {
        const raw = JSON.parse(paramsText);
        if (!raw || typeof raw !== "object" || Array.isArray(raw))
          throw new Error("Settings must be a JSON object.");
        parsed = raw as Record<string, unknown>;
      }
      if (editing) {
        await op("schedule.update", {
          schedule: editing.id,
          job: job.trim() || editing.job,
          cron_expr: cronExpr.trim(),
          timezone: timezone.trim() || "UTC",
          params: parsed,
          timeout_sec: timeoutSec,
        });
        onSaved(`Updated ${editing.name}.`);
      } else {
        await op("schedule.create", {
          app: appId,
          name: name.trim(),
          job: job.trim() || name.trim(),
          cron_expr: cronExpr.trim(),
          timezone: timezone.trim() || "UTC",
          params: parsed,
          timeout_sec: timeoutSec,
        });
        onSaved(`Created ${name.trim()}.`);
      }
      dialog.current?.close();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <dialog
      ref={dialog}
      className="backup-dialog"
      aria-labelledby="schedule-dialog-title"
      onClose={close}
      onClick={busy ? undefined : closeOnBackdropClick}
      onCancel={(event) => {
        if (busy) event.preventDefault();
      }}
    >
      <div>
        <h2 id="schedule-dialog-title">
          {editing ? `Edit ${editing.name}` : "New schedule"}
        </h2>
        <p className="quiet" style={{ margin: 0 }}>
          Your app wakes automatically when it runs and sleeps afterward.
        </p>
      </div>

      <form
        className="backup-restore-form"
        style={{ marginTop: "1rem" }}
        onSubmit={(e) => void submit(e)}
      >
        <div className="cron-grid">
          {!editing ? (
            <label className="cron-field">
              App
              <select
                value={appId}
                disabled={busy}
                onChange={(e) => setAppId(e.target.value)}
              >
                {apps.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <label className="cron-field">
              Task name
              <input value={name} disabled />
            </label>
          )}
          {!editing && (
            <label className="cron-field">
              Task name
              <input
                value={name}
                disabled={busy}
                onChange={(e) => setName(e.target.value)}
                placeholder="nightly-digest"
                required
              />
            </label>
          )}
        </div>

        <CronSchedulePicker
          cronExpr={cronExpr}
          timezone={timezone}
          disabled={busy}
          allowHourly
          idPrefix="schedule-modal"
          onChange={(next) => {
            setCronExpr(next.cronExpr);
            setTimezone(next.timezone);
          }}
        />

        <details className="schedule-advanced" open={hasAdvanced}>
          <summary>
            Advanced options{" "}
            <span className="quiet">(optional settings &amp; timeout)</span>
          </summary>
          <div className="schedule-advanced-body">
            <div className="cron-grid">
              <label className="cron-field">
                Action key
                <input
                  value={job}
                  disabled={busy}
                  onChange={(e) => setJob(e.target.value)}
                  placeholder="Defaults to task name"
                />
              </label>
              <label className="cron-field">
                Timeout (seconds)
                <input
                  type="number"
                  min={1}
                  max={300}
                  value={timeoutSec}
                  disabled={busy}
                  onChange={(e) => setTimeoutSec(Number(e.target.value) || 60)}
                />
              </label>
            </div>
            <label className="cron-field">
              Settings (JSON)
              <textarea
                rows={2}
                value={paramsText}
                disabled={busy}
                onChange={(e) => setParamsText(e.target.value)}
              />
            </label>
          </div>
        </details>

        {error && <p role="alert">{error}</p>}

        <div className="backup-footer-bar">
          <span className="quiet">Billed only while your app is awake.</span>
          <div className="backup-actions">
            <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={() => dialog.current?.close()}
            >
              Cancel
            </button>
            <button
              type="submit"
              className="primary"
              disabled={
                busy || !preview.valid || (!editing && (!name.trim() || !appId))
              }
            >
              {editing ? "Save changes" : "Create schedule"}
            </button>
          </div>
        </div>
      </form>
    </dialog>
  );
}

function OutcomePill({ state, error }: { state: string; error?: string }) {
  const { label, tone } = friendlyOutcome(state, error);
  const cls =
    tone === "ok"
      ? "status-pill status-pill-ok"
      : tone === "warn"
        ? "status-pill status-pill-warn"
        : "status-pill status-pill-err";
  return (
    <span className={cls}>
      {tone === "warn" && <span className="status-dot" aria-hidden="true" />}
      {label}
    </span>
  );
}

export default function Schedules({
  initialApp = "",
  developer = false,
  enterprise = false,
}: {
  initialApp?: string;
  developer?: boolean;
  enterprise?: boolean;
}) {
  const [filterApp, setFilterApp] = useState(initialApp);
  const { data, error: loadError, refresh } = useSchedules();
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [error, setError] = useState("");
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<ScheduleRecord | null>(null);
  const [prefill, setPrefill] = useState<SchedulePrefill | null>(null);
  const prefillHandled = useRef(false);

  const apps = data?.eligible_apps ?? [];
  const appNames = new Map(apps.map((a) => [a.id, a.name]));
  const allSchedules = data?.schedules ?? [];
  const allRuns = data?.runs ?? [];

  useEffect(() => {
    if (!data || prefillHandled.current) return;
    const req = readSchedulePrefillFromHash();
    if (!req) return;
    prefillHandled.current = true;
    const targetApp = req.app || initialApp;
    if (targetApp) setFilterApp(targetApp);
    // Clean deep-link params from hash so refreshing won't re-open the modal.
    const cleanHash = targetApp
      ? `${viewHashes.schedules}?app=${encodeURIComponent(targetApp)}`
      : viewHashes.schedules;
    window.history.replaceState(
      null,
      "",
      window.location.pathname + window.location.search + cleanHash,
    );
    const existing = req.job
      ? data.schedules.find(
          (s) => (!targetApp || s.app === targetApp) && s.job === req.job,
        )
      : undefined;
    if (existing) {
      setFeedback(
        `Schedule “${existing.name}” (job ${existing.job}) is already configured below — you can run, pause, or edit it.`,
      );
      return;
    }
    if (data.eligible_apps.some((a) => !targetApp || a.id === targetApp)) {
      setEditing(null);
      setPrefill({ ...req, app: targetApp || data.eligible_apps[0]?.id });
      setDialogOpen(true);
    }
  }, [data, initialApp]);
  const schedules = filterApp
    ? allSchedules.filter((s) => s.app === filterApp)
    : allSchedules;
  const runs = filterApp
    ? allRuns.filter((r) => r.app === filterApp)
    : allRuns;

  async function toggleSchedule(s: ScheduleRecord) {
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      await op("schedule.update", { schedule: s.id, enabled: !s.enabled });
      setFeedback(s.enabled ? `Paused ${s.name}.` : `Resumed ${s.name}.`);
      await refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  async function runNow(s: ScheduleRecord) {
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      await op("schedule.run", { schedule: s.id }, crypto.randomUUID());
      setFeedback(`Started ${s.name}.`);
      await refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  async function removeSchedule(s: ScheduleRecord) {
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      await op("schedule.delete", { schedule: s.id });
      setFeedback(`Deleted ${s.name}.`);
      await refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="backups-page">
      <div className="backups-page-head">
        <div>
          <div className="inline-flex items-center gap-1">
            <h1>Schedules</h1>
            <Help topic="cron-schedule" />
          </div>
          <p className="quiet">
            Run tasks automatically on a schedule. Apps wake when a task runs
            and sleep in between.
          </p>
        </div>
        {data && apps.length > 0 && (
          <div className="backups-header-controls">
            <select
              aria-label="Filter by app"
              value={filterApp}
              onChange={(e) => setFilterApp(e.target.value)}
            >
              <option value="">All apps ({apps.length})</option>
              {apps.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
            <button
              type="button"
              className="primary"
              disabled={busy}
              onClick={() => {
                setEditing(null);
                setDialogOpen(true);
              }}
            >
              + New schedule
            </button>
          </div>
        )}
      </div>

      <PageExplainer id={helpIds.page("schedules")} topic="schedules" />

      {loadError && (
        <p role="alert">
          {loadError}{" "}
          <button className="secondary" onClick={() => void refresh()}>
            Retry
          </button>
        </p>
      )}
      {!data && !loadError && <p role="status">Loading schedules…</p>}

      {data && apps.length === 0 && (
        <section className="panel backup-panel schedule-empty-panel">
          <div className="schedule-empty-box">
            <div className="schedule-empty-icon" aria-hidden="true">
              <svg
                width="22"
                height="22"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.9"
                strokeLinecap="round"
                strokeLinejoin="round"
              >
                <circle cx="12" cy="12" r="9" />
                <path d="M12 7v5l3 2" />
              </svg>
            </div>
            <h2>No scheduled tasks yet</h2>
            <p className="quiet">
              {developer ? (
                <>
                  None of your current apps include scheduled automations. When you
                  deploy a PocketContext Flow workflow with scheduled jobs or
                  install a scheduled app, you can configure its schedule and
                  inspect every run here.
                </>
              ) : (
                <>
                  None of your current stock apps include scheduled automations.
                  Want cron-triggered workflows like n8n that wake on time and sleep
                  when idle? Run <strong>PocketContext Flow</strong> on your own
                  dedicated <strong>Drop Enterprise</strong> server (
                  <code>company.pocketcontext.com</code>).
                </>
              )}
            </p>
            <div className="backup-actions schedule-empty-actions">
              {developer ? (
                <a className="button primary" href={viewHashes["custom-new"]}>
                  Deploy a Flow workflow
                </a>
              ) : (
                <>
                  <a className="button primary" href={viewHashes.developer}>
                    {enterprise ? "Explore Flow & Builder" : "Explore Flow & Enterprise"}
                  </a>
                  {enterprise ? (
                    <a className="button secondary" href={ENTERPRISE_BUILDER_ROLE_HASH}>
                      Request Builder role
                    </a>
                  ) : (
                    <a
                      className="button secondary"
                      href={ENTERPRISE_TRIAL_URL}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      Request Enterprise trial
                    </a>
                  )}
                </>
              )}
              <a className="button secondary" href={viewHashes.catalog}>
                Browse catalog
              </a>
            </div>
          </div>
          <div className="schedule-how-grid" aria-label="How scheduled tasks work">
            <div className="schedule-how-item">
              <strong>Wake on time</strong>
              <p className="quiet">
                Drop wakes your app right when a task is due and puts it back to
                sleep when it finishes.
              </p>
            </div>
            <div className="schedule-how-item">
              <strong>Pay only while awake</strong>
              <p className="quiet">
                Sleeping apps use zero compute credits between scheduled runs.
              </p>
            </div>
            <div className="schedule-how-item">
              <strong>Built into apps</strong>
              <p className="quiet">
                Apps that declare scheduled tasks appear here automatically once
                installed.
              </p>
            </div>
          </div>
        </section>
      )}

      {data && apps.length > 0 && (
        <>
          <section className="panel backup-panel">
            <div className="backup-panel-head">
              <h2>
                Scheduled tasks{" "}
                {schedules.length > 0 && (
                  <span className="quiet">({schedules.length})</span>
                )}
              </h2>
            </div>

            {schedules.length === 0 ? (
              <p className="quiet">
                No scheduled tasks yet. Click <strong>+ New schedule</strong> to
                create one.
              </p>
            ) : (
              schedules.map((s) => {
                const last = s.last_status
                  ? friendlyOutcome(s.last_status, s.last_error)
                  : null;
                return (
                  <article className="backup-record" key={s.id}>
                    <div>
                      <div className="backup-record-title">
                        <strong>{s.name}</strong>
                        {appNames.get(s.app) && (
                          <span className="status-pill status-pill-muted">
                            {appNames.get(s.app)}
                          </span>
                        )}
                        {s.enabled ? (
                          <span className="status-pill status-pill-ok">
                            <span className="status-dot" aria-hidden="true" />
                            Active
                          </span>
                        ) : (
                          <span className="status-pill status-pill-warn">
                            Paused
                          </span>
                        )}
                      </div>
                      <p className="quiet">
                        {describeCron(s.cron_expr)} · {s.timezone} ·{" "}
                        {s.enabled
                          ? `Next run ${formatDate(s.next_at)}`
                          : "Paused"}
                      </p>
                      {last && (
                        <p className="quiet">
                          Last run: <strong>{last.label}</strong>
                          {s.last_run_at
                            ? ` · ${formatDate(s.last_run_at)}`
                            : ""}
                        </p>
                      )}
                    </div>
                    <div className="backup-actions">
                      <button
                        type="button"
                        className="secondary"
                        disabled={busy}
                        onClick={() => void runNow(s)}
                      >
                        Run now
                      </button>
                      <button
                        type="button"
                        className="secondary"
                        disabled={busy}
                        onClick={() => {
                          setEditing(s);
                          setDialogOpen(true);
                        }}
                      >
                        Edit
                      </button>
                      <button
                        type="button"
                        className="secondary"
                        disabled={busy}
                        onClick={() => void toggleSchedule(s)}
                      >
                        {s.enabled ? "Pause" : "Resume"}
                      </button>
                      <button
                        type="button"
                        className="secondary backup-delete"
                        disabled={busy}
                        onClick={() => void removeSchedule(s)}
                      >
                        Delete
                      </button>
                    </div>
                  </article>
                );
              })
            )}
          </section>

          {runs.length > 0 && (
            <section className="panel backup-panel">
              <div className="backup-panel-head">
                <h2>Recent activity</h2>
              </div>
              <div className="schedule-runs-wrap">
                <table className="schedule-runs-table">
                  <thead>
                    <tr>
                      <th>When</th>
                      <th>App</th>
                      <th>Task</th>
                      <th>How</th>
                      <th>Outcome</th>
                    </tr>
                  </thead>
                  <tbody>
                    {runs.slice(0, 25).map((r) => (
                      <tr key={r.id}>
                        <td>{formatDate(r.created)}</td>
                        <td>
                          <strong>{appNames.get(r.app) || r.app}</strong>
                        </td>
                        <td>{r.job}</td>
                        <td>{r.trigger === "manual" ? "Manual" : "Scheduled"}</td>
                        <td>
                          <OutcomePill state={r.state} error={r.error} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>
          )}
        </>
      )}

      {feedback && <p role="status">{feedback}</p>}
      {error && <p role="alert">{error}</p>}

      {dialogOpen && data && (
        <ScheduleDialog
          apps={apps}
          initialApp={filterApp || apps[0]?.id}
          editing={editing}
          prefill={prefill}
          close={() => {
            setDialogOpen(false);
            setEditing(null);
            setPrefill(null);
          }}
          onSaved={(notice) => {
            setFeedback(notice);
            setError("");
            setPrefill(null);
            void refresh();
          }}
        />
      )}
    </div>
  );
}

export function AppSchedulesPanel({ app }: { app: string }) {
  const { data, refresh } = useSchedules(app);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [error, setError] = useState("");

  if (!data?.eligible_apps?.some((a) => a.id === app)) return null;
  const schedules = data.schedules ?? [];
  const targetApp = data.eligible_apps.filter((a) => a.id === app);

  async function runNow(s: ScheduleRecord) {
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      await op("schedule.run", { schedule: s.id }, crypto.randomUUID());
      setFeedback(`Started ${s.name}.`);
      await refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="app-backup-setting">
      <div className="backup-panel-head">
        <h3>Schedules</h3>
        <a href={`#/schedules?app=${encodeURIComponent(app)}`}>
          Manage schedules
        </a>
      </div>
      {schedules.length === 0 ? (
        <p className="quiet">No scheduled tasks yet.</p>
      ) : (
        schedules.map((s) => (
          <div className="backup-record" key={s.id}>
            <div>
              <strong>{s.name}</strong>{" "}
              <span className="quiet">
                · {describeCron(s.cron_expr)} ({s.timezone}) ·{" "}
                {s.enabled ? "Active" : "Paused"}
              </span>
            </div>
            <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={() => void runNow(s)}
            >
              Run now
            </button>
          </div>
        ))
      )}
      <div className="backup-actions">
        <button
          type="button"
          className="secondary"
          onClick={() => setDialogOpen(true)}
        >
          + New schedule
        </button>
      </div>
      {feedback && <p role="status">{feedback}</p>}
      {error && <p role="alert">{error}</p>}
      {dialogOpen && (
        <ScheduleDialog
          apps={targetApp}
          initialApp={app}
          close={() => setDialogOpen(false)}
          onSaved={(notice) => {
            setFeedback(notice);
            setError("");
            void refresh();
          }}
        />
      )}
    </section>
  );
}
