import { useEffect, useMemo, useState } from "react";
import { dropApi, type App, type AppStatus, type EventEntry } from "./dropApi";
import {
  deploymentFailed,
  deploymentInProgress,
  RuntimeSpinner,
  type RuntimeTransition,
  type StreamConnection,
} from "./RuntimeState";

const CELL_COUNT = 12;
const CELLS = Array.from({ length: CELL_COUNT }, (_, i) => i);

export function progressCells(status?: AppStatus | null): {
  lit: number;
  active: number | null;
  tone: "deploying" | "live" | "failed";
} {
  if (!status) return { lit: 2, active: 2, tone: "deploying" };
  if (deploymentFailed(status)) return { lit: 9, active: null, tone: "failed" };
  if (status.restoring) return { lit: 9, active: 9, tone: "deploying" };
  switch (status.phase) {
    case "unplaced":
      return { lit: 2, active: 2, tone: "deploying" };
    case "pending":
      return { lit: 3, active: 3, tone: "deploying" };
    case "staging":
      return { lit: 6, active: 6, tone: "deploying" };
    case "deploying":
      return { lit: 7, active: 7, tone: "deploying" };
    case "starting":
      return { lit: 10, active: 10, tone: "deploying" };
    case "running":
    case "sleeping":
      return { lit: CELL_COUNT, active: null, tone: "live" };
    default:
      return { lit: 4, active: 4, tone: "deploying" };
  }
}

export function MiniCellBar({ status }: { status?: AppStatus | null }) {
  const { lit, tone } = progressCells(status);
  return (
    <span className={`mini-cell-bar tone-${tone}`} aria-hidden="true">
      {CELLS.map((cell) => (
        <span key={cell} className={cell < lit ? "is-lit" : undefined} />
      ))}
    </span>
  );
}

type StepKind = "done" | "running" | "failed";
type LogCategory = "deploy" | "phase";

type StepItem = {
  id: string;
  category: LogCategory;
  kind: StepKind;
  label: string;
  detail?: string;
};

type StreamLine = {
  key: string;
  ts: string;
  sortAt: number;
  src: string;
  cat: LogCategory;
  msg: string;
  ok?: boolean;
  err?: boolean;
};

function formatClock(ms: number): string {
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return "--:--:--";
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  const ss = String(d.getSeconds()).padStart(2, "0");
  return `${hh}:${mm}:${ss}`;
}

function parseTimestamp(value: string): number {
  if (!value) return Date.now();
  const parsed = Date.parse(value.includes("T") ? value : value.replace(" ", "T"));
  return Number.isNaN(parsed) ? Date.now() : parsed;
}

function describeEvent(ev: EventEntry): { src: string; cat: LogCategory; msg: string; ok?: boolean; err?: boolean } | null {
  const d = ev.detail ?? {};
  switch (ev.action) {
    case "app.create":
    case "catalog.install":
    case "developer.build_create":
      return { src: "[control]", cat: "deploy", msg: `Created app record (${ev.action})` };
    case "placement.set":
      return { src: "[node]", cat: "deploy", msg: "Placed app on compute node" };
    case "release.deploy":
    case "developer.deploy":
    case "app.upgrade":
    case "catalog.upgrade_app":
      return {
        src: "[release]",
        cat: "deploy",
        msg: typeof d.deployment_id === "string"
          ? `Triggered rollout ${d.deployment_id}`
          : "Triggered release rollout",
      };
    case "backup.restore":
    case "backup.import_apply":
      return {
        src: "[backup]",
        cat: "deploy",
        msg: "Queued backup restore",
      };
    case "app.phase": {
      const phase = typeof d.phase === "string" ? d.phase : "updated";
      const prev = typeof d.previous_phase === "string" ? `${d.previous_phase} → ` : "";
      const dep = typeof d.deployment_id === "string" && d.deployment_id ? ` (${d.deployment_id})` : "";
      const isOk = phase === "running" || phase === "sleeping";
      const isErr = ["failed", "unhealthy", "staging_failed", "secret_failed"].includes(phase);
      return {
        src: "[phase]",
        cat: "phase",
        msg: `Node reported ${prev}${phase}${dep}`,
        ok: isOk,
        err: isErr,
      };
    }
    default:
      return null;
  }
}

function phaseHeadline(status: AppStatus | null | undefined, settledSec: string | null): string {
  if (!status) return "Connecting to deployment status…";
  if (deploymentFailed(status)) {
    if (status.phase === "staging_failed") return "Release staging failed";
    if (status.phase === "secret_failed") return "Secret setup failed";
    return "Deployment needs attention";
  }
  if (status.restoring) return "Restoring backup…";
  switch (status.phase) {
    case "unplaced":
      return "Waiting for a node assignment…";
    case "pending":
      return "Waiting for the node to pick up the release…";
    case "staging":
      return "Staging the release binary on the node…";
    case "deploying":
      return "Rolling out the release to the node…";
    case "starting":
      return "The app is coming online…";
    case "running":
      return settledSec ? `Running in ${settledSec} — ready to open` : "App is running — ready to open";
    case "sleeping":
      return settledSec ? `Deployed in ${settledSec} — ready on request` : "App is ready on request";
    default:
      return status.message || "Checking deployment status…";
  }
}

function buildSteps(app: App, status?: AppStatus | null): StepItem[] {
  const phase = status?.phase ?? "pending";
  const failed = status ? deploymentFailed(status) : false;
  const live = phase === "running" || phase === "sleeping";
  const placed = Boolean(status?.placed || (status && phase !== "unplaced"));
  const depId = status?.deployment_id || app.deployment_id || "dep-1";
  const releaseTag = app.product
    ? `${app.product}${app.installed_version ? ` ${app.installed_version}` : ""}`
    : app.executable_name || depId;

  const steps: StepItem[] = [
    {
      id: "app",
      category: "deploy",
      kind: "done",
      label: `app ${app.slug}`,
      detail: releaseTag,
    },
  ];

  if (!status || phase === "unplaced") {
    steps.push({
      id: "placement",
      category: "deploy",
      kind: "running",
      label: phase === "unplaced" ? "Waiting for node placement…" : "Checking node placement…",
    });
    return steps;
  }

  steps.push({
    id: "placement",
    category: "deploy",
    kind: placed ? "done" : "running",
    label: placed ? `node placement` : "Placing app on a node…",
    detail: placed ? (status.node ? status.node : "assigned") : undefined,
  });

  if (phase === "staging_failed" || phase === "secret_failed") {
    steps.push({
      id: "deploy",
      category: "deploy",
      kind: "failed",
      label: `deployment ${depId}`,
      detail: phase === "staging_failed" ? "staging failed" : "secrets failed",
    });
    return steps;
  }

  if (phase === "pending" || phase === "staging" || phase === "deploying") {
    steps.push({
      id: "deploy",
      category: "deploy",
      kind: "running",
      label:
        phase === "staging"
          ? "Staging the release binary…"
          : phase === "pending"
            ? "Waiting for the node to start rollout…"
            : `Rolling out ${depId}…`,
    });
    return steps;
  }

  steps.push({
    id: "deploy",
    category: "deploy",
    kind: "done",
    label: `deployment ${depId}`,
    detail: "staged & applied",
  });

  if (phase === "starting") {
    steps.push({
      id: "online",
      category: "phase",
      kind: "running",
      label: "The app is coming online…",
    });
  } else if (failed) {
    steps.push({
      id: "online",
      category: "phase",
      kind: "failed",
      label: `health check`,
      detail: status.last_exit_code !== null ? `exit ${status.last_exit_code}` : phase,
    });
  } else if (status?.restoring) {
    steps.push({
      id: "online",
      category: "phase",
      kind: "running",
      label: "Restoring backup…",
      detail: "app locked until restore finishes",
    });
  } else if (live) {
    steps.push({
      id: "online",
      category: "phase",
      kind: "done",
      label: phase === "running" ? "serving traffic" : "ready on request",
      detail: app.hostname || "healthy",
    });
  }

  return steps;
}

export default function DeploymentProgress({
  app,
  status,
  stream,
  transitions,
  startedAt,
  onRefresh,
}: {
  app: App;
  status?: AppStatus | null;
  stream: StreamConnection;
  transitions: RuntimeTransition[];
  startedAt: number;
  onRefresh: () => void;
}) {
  const [detailsOpen, setDetailsOpen] = useState(true);
  const [logsOpen, setLogsOpen] = useState(true);
  const [filter, setFilter] = useState<"all" | LogCategory>("all");
  const [selectedStep, setSelectedStep] = useState<string | null>(null);
  const [events, setEvents] = useState<EventEntry[]>([]);
  const [copied, setCopied] = useState(false);

  const restoring = Boolean(status?.restoring);
  const deploying = !status || deploymentInProgress(status);
  const failed = Boolean(status && deploymentFailed(status));
  const live = Boolean(status && !restoring && (status.phase === "running" || status.phase === "sleeping"));

  const [elapsedMs, setElapsedMs] = useState(() => Math.max(0, Date.now() - startedAt));
  const [settledElapsedMs, setSettledElapsedMs] = useState<number | null>(null);

  useEffect(() => {
    if (!deploying) {
      setSettledElapsedMs((prev) => prev ?? Math.max(100, Date.now() - startedAt));
      return;
    }
    setSettledElapsedMs(null);
    setElapsedMs(Math.max(0, Date.now() - startedAt));
    const timer = window.setInterval(() => {
      setElapsedMs(Math.max(0, Date.now() - startedAt));
    }, 200);
    return () => window.clearInterval(timer);
  }, [deploying, startedAt]);

  useEffect(() => {
    let active = true;
    if (typeof dropApi.listEvents !== "function") return;
    dropApi
      .listEvents(app.id, 20)
      .then((res) => {
        if (active && Array.isArray(res?.events)) setEvents(res.events);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [app.id, status?.phase, status?.reported_deployment_id, transitions.length]);

  const cells = progressCells(status);
  const steps = buildSteps(app, status);
  const completedSteps = steps.filter((s) => s.kind === "done").length;
  const totalSteps = 4;
  const displayElapsed = `${((settledElapsedMs ?? elapsedMs) / 1000).toFixed(1)}s`;
  const headline = phaseHeadline(status, live && settledElapsedMs !== null ? displayElapsed : null);

  const lines = useMemo<StreamLine[]>(() => {
    const out: StreamLine[] = [];
    const seen = new Set<string>();

    // Server events (oldest first), scoped around recent deployment activity
    const cutoff = startedAt - 60_000;
    const recentEvents = [...events]
      .reverse()
      .filter((ev) => parseTimestamp(ev.created) >= cutoff);
    const sourceEvents = recentEvents.length > 0 ? recentEvents : [...events].slice(0, 6).reverse();

    for (const ev of sourceEvents) {
      const desc = describeEvent(ev);
      if (!desc) continue;
      const sortAt = parseTimestamp(ev.created);
      const dedup = `${desc.src}|${desc.msg}`;
      if (seen.has(dedup)) continue;
      seen.add(dedup);
      out.push({
        key: `ev-${ev.id}`,
        ts: formatClock(sortAt),
        sortAt,
        ...desc,
      });
    }

    for (const tr of transitions) {
      const msg = tr.message ? `${tr.phase} — ${tr.message}` : `Phase: ${tr.phase}`;
      const isOk = tr.phase === "running" || tr.phase === "sleeping";
      const isErr = ["failed", "unhealthy", "staging_failed", "secret_failed"].includes(tr.phase);
      const dedup = `[status]|${msg}`;
      if (seen.has(dedup)) continue;
      seen.add(dedup);
      out.push({
        key: `tr-${tr.key}`,
        ts: formatClock(tr.at),
        sortAt: tr.at,
        src: "[status]",
        cat: "phase",
        msg,
        ok: isOk,
        err: isErr,
      });
    }

    return out.sort((a, b) => a.sortAt - b.sortAt);
  }, [events, transitions, startedAt]);

  const filteredLines = filter === "all" ? lines : lines.filter((l) => l.cat === filter);

  const streamStatusLabel = failed
    ? "Failed"
    : stream === "live"
      ? "Live"
      : stream === "connecting"
        ? "Connecting"
        : "Auto-refresh";

  async function copyStream() {
    const text = filteredLines.map((l) => `${l.ts} ${l.src} ${l.msg}`).join("\n");
    try {
      await navigator.clipboard?.writeText(text);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      // Clipboard unavailable in restricted contexts
    }
  }

  return (
    <div
      className={`deploy-panel tone-${cells.tone}`}
      aria-label="Deployment progress"
    >
      <div className="deploy-panel-head">
        <div className="deploy-headline-row">
          <div className="deploy-headline" role="status" aria-live="polite">
            {deploying && <RuntimeSpinner />}
            {live && (
              <svg className="deploy-check-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M20 6 9 17l-5-5" />
              </svg>
            )}
            {failed && (
              <svg className="deploy-alert-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <circle cx="12" cy="12" r="10" />
                <path d="M12 8v4" />
                <path d="M12 16h.01" />
              </svg>
            )}
            <span>{headline}</span>
          </div>
          <div className="deploy-meta">
            <span>{completedSteps} / {totalSteps}</span>
            {!restoring && <span className="deploy-clock">{displayElapsed}</span>}
            {deploying && (
              <button type="button" className="deploy-ghost-btn" onClick={onRefresh}>
                Refresh
              </button>
            )}
            <button
              type="button"
              className="deploy-ghost-btn"
              aria-expanded={detailsOpen}
              onClick={() => setDetailsOpen((open) => !open)}
            >
              {detailsOpen ? "Hide details" : "Show details"}
            </button>
          </div>
        </div>

        <div
          className={`cell-bar tone-${cells.tone}`}
          role="progressbar"
          aria-label="Deployment progress"
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={Math.round((cells.lit / CELL_COUNT) * 100)}
        >
          {CELLS.map((cell) => (
            <span
              key={cell}
              className={[
                "cell-bar-seg",
                cell < cells.lit ? "is-lit" : "",
                cells.active === cell ? "is-active" : "",
              ]
                .filter(Boolean)
                .join(" ")}
            />
          ))}
        </div>
      </div>

      {detailsOpen && (
        <div className="deploy-body">
          <ol className="deploy-step-list">
            {steps.map((step) => (
              <li key={step.id}>
                <button
                  type="button"
                  className={`deploy-step-btn is-${step.kind}${selectedStep === step.id ? " is-selected" : ""}`}
                  onClick={() => {
                    if (selectedStep === step.id) {
                      setSelectedStep(null);
                      setFilter("all");
                    } else {
                      setSelectedStep(step.id);
                      setFilter(step.category);
                    }
                  }}
                >
                  <span className={`deploy-step-icon is-${step.kind}`} aria-hidden="true">
                    {step.kind === "done" ? (
                      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round">
                        <path d="M20 6 9 17l-5-5" />
                      </svg>
                    ) : step.kind === "running" ? (
                      <RuntimeSpinner />
                    ) : (
                      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round">
                        <circle cx="12" cy="12" r="10" />
                        <path d="M12 8v4" />
                        <path d="M12 16h.01" />
                      </svg>
                    )}
                  </span>
                  <span className="deploy-step-text">
                    <span className="deploy-step-primary">{step.label}</span>
                    {step.detail && <span className="deploy-step-detail"> · {step.detail}</span>}
                  </span>
                </button>
              </li>
            ))}
          </ol>

          {failed && status && (
            <div className="deploy-failure-banner" role="alert">
              <div className="deploy-failure-text">
                <strong>{status.message || "The app did not become healthy."}</strong>
                {(status.restart_count > 0 || status.last_exit_code !== null) && (
                  <span>
                    {" "}
                    ({status.restart_count > 0 ? `${status.restart_count} restarts` : ""}
                    {status.restart_count > 0 && status.last_exit_code !== null ? ", " : ""}
                    {status.last_exit_code !== null ? `last exit code ${status.last_exit_code}` : ""})
                  </span>
                )}
              </div>
              <button type="button" className="secondary" onClick={onRefresh}>
                Check again
              </button>
            </div>
          )}

          <div className="deploy-log-box">
            <div className="deploy-log-header">
              <div className="deploy-log-title-group">
                <span className="deploy-log-title">Startup stream</span>
                <span
                  className={`stream-status ${
                    failed ? "is-failed" : stream === "live" ? "is-live" : ""
                  }`}
                >
                  <span className="live-dot" aria-hidden="true">
                    {!failed && stream === "live" && <span className="live-dot-halo" />}
                    <span className="live-dot-core" />
                  </span>
                  <span>{streamStatusLabel}</span>
                </span>
              </div>
              <div className="deploy-log-controls">
                {(["all", "deploy", "phase"] as const).map((tab) => (
                  <button
                    key={tab}
                    type="button"
                    className={`log-filter-btn${filter === tab ? " is-active" : ""}`}
                    onClick={() => {
                      setFilter(tab);
                      setSelectedStep(null);
                    }}
                  >
                    {tab === "all" ? "All" : tab === "deploy" ? "Rollout" : "Status"}
                  </button>
                ))}
                {filteredLines.length > 0 && (
                  <button type="button" className="deploy-ghost-btn" onClick={() => void copyStream()}>
                    {copied ? "Copied" : "Copy"}
                  </button>
                )}
                <button
                  type="button"
                  className="deploy-ghost-btn"
                  onClick={() => setLogsOpen((open) => !open)}
                >
                  {logsOpen ? "Hide" : "Show"}
                </button>
              </div>
            </div>
            {logsOpen && (
              <div className="deploy-log-lines">
                {filteredLines.length === 0 ? (
                  <div className="deploy-log-line">
                    <span className="log-ts">--:--:--</span>
                    <span className="log-src">[stream]</span>
                    <span className="log-msg">Waiting for deployment events…</span>
                  </div>
                ) : (
                  filteredLines.map((line) => (
                    <div
                      key={line.key}
                      className={`deploy-log-line${line.ok ? " is-ok" : ""}${line.err ? " is-err" : ""}`}
                    >
                      <span className="log-ts">{line.ts}</span>
                      <span className="log-src">{line.src}</span>
                      <span className="log-msg">{line.msg}</span>
                    </div>
                  ))
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
