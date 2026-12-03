import { useCallback, useEffect, useRef, useState } from "react";
import { CronSchedulePicker } from "./CronSchedulePicker";
import { describeCron, localTimezone, previewCron } from "./cron";
import { closeOnBackdropClick } from "./dialog";
import { op } from "./dropApi";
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
    const timer = window.setInterval(() => void refresh(), 3000);
    return () => window.clearInterval(timer);
  }, [pending, refresh]);

  return { data, error, refresh };
}

function ScheduleDialog({
  apps,
  initialApp,
  editing,
  close,
  onSaved,
}: {
  apps: EligibleApp[];
  initialApp?: string;
  editing?: ScheduleRecord | null;
  close: () => void;
  onSaved: (notice: string) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [appId, setAppId] = useState(
    editing?.app || initialApp || apps[0]?.id || "",
  );
  const [name, setName] = useState(editing?.name || "");
  const [job, setJob] = useState(editing?.job || "");
  const [cronExpr, setCronExpr] = useState(editing?.cron_expr || "0 3 * * *");
  const [timezone, setTimezone] = useState(
    editing?.timezone || localTimezone(),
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
  const paramBytes = new TextEncoder().encode(paramsText).length;
  const selectedApp = apps.find((a) => a.id === appId);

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
          throw new Error("Parameters must be a JSON object.");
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
      <div className="backup-panel-head">
        <div>
          <h2 id="schedule-dialog-title">
            {editing ? `Edit ${editing.name}` : "New scheduled webhook"}
          </h2>
          <p className="quiet">
            Wakes the app via vsock and sends <code>POST /control/cron</code>
          </p>
        </div>
        {selectedApp && (
          <span className="status-pill status-pill-muted">
            {selectedApp.name}
          </span>
        )}
      </div>

      <form
        className="backup-restore-form"
        style={{ marginTop: "1rem" }}
        onSubmit={(e) => void submit(e)}
      >
        {!editing && apps.length > 1 && (
          <label className="cron-field">
            App
            <select
              value={appId}
              disabled={busy}
              onChange={(e) => setAppId(e.target.value)}
            >
              {apps.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name} · {a.slug}
                </option>
              ))}
            </select>
          </label>
        )}

        <div className="cron-grid">
          <label className="cron-field">
            Schedule name
            <input
              value={name}
              disabled={busy || Boolean(editing)}
              onChange={(e) => setName(e.target.value)}
              placeholder="nightly-digest"
              required
            />
          </label>
          <label className="cron-field">
            Job name
            <input
              value={job}
              disabled={busy}
              onChange={(e) => setJob(e.target.value)}
              placeholder="Defaults to schedule name"
            />
          </label>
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

        <div className="cron-grid">
          <label className="cron-field">
            Parameters (JSON object · {paramBytes} B / 4 KiB)
            <textarea
              rows={2}
              value={paramsText}
              disabled={busy}
              onChange={(e) => setParamsText(e.target.value)}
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
            <span className="cron-hint">1–300 s max</span>
          </label>
        </div>

        {error && <p role="alert">{error}</p>}

        <div className="backup-footer-bar">
          <span className="quiet">
            Billed only while awake during the webhook call.
          </span>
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

function RunStatusPill({ run }: { run: CronRun }) {
  if (run.state === "pending") {
    return (
      <span className="status-pill status-pill-warn">
        <span className="status-dot" aria-hidden="true" />
        Running…
      </span>
    );
  }
  if (run.state === "complete") {
    return (
      <span className="status-pill status-pill-ok">
        {run.status_code ? `${run.status_code} OK` : "OK"}
      </span>
    );
  }
  return (
    <span className="status-pill status-pill-err">
      {run.status_code ? `${run.status_code}` : "Failed"}
      {run.error ? ` · ${run.error}` : ""}
    </span>
  );
}

export default function Schedules({ initialApp = "" }: { initialApp?: string }) {
  const [filterApp, setFilterApp] = useState(initialApp);
  const { data, error: loadError, refresh } = useSchedules();
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [error, setError] = useState("");
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<ScheduleRecord | null>(null);

  const apps = data?.eligible_apps ?? [];
  const appNames = new Map(apps.map((a) => [a.id, a.name]));
  const allSchedules = data?.schedules ?? [];
  const allRuns = data?.runs ?? [];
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
      setFeedback(`Run queued for ${s.name}.`);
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
          <h1>Schedules</h1>
          <p className="quiet">
            Wake apps on a cron schedule and deliver signed JSON webhooks to{" "}
            <code>/control/cron</code>
          </p>
        </div>
        {data && (
          <div className="backups-header-controls">
            {apps.length > 0 && (
              <select
                aria-label="Filter by app"
                value={filterApp}
                onChange={(e) => setFilterApp(e.target.value)}
              >
                <option value="">All eligible apps ({apps.length})</option>
                {apps.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name} · {a.slug}
                  </option>
                ))}
              </select>
            )}
            <button
              type="button"
              className="primary"
              disabled={busy || apps.length === 0}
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

      {loadError && (
        <p role="alert">
          {loadError}{" "}
          <button className="secondary" onClick={() => void refresh()}>
            Retry
          </button>
        </p>
      )}
      {!data && !loadError && <p role="status">Loading schedules…</p>}

      {data && (
        <>
          <section className="panel backup-panel">
            <div className="backup-panel-head">
              <h2>
                Configured webhooks{" "}
                {schedules.length > 0 && (
                  <span className="quiet">({schedules.length})</span>
                )}
              </h2>
              <span className="quiet">
                Minimum interval: 15 min (funded) · Apps sleep between runs
              </span>
            </div>

            {apps.length === 0 ? (
              <p className="quiet">
                No active apps declare <code>cron_webhook_v1</code> yet. Add{" "}
                <code>&quot;cron_webhook_v1&quot;</code> and a{" "}
                <code>hook_port</code> to your app&apos;s{" "}
                <code>--drop-manifest</code> to enable scheduled webhooks.
              </p>
            ) : schedules.length === 0 ? (
              <p className="quiet">
                No scheduled webhooks configured yet. Click{" "}
                <strong>+ New schedule</strong> to add one.
              </p>
            ) : (
              schedules.map((s) => (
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
                      {describeCron(s.cron_expr)} ·{" "}
                      <code className="cron-expr-badge">{s.cron_expr}</code> ·{" "}
                      {s.timezone} · Job <code>{s.job}</code>
                      {s.params && Object.keys(s.params).length > 0 && (
                        <>
                          {" "}
                          · Params <code>{JSON.stringify(s.params)}</code>
                        </>
                      )}
                    </p>
                    <p className="quiet">
                      Next run: {s.enabled ? formatDate(s.next_at) : "Paused"}
                      {s.last_status ? ` · Last: ${s.last_status}` : ""}
                      {s.last_error ? ` (${s.last_error})` : ""}
                    </p>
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
              ))
            )}
          </section>

          {runs.length > 0 && (
            <section className="panel backup-panel">
              <div className="backup-panel-head">
                <h2>Recent runs</h2>
                <span className="quiet">Latest {Math.min(runs.length, 25)}</span>
              </div>
              <div className="schedule-runs-wrap">
                <table className="schedule-runs-table">
                  <thead>
                    <tr>
                      <th>Time</th>
                      <th>App</th>
                      <th>Job</th>
                      <th>Trigger</th>
                      <th>Result</th>
                      <th>Duration</th>
                    </tr>
                  </thead>
                  <tbody>
                    {runs.slice(0, 25).map((r) => (
                      <tr key={r.id}>
                        <td>{formatDate(r.created)}</td>
                        <td>
                          <strong>{appNames.get(r.app) || r.app}</strong>
                        </td>
                        <td>
                          <code>{r.job}</code>
                        </td>
                        <td>
                          <span className="status-pill status-pill-muted">
                            {r.trigger}
                          </span>
                        </td>
                        <td>
                          <RunStatusPill run={r} />
                        </td>
                        <td>
                          <code>
                            {r.duration_ms !== undefined
                              ? `${r.duration_ms} ms`
                              : "—"}
                          </code>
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
          close={() => {
            setDialogOpen(false);
            setEditing(null);
          }}
          onSaved={(notice) => {
            setFeedback(notice);
            setError("");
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
      setFeedback(`Run queued for ${s.name}.`);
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
        <h3>Scheduled webhooks</h3>
        <a href={`#/schedules?app=${encodeURIComponent(app)}`}>
          Manage schedules
        </a>
      </div>
      {schedules.length === 0 ? (
        <p className="quiet">No scheduled webhooks configured.</p>
      ) : (
        schedules.map((s) => (
          <div className="backup-record" key={s.id}>
            <div>
              <strong>{s.name}</strong>{" "}
              <span className="quiet">
                · {describeCron(s.cron_expr)} ({s.timezone}) ·{" "}
                {s.enabled ? "active" : "paused"}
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
