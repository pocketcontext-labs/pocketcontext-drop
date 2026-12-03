import { useCallback, useEffect, useRef, useState } from "react";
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

const CRON_PRESETS = [
  { label: "Hourly", expr: "0 * * * *" },
  { label: "Every 6 hours", expr: "0 */6 * * *" },
  { label: "Daily at 03:00", expr: "0 3 * * *" },
  { label: "Weekly (Monday 09:00)", expr: "0 9 * * 1" },
];

const formatDate = (seconds?: number) =>
  seconds ? new Date(seconds * 1000).toLocaleString() : "—";

const errText = (error: unknown) =>
  error instanceof Error ? error.message : "The request failed. Please retry.";

export function AppSchedulesPanel({ app }: { app: string }) {
  const [data, setData] = useState<ScheduleList | null>(null);
  const [error, setError] = useState("");
  const [feedback, setFeedback] = useState("");
  const [busy, setBusy] = useState(false);
  const [name, setName] = useState("");
  const [job, setJob] = useState("");
  const [cronExpr, setCronExpr] = useState("0 * * * *");
  const [timezone, setTimezone] = useState("UTC");
  const [paramsText, setParamsText] = useState("{}");
  const [timeoutSec, setTimeoutSec] = useState(60);
  const seq = useRef(0);

  const refresh = useCallback(async () => {
    const id = ++seq.current;
    try {
      const res = await op<ScheduleList>("schedule.list", { app });
      if (id === seq.current) {
        setData(res);
        setError("");
      }
    } catch (e) {
      if (id === seq.current) setError(errText(e));
    }
  }, [app]);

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

  if (!data?.eligible_apps?.some((a) => a.id === app)) return null;

  async function createSchedule(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      let parsed: Record<string, unknown> = {};
      if (paramsText.trim()) {
        const raw = JSON.parse(paramsText);
        if (!raw || typeof raw !== "object" || Array.isArray(raw))
          throw new Error("Parameters must be a JSON object.");
        parsed = raw as Record<string, unknown>;
      }
      await op("schedule.create", {
        app,
        name: name.trim(),
        job: job.trim() || name.trim(),
        cron_expr: cronExpr.trim(),
        timezone: timezone.trim() || "UTC",
        params: parsed,
        timeout_sec: timeoutSec,
      });
      setName("");
      setJob("");
      setParamsText("{}");
      setFeedback("Schedule created.");
      await refresh();
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(false);
    }
  }

  async function toggleSchedule(s: ScheduleRecord) {
    setBusy(true);
    setError("");
    setFeedback("");
    try {
      await op("schedule.update", { schedule: s.id, enabled: !s.enabled });
      setFeedback(s.enabled ? "Schedule paused." : "Schedule resumed.");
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

  const schedules = data.schedules ?? [];
  const runs = data.runs ?? [];
  const presetValue = CRON_PRESETS.some((p) => p.expr === cronExpr.trim())
    ? cronExpr.trim()
    : "custom";

  return (
    <section className="app-backup-setting">
      <h3>Scheduled webhooks</h3>
      <p className="quiet">
        Wake this app on a cron schedule and send a signed JSON webhook to{" "}
        <code>/control/cron</code>.
      </p>
      {schedules.length === 0 ? (
        <p className="quiet">No scheduled webhooks configured.</p>
      ) : (
        schedules.map((s) => (
          <article className="backup-record" key={s.id}>
            <div>
              <strong>{s.name}</strong>{" "}
              <span className="quiet">
                ({s.job}) · {s.cron_expr} · {s.timezone} ·{" "}
                {s.enabled ? "active" : "paused"}
              </span>
              <p className="quiet">
                Next run · {s.enabled ? formatDate(s.next_at) : "Paused"}
                {s.last_status ? ` · Last · ${s.last_status}` : ""}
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

      <form
        className="backup-schedule-form"
        onSubmit={(e) => void createSchedule(e)}
      >
        <label>
          Schedule name
          <input
            value={name}
            disabled={busy}
            onChange={(e) => setName(e.target.value)}
            placeholder="nightly-digest"
            required
          />
        </label>
        <label>
          Job name
          <input
            value={job}
            disabled={busy}
            onChange={(e) => setJob(e.target.value)}
            placeholder="Defaults to schedule name"
          />
        </label>
        <label>
          Preset
          <select
            value={presetValue}
            disabled={busy}
            onChange={(e) => {
              if (e.target.value !== "custom") setCronExpr(e.target.value);
            }}
          >
            {CRON_PRESETS.map((p) => (
              <option key={p.expr} value={p.expr}>
                {p.label}
              </option>
            ))}
            <option value="custom">Custom cron</option>
          </select>
        </label>
        <label>
          Cron expression
          <input
            value={cronExpr}
            disabled={busy}
            onChange={(e) => setCronExpr(e.target.value)}
            required
          />
        </label>
        <label>
          Timezone
          <input
            value={timezone}
            disabled={busy}
            onChange={(e) => setTimezone(e.target.value)}
            required
          />
        </label>
        <label>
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
        <label>
          Parameters (JSON object)
          <textarea
            rows={2}
            value={paramsText}
            disabled={busy}
            onChange={(e) => setParamsText(e.target.value)}
          />
        </label>
        <button type="submit" className="secondary" disabled={busy || !name.trim()}>
          Add schedule
        </button>
      </form>

      {runs.length > 0 && (
        <div className="schedule-runs">
          <h4>Recent runs</h4>
          {runs.slice(0, 10).map((r) => (
            <p className="quiet" key={r.id}>
              {r.job} ({r.trigger}) · {r.state}
              {r.status_code ? ` · HTTP ${r.status_code}` : ""}
              {r.duration_ms ? ` · ${r.duration_ms} ms` : ""}
              {r.error ? ` · ${r.error}` : ""} · {formatDate(r.created)}
            </p>
          ))}
        </div>
      )}

      {feedback && <p role="status">{feedback}</p>}
      {error && <p role="alert">{error}</p>}
    </section>
  );
}
