import {
  AlertTriangle,
  ArrowRightLeft,
  KeyRound,
  ShieldAlert,
  X,
} from "lucide-react";
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";
import { api } from "./api";
import { formatDate } from "./Apps";
import CopyButton from "./CopyButton";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { useLiveRefresh } from "./liveRefresh";
import MemoryHistory from "./MemoryHistory";
import {
  dropApi,
  op,
  type App,
  type ControlPlaneStatus,
  type DropNode,
  type NodeEvacuateResult,
  type NodeSecret,
  type NodeState,
} from "./dropApi";
import { message } from "./errors";

const stateNames: Record<NodeState, string> = {
  active: "Active",
  draining: "Draining",
  disabled: "Disabled",
};

const evacuateActionLabels: Record<string, string> = {
  would_move: "Will move",
  moving: "Fenced move started",
  moved: "Moved",
  would_reassign: "Will reassign",
  reassigned: "Reassigned",
  would_clear_archived: "Will clear archived",
  cleared_archived: "Cleared archived",
  skipped: "Skipped",
};

const evacuateReasonLabels: Record<string, string> = {
  archived: "Archived app",
  move_in_progress: "Move already in progress",
  resize_in_progress: "Local disk resize in progress",
  restore_in_progress: "Backup restore in progress",
  no_capacity: "No eligible target capacity",
  custom_ingress_unsupported: "Target lacks custom public ingress",
  cpu_quota_unsupported: "Target lacks fractional CPU quota",
  target_unavailable: "Target node unavailable",
  admin_app: "Admin-owned app",
};

function num(v: unknown): number | null {
  return typeof v === "number" && Number.isFinite(v) ? v : null;
}

function formatGiB(bytes: number): string {
  const gib = bytes / 1024 ** 3;
  return gib >= 100
    ? `${Math.round(gib).toLocaleString()} GiB`
    : `${gib.toFixed(1)} GiB`;
}

function formatBytesCompact(bytes: number): string {
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(1)} GiB`;
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KiB`;
  return `${bytes} B`;
}

function formatUptime(seconds: number): string {
  if (seconds < 60) return `${seconds}s`;
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const mins = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function formatMemGiB(mib: number): string {
  if (mib >= 1024) {
    const gib = mib / 1024;
    return gib >= 100 ? `${Math.round(gib).toLocaleString()} GiB` : `${gib.toFixed(1)} GiB`;
  }
  return `${mib.toLocaleString()} MiB`;
}

function usagePercent(free: number | null, total: number | null): number | null {
  if (free === null || total === null || total <= 0) return null;
  const used = Math.max(0, total - free);
  return Math.min(100, Math.round((used / total) * 100));
}

function barTone(pct: number | null): string {
  if (pct === null) return "";
  if (pct >= 90) return " danger";
  if (pct >= 75) return " warn";
  return "";
}

/** A node's agent password, shown once after create or rotate. */
function SecretNotice({
  secret,
  onDismiss,
}: {
  secret: NodeSecret;
  onDismiss: () => void;
}) {
  return (
    <div role="status" className="node-secret-banner">
      <div className="node-secret-head">
        <div className="node-secret-title">
          <KeyRound size={16} aria-hidden="true" />
          <strong>Agent password for {secret.identity}</strong>
          <span className="node-pill subtle">Shown once</span>
        </div>
        <button
          type="button"
          className="node-icon-btn"
          aria-label="Dismiss password notice"
          onClick={onDismiss}
        >
          <X size={16} aria-hidden="true" />
        </button>
      </div>
      <p className="quiet">
        Give this credential to the node agent as its <code>node-secret</code>.
      </p>
      <div className="row">
        <code className="endpoint">{secret.password}</code>
        <CopyButton text={secret.password} />
      </div>
    </div>
  );
}

function ControlPlaneCard({ status }: { status: ControlPlaneStatus }) {
  const healthy = status.status === "healthy";
  const ramPct = status.host_memory
    ? usagePercent(status.host_memory.available_bytes, status.host_memory.total_bytes)
    : null;
  const diskPct = status.disk
    ? usagePercent(status.disk.available_bytes, status.disk.total_bytes)
    : null;

  const replicaLabel = status.replica.last_error
    ? "Replica error"
    : status.replica.enabled
      ? "Litestream barrier"
      : "No replica barrier";

  const activeIntegrations = [
    status.subsystems.smtp_configured && "SMTP",
    status.subsystems.dns_configured && "DNS",
    status.subsystems.polar_configured && "Polar",
    status.subsystems.usage_configured && "Usage",
  ].filter(Boolean) as string[];

  return (
    <section
      className="overdraft-config cp-band"
      aria-label="Control plane health"
    >
      <div className="node-card-header">
        <div className="node-card-top">
          <div className="node-card-title-row">
            <strong>Control plane</strong>
            <Help topic="control-plane" />
            <span className={`directory-state ${healthy ? "active" : "warn"}`}>
              {healthy ? "Healthy" : "Degraded"}
            </span>
            <span className="quiet">{status.version}</span>
            <span className={status.replica.last_error ? "cp-text-danger" : "quiet"}>
              {replicaLabel}
            </span>
          </div>

          <div className="cp-badges">
            {status.subsystems.open_platform_incidents > 0 && (
              <a
                href="#/admin/incidents"
                className="node-pill danger cp-incident-link"
              >
                {status.subsystems.open_platform_incidents} open{" "}
                {status.subsystems.open_platform_incidents === 1
                  ? "incident"
                  : "incidents"}
              </a>
            )}
            {status.subsystems.pending_cleanup_jobs > 0 && (
              <span className="node-pill warn">
                {status.subsystems.pending_cleanup_jobs} cleanup pending
              </span>
            )}
            <span className="quiet cp-inline-stat">
              {status.realtime.sse_clients} SSE
              {status.realtime.wake_subscribers > 0
                ? ` · ${status.realtime.wake_subscribers} wake`
                : ""}
              {status.subsystems.web_push_subscriptions > 0
                ? ` · ${status.subsystems.web_push_subscriptions} push`
                : ""}
            </span>
          </div>
        </div>

        <div className="node-card-meta">
          {status.domain && <span>{status.domain}</span>}
          {!status.domain && status.hostname && <span>{status.hostname}</span>}
          <span>up {formatUptime(status.uptime_seconds)}</span>
          {status.boot_id && (
            <span title={`Control-plane kernel boot ID: ${status.boot_id}`}>
              boot {status.boot_id.slice(0, 8)}
            </span>
          )}
          {typeof status.load_avg_1 === "number" && (
            <span>load {status.load_avg_1.toFixed(2)}</span>
          )}
          <span>{status.num_cpu} vCPUs</span>
          <span>{status.goroutines} goroutines</span>
          {activeIntegrations.length > 0 && (
            <span>{activeIntegrations.join(" · ")}</span>
          )}
        </div>
      </div>

      <div className="node-metrics-grid">
        <div className="node-metric cp-metric">
          <div className="node-metric-head">
            <span className="node-metric-label">Host RAM</span>
            {ramPct !== null && (
              <span className="node-metric-pct">{ramPct}% used</span>
            )}
          </div>
          <div className="node-metric-value">
            {status.host_memory
              ? `${formatGiB(status.host_memory.available_bytes)} / ${formatGiB(status.host_memory.total_bytes)} free`
              : `Heap ${formatBytesCompact(status.heap_alloc_bytes)}`}
          </div>
          {ramPct !== null && (
            <div className="node-meter" aria-hidden="true">
              <div
                className={`node-meter-fill${barTone(ramPct)}`}
                style={{ width: `${ramPct}%` }}
              />
            </div>
          )}
          <span className="node-metric-foot">
            {status.process_rss_bytes
              ? `RSS ${formatBytesCompact(status.process_rss_bytes)} · heap ${formatBytesCompact(status.heap_alloc_bytes)}`
              : `heap ${formatBytesCompact(status.heap_alloc_bytes)}`}
          </span>
        </div>

        <div className="node-metric cp-metric">
          <div className="node-metric-head">
            <span className="node-metric-label">Host disk</span>
            {diskPct !== null && (
              <span className="node-metric-pct">{diskPct}% used</span>
            )}
          </div>
          <div className="node-metric-value">
            {status.disk
              ? `${formatGiB(status.disk.available_bytes)} / ${formatGiB(status.disk.total_bytes)} free`
              : "—"}
          </div>
          {diskPct !== null && (
            <div className="node-meter" aria-hidden="true">
              <div
                className={`node-meter-fill${barTone(diskPct)}`}
                style={{ width: `${diskPct}%` }}
              />
            </div>
          )}
          <span className="node-metric-foot">control-plane data volume</span>
        </div>

        <div className="node-metric cp-metric">
          <div className="node-metric-head">
            <span className="node-metric-label">SQLite &amp; replica</span>
            <span className="node-metric-pct">
              {status.replica.enabled
                ? status.replica.last_sync_at
                  ? `${status.replica.last_sync_ms ?? 0} ms`
                  : "ready"
                : "local"}
            </span>
          </div>
          <div className="node-metric-value">
            {formatBytesCompact(status.database.main_bytes)} DB ·{" "}
            {formatBytesCompact(status.database.wal_bytes)} WAL
          </div>
          <span
            className={
              status.replica.last_error
                ? "node-metric-foot cp-foot-error"
                : "node-metric-foot"
            }
          >
            {status.replica.last_error
              ? `sync error: ${status.replica.last_error}`
              : status.replica.enabled
                ? status.replica.last_sync_at
                  ? `synced ${formatDate(status.replica.last_sync_at)} (${status.replica.sync_count})`
                  : "waiting for first barrier sync"
                : "Litestream durability socket not set"}
          </span>
        </div>
      </div>
    </section>
  );
}

function FleetSummary({ nodes }: { nodes: DropNode[] }) {
  const totalNodes = nodes.length;
  const onlineNodes = nodes.filter((n) => n.online).length;
  const activeOnline = nodes.filter((n) => n.online && n.state === "active").length;
  const totalApps = nodes.reduce((sum, n) => sum + n.apps, 0);

  let freeMem = 0;
  let totalMem = 0;
  let hasMem = false;
  let freeDisk = 0;
  let totalDisk = 0;
  let hasDisk = false;
  let totalVcpu = 0;

  for (const n of nodes) {
    const a = n.allocatable ?? {};
    const c = n.capacity ?? {};
    const fm = num(a.memoryMib);
    const tm = num(c.memoryMib);
    if (tm !== null && tm > 0) {
      hasMem = true;
      totalMem += tm;
      freeMem += fm ?? tm;
    }
    const fd = num(a.cacheBytes);
    const td = num(c.cacheBytes);
    if (td !== null && td > 0) {
      hasDisk = true;
      totalDisk += td;
      freeDisk += fd !== null && fd > 0 ? fd : td;
    }
    const cpu = num(c.vcpuCount) ?? num(a.vcpuCount);
    if (cpu !== null && cpu > 0) totalVcpu += cpu;
  }

  const memPct = hasMem ? usagePercent(freeMem, totalMem) : null;
  const diskPct = hasDisk ? usagePercent(freeDisk, totalDisk) : null;

  return (
    <div className="credit-fleet-grid" role="group" aria-label="Fleet summary">
      <div className="credit-fleet-card node-kpi-card">
        <span className="credit-stat-label">Nodes online</span>
        <strong>
          {onlineNodes} / {totalNodes}
        </strong>
        <span className="credit-stat-sub">
          {activeOnline} active{totalVcpu > 0 ? ` · ${totalVcpu} host vCPUs` : ""}
        </span>
      </div>

      <div className="credit-fleet-card node-kpi-card">
        <span className="credit-stat-label">Placed apps</span>
        <strong>{totalApps}</strong>
        <span className="credit-stat-sub">
          Across {nodes.filter((n) => n.apps > 0).length} of {totalNodes}{" "}
          {totalNodes === 1 ? "node" : "nodes"}
        </span>
      </div>

      <div className="credit-fleet-card node-kpi-card">
        <div className="fleet-kpi-head">
          <span className="credit-stat-label">Fleet RAM free</span>
          {memPct !== null && (
            <span className="credit-stat-sub">{memPct}% used</span>
          )}
        </div>
        <strong>{hasMem ? formatMemGiB(freeMem) : "—"}</strong>
        <span className="credit-stat-sub">
          {hasMem ? `of ${formatMemGiB(totalMem)}` : "Waiting for reports"}
        </span>
        {memPct !== null && (
          <div className="node-meter" aria-hidden="true">
            <div
              className={`node-meter-fill${barTone(memPct)}`}
              style={{ width: `${memPct}%` }}
            />
          </div>
        )}
      </div>

      <div className="credit-fleet-card node-kpi-card">
        <div className="fleet-kpi-head">
          <span className="credit-stat-label">Fleet disk free</span>
          {diskPct !== null && (
            <span className="credit-stat-sub">{diskPct}% used</span>
          )}
        </div>
        <strong>{hasDisk ? formatGiB(freeDisk) : "—"}</strong>
        <span className="credit-stat-sub">
          {hasDisk ? `of ${formatGiB(totalDisk)}` : "Waiting for reports"}
        </span>
        {diskPct !== null && (
          <div className="node-meter" aria-hidden="true">
            <div
              className={`node-meter-fill${barTone(diskPct)}`}
              style={{ width: `${diskPct}%` }}
            />
          </div>
        )}
      </div>
    </div>
  );
}

function EvacuateModal({
  node,
  nodes,
  onClose,
  onCompleted,
}: {
  node: DropNode;
  nodes: DropNode[];
  onClose: () => void;
  onCompleted: () => void;
}) {
  const isMaintenance =
    (node.state === "active" || node.state === "draining") && node.online;
  const isEmergency = node.state === "disabled" && !node.online;
  const eligibleTargets = nodes.filter(
    (n) => n.id !== node.id && n.state === "active" && n.online,
  );

  const [targetNode, setTargetNode] = useState("");
  const [preview, setPreview] = useState<NodeEvacuateResult | null>(null);
  const [executed, setExecuted] = useState<NodeEvacuateResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [confirmFenced, setConfirmFenced] = useState(false);
  const [confirmName, setConfirmName] = useState("");

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !busy) onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [busy, onClose]);

  useEffect(() => {
    if (!isMaintenance && !isEmergency) return;
    let active = true;
    setLoading(true);
    setError("");
    setPreview(null);
    const req = isEmergency
      ? {
          node: node.id,
          ...(targetNode ? { target_node: targetNode } : {}),
          dry_run: true,
          emergency: true,
          confirm_node: node.name,
          confirm_fenced: true,
        }
      : {
          node: node.id,
          ...(targetNode ? { target_node: targetNode } : {}),
          dry_run: true,
        };
    void dropApi
      .evacuateNode(req)
      .then((res) => {
        if (active) setPreview(res);
      })
      .catch((e) => {
        if (active) setError(message(e));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [isEmergency, isMaintenance, node.id, node.name, targetNode]);

  const runEvacuate = async () => {
    setBusy(true);
    setError("");
    try {
      const res = await dropApi.evacuateNode(
        isEmergency
          ? {
              node: node.id,
              ...(targetNode ? { target_node: targetNode } : {}),
              emergency: true,
              confirm_node: confirmName.trim(),
              confirm_fenced: confirmFenced,
            }
          : {
              node: node.id,
              ...(targetNode ? { target_node: targetNode } : {}),
            },
      );
      setExecuted(res);
      onCompleted();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const activeResult = executed ?? preview;
  const canExecute =
    !busy &&
    !loading &&
    !executed &&
    (isMaintenance ||
      (isEmergency && confirmFenced && confirmName.trim() === node.name));

  const actionTone = (action: string) => {
    if (action === "skipped") return "warn";
    if (action === "would_clear_archived" || action === "cleared_archived") return "subtle";
    return "ok";
  };

  return (
    <div
      className="evacuate-modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-labelledby="evacuate-modal-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) onClose();
      }}
    >
      <div className="evacuate-modal">
        <div className="evacuate-modal-head">
          <div>
            <div className="evacuate-title-row">
              <h3 id="evacuate-modal-title">Evacuate {node.name}</h3>
              <Help topic="node-evacuate" />
              {isMaintenance && (
                <span className="node-pill ok">Live Maintenance</span>
              )}
              {isEmergency && (
                <span className="node-pill danger">Emergency Dead Node</span>
              )}
            </div>
            <p className="quiet">
              {isMaintenance
                ? "Drains this node and starts two-phase fenced moves for placed apps."
                : isEmergency
                  ? "Reassigns apps off a disabled, offline, fenced dead node."
                  : "This node is not ready for evacuation yet."}
            </p>
          </div>
          <button
            type="button"
            className="node-icon-btn"
            aria-label="Close"
            disabled={busy}
            onClick={onClose}
          >
            <X size={18} aria-hidden="true" />
          </button>
        </div>

        <div className="evacuate-modal-body">
          {!isMaintenance && !isEmergency && (
            <div className="evacuate-warning" role="status">
              <div className="evacuate-warning-head">
                <AlertTriangle size={16} aria-hidden="true" />
                <strong>Action required first</strong>
              </div>
              {node.state === "disabled" && node.online ? (
                <p>
                  <strong>{node.name}</strong> is disabled but still online.
                  Confirm the host is powered off or fenced from S3, then wait
                  for it to go offline (up to 90 seconds) to run Emergency
                  Evacuate.
                </p>
              ) : (
                <p>
                  <strong>{node.name}</strong> is offline, so live fenced moves
                  cannot complete. Wait for it to reconnect, or disable this
                  node after confirming it is powered off, then wait for it to
                  go offline to run Emergency Evacuate.
                </p>
              )}
            </div>
          )}

          {(isMaintenance || isEmergency) && !executed && (
            <label className="evacuate-field">
              <span>Target node (optional)</span>
              <select
                value={targetNode}
                disabled={busy}
                onChange={(event) => setTargetNode(event.target.value)}
              >
                <option value="">Automatic (best fit across active nodes)</option>
                {eligibleTargets.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
          )}

          {loading && <p className="quiet">Planning evacuation…</p>}
          {error && (
            <p role="alert" className="error">
              {error}
            </p>
          )}

          {executed && (
            <div className="evacuate-done-banner" role="status">
              {executed.mode === "emergency"
                ? `Emergency evacuation complete: ${executed.summary.reassigned} reassigned, ${executed.summary.cleared_archived} archived cleared, ${executed.summary.skipped} skipped.`
                : `Maintenance evacuation started: ${executed.summary.moving} moving, ${executed.summary.moved} moved immediately, ${executed.summary.skipped} skipped.`}
            </div>
          )}

          {activeResult && (
            <div className="evacuate-plan">
              <div className="evacuate-summary-pills">
                <span className="node-pill subtle">
                  {activeResult.dry_run ? "Dry-run preview" : "Executed"} ·{" "}
                  {activeResult.summary.total}{" "}
                  {activeResult.summary.total === 1 ? "app" : "apps"}
                </span>
                {activeResult.mode === "maintenance" ? (
                  <>
                    <span className="node-pill ok">
                      {activeResult.summary.moving + activeResult.summary.moved} to move
                    </span>
                    {activeResult.summary.skipped > 0 && (
                      <span className="node-pill warn">
                        {activeResult.summary.skipped} skipped
                      </span>
                    )}
                  </>
                ) : (
                  <>
                    <span className="node-pill ok">
                      {activeResult.summary.reassigned} to reassign
                    </span>
                    {activeResult.summary.cleared_archived > 0 && (
                      <span className="node-pill subtle">
                        {activeResult.summary.cleared_archived} archived to clear
                      </span>
                    )}
                    {activeResult.summary.skipped > 0 && (
                      <span className="node-pill warn">
                        {activeResult.summary.skipped} skipped
                      </span>
                    )}
                  </>
                )}
              </div>

              {activeResult.items.length > 0 && (
                <table className="evacuate-plan-table">
                  <thead>
                    <tr>
                      <th>App</th>
                      <th>Action</th>
                      <th>Target / Reason</th>
                    </tr>
                  </thead>
                  <tbody>
                    {activeResult.items.map((item) => (
                      <tr key={item.app}>
                        <td>
                          <code>{item.slug}</code>
                        </td>
                        <td>
                          <span className={`node-pill ${actionTone(item.action)}`}>
                            {evacuateActionLabels[item.action] ?? item.action}
                          </span>
                        </td>
                        <td>
                          {item.target_node_name
                            ? item.target_node_name
                            : item.reason
                              ? (evacuateReasonLabels[item.reason] ?? item.reason)
                              : "—"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
          )}

          {isEmergency && !executed && (
            <div className="evacuate-warning danger">
              <div className="evacuate-warning-head">
                <ShieldAlert size={16} aria-hidden="true" />
                <strong>Fencing confirmation required</strong>
              </div>
              <label className="evacuate-check">
                <input
                  type="checkbox"
                  checked={confirmFenced}
                  disabled={busy}
                  onChange={(event) => setConfirmFenced(event.target.checked)}
                />
                <span>I confirm this host is powered off or fenced from S3</span>
              </label>
              <label className="evacuate-field">
                <span>
                  Type <code>{node.name}</code> to confirm
                </span>
                <input
                  autoComplete="off"
                  value={confirmName}
                  disabled={busy}
                  onChange={(event) => setConfirmName(event.target.value)}
                  placeholder={node.name}
                />
              </label>
            </div>
          )}
        </div>

        <div className="evacuate-modal-foot">
          <button
            type="button"
            className="secondary"
            disabled={busy}
            onClick={onClose}
          >
            {executed ? "Done" : "Cancel"}
          </button>
          {isMaintenance && !executed && (
            <button
              type="button"
              className="primary"
              disabled={!canExecute}
              onClick={() => void runEvacuate()}
            >
              {busy ? "Evacuating…" : "Maintenance Evacuate"}
            </button>
          )}
          {isEmergency && !executed && (
            <button
              type="button"
              className="primary danger-btn"
              disabled={!canExecute}
              onClick={() => void runEvacuate()}
            >
              {busy ? "Evacuating…" : "Emergency Evacuate (Dead Node)"}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

function NodeCard({
  node,
  demoAdmin,
  busy,
  onStateChange,
  onRotate,
  onEvacuate,
  onDelete,
}: {
  node: DropNode;
  demoAdmin: boolean;
  busy: boolean;
  onStateChange: (state: NodeState) => void;
  onRotate: () => void;
  onEvacuate: () => void;
  onDelete: () => void;
}) {
  const a = node.allocatable ?? {};
  const c = node.capacity ?? {};
  const freeMem = num(a.memoryMib);
  const totalMem = num(c.memoryMib);
  const freeDisk = num(a.cacheBytes);
  const totalDisk = num(c.cacheBytes);
  const hostVcpu = num(c.vcpuCount) ?? num(a.vcpuCount);
  const hasReport =
    freeMem !== null ||
    totalMem !== null ||
    (freeDisk !== null && freeDisk > 0) ||
    (totalDisk !== null && totalDisk > 0) ||
    hostVcpu !== null;

  const memPct = usagePercent(freeMem, totalMem);
  const diskPct = usagePercent(
    freeDisk !== null && freeDisk > 0 ? freeDisk : null,
    totalDisk !== null && totalDisk > 0 ? totalDisk : null,
  );
  const p = node.pressure;
  const refusals24h = (p?.wake_refusals_24h ?? 0) + (p?.start_refusals_24h ?? 0);
  const hasSlots = typeof p?.slots_total === "number" && p.slots_total > 0;
  const slotsUsed = p?.slots_used ?? node.apps;
  const slotsTotal = p?.slots_total ?? 0;
  const slotsPct = p?.slots_percent ?? null;

  const statePillTone =
    node.state === "active"
      ? "ok"
      : node.state === "draining"
        ? "warn"
        : "danger";

  return (
    <li className="node-row">
      <div className="node-card-header">
        <div className="node-card-top">
          <div className="node-card-title-row">
            <strong className="node-card-name">{node.name}</strong>
            <span className={`directory-state ${node.online ? "active" : "suspended"}`}>
              {node.online ? "Online" : "Offline"}
            </span>
            {(demoAdmin || node.state !== "active") && (
              <span className={`node-pill ${statePillTone}`}>
                {stateNames[node.state]}
              </span>
            )}
            <span className="quiet">
              {node.apps} {node.apps === 1 ? "app" : "apps"}
            </span>
            {refusals24h > 0 && (
              <span className="node-pill danger">
                {refusals24h} wake {refusals24h === 1 ? "refusal" : "refusals"} (24h)
              </span>
            )}
          </div>

          {!demoAdmin && (
            <div className="node-card-actions">
              <label className="node-state-control">
                <span className="sr-only">State</span>
                <select
                  aria-label="State"
                  value={node.state}
                  disabled={busy}
                  onChange={(event) => onStateChange(event.target.value as NodeState)}
                >
                  {(Object.keys(stateNames) as NodeState[]).map((s) => (
                    <option key={s} value={s}>
                      {stateNames[s]}
                    </option>
                  ))}
                </select>
              </label>

              {node.apps > 0 && (
                <button
                  type="button"
                  className={
                    node.state === "disabled" && !node.online
                      ? "secondary node-btn-danger"
                      : "secondary"
                  }
                  disabled={busy}
                  onClick={onEvacuate}
                >
                  Evacuate
                </button>
              )}

              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={onRotate}
              >
                Rotate password
              </button>

              {node.state === "disabled" && !node.online && node.apps === 0 && (
                <button
                  type="button"
                  className="secondary node-btn-danger"
                  disabled={busy}
                  onClick={onDelete}
                >
                  Delete node
                </button>
              )}
            </div>
          )}
        </div>

        <div className="node-card-meta">
          {node.agent_version && <span>agent {node.agent_version}</span>}
          <span>seq {node.desired_seq}</span>
          {node.boot_id && (
            <span title={`Kernel boot ID: ${node.boot_id}`}>
              boot {node.boot_id.slice(0, 8)}
            </span>
          )}
          {node.last_boot_changed_at && (
            <span className="node-meta-warn">
              rebooted {formatDate(node.last_boot_changed_at)}
            </span>
          )}
          {node.last_heartbeat && (
            <span>seen {formatDate(node.last_heartbeat)}</span>
          )}
        </div>
      </div>

      {hasReport ? (
        <div className="node-metrics-grid">
          <div className="node-metric">
            <div className="node-metric-head">
              <span className="node-metric-label">RAM</span>
              {memPct !== null && (
                <span className="node-metric-pct">{memPct}% used</span>
              )}
            </div>
            <div className="node-metric-value">
              {freeMem !== null && totalMem !== null
                ? `${freeMem.toLocaleString()} / ${totalMem.toLocaleString()} MiB free`
                : freeMem !== null
                  ? `${freeMem.toLocaleString()} MiB free`
                  : totalMem !== null
                    ? `${totalMem.toLocaleString()} MiB`
                    : "—"}
            </div>
            <div className="node-meter" aria-hidden="true">
              <div
                className={`node-meter-fill${barTone(
                  p && p.memory_capacity_mib ? Math.max(memPct ?? 0, p.memory_peak_percent) : memPct,
                )}`}
                style={{ width: `${memPct ?? 0}%` }}
              />
            </div>
            {p && p.memory_capacity_mib ? (
              <span className="node-metric-foot">
                24h peak {p.memory_peak_percent}%
                {typeof p.memory_available_mib === "number"
                  ? ` · ${formatMemGiB(p.memory_available_mib)} host avail`
                  : p.memory_peak_mib
                    ? ` (${formatMemGiB(p.memory_peak_mib)})`
                    : ""}
              </span>
            ) : null}
          </div>

          <div className="node-metric">
            <div className="node-metric-head">
              <span className="node-metric-label">Disk</span>
              {diskPct !== null && (
                <span className="node-metric-pct">{diskPct}% used</span>
              )}
            </div>
            <div className="node-metric-value">
              {freeDisk !== null && freeDisk > 0 && totalDisk !== null && totalDisk > 0
                ? `${formatGiB(freeDisk)} / ${formatGiB(totalDisk)} free`
                : freeDisk !== null && freeDisk > 0
                  ? `${formatGiB(freeDisk)} free`
                  : totalDisk !== null && totalDisk > 0
                    ? formatGiB(totalDisk)
                    : "—"}
            </div>
            <div className="node-meter" aria-hidden="true">
              <div
                className={`node-meter-fill${barTone(diskPct)}`}
                style={{ width: `${diskPct ?? 0}%` }}
              />
            </div>
            {p && p.disk_reserved_mib > 0 ? (
              <span className="node-metric-foot">
                thin allocated {formatMemGiB(p.disk_reserved_mib)} nominal
              </span>
            ) : null}
          </div>

          <div className="node-metric">
            <div className="node-metric-head">
              <span className="node-metric-label">{hasSlots ? "Slots & Compute" : "Compute"}</span>
              {hasSlots && slotsPct !== null ? (
                <span className="node-metric-pct">{slotsPct}% used</span>
              ) : node.host_state ? (
                <span className="node-metric-pct">{node.host_state}</span>
              ) : null}
            </div>
            <div className="node-metric-value">
              {hasSlots
                ? `${slotsUsed} / ${slotsTotal} slots`
                : hostVcpu !== null
                  ? `${hostVcpu} host ${hostVcpu === 1 ? "vCPU" : "vCPUs"}`
                  : "—"}
            </div>
            {hasSlots && (
              <div className="node-meter" aria-hidden="true">
                <div
                  className={`node-meter-fill${barTone(slotsPct)}`}
                  style={{ width: `${slotsPct ?? 0}%` }}
                />
              </div>
            )}
            <div className="node-metric-foot">
              {hasSlots && hostVcpu !== null
                ? `${hostVcpu} ${hostVcpu === 1 ? "vCPU" : "vCPUs"} · ${node.host_state || "ready"}`
                : node.tunnel_id
                  ? `tunnel ${node.tunnel_id.slice(0, 8)}`
                  : `host ${node.host_id}`}
            </div>
          </div>
        </div>
      ) : (
        <p className="quiet node-no-report">No capacity report from agent yet.</p>
      )}

      <div className="node-row-history">
        <MemoryHistory node={node} />
      </div>
    </li>
  );
}

function Nodes({
  nodes,
  demoAdmin = false,
  onChanged,
  onSecret,
}: {
  nodes: DropNode[];
  demoAdmin?: boolean;
  onChanged: () => void;
  onSecret: (s: NodeSecret) => void;
}) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [evacuateNode, setEvacuateNode] = useState<DropNode | null>(null);

  const act = async (node: DropNode, run: () => Promise<unknown>) => {
    setBusy(node.id);
    setError("");
    try {
      await run();
      onChanged();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy("");
    }
  };

  return (
    <section aria-label="Registered nodes">
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {nodes.length === 0 ? (
        <div className="node-surface">
          <p className="empty">No nodes registered yet. Add your first host below.</p>
        </div>
      ) : (
        <ul className="node-card-list" aria-label="Nodes by name">
          {nodes.map((node) => (
            <NodeCard
              key={node.id}
              node={node}
              demoAdmin={demoAdmin}
              busy={busy === node.id}
              onStateChange={(state) => {
                if (
                  state === "disabled" &&
                  !window.confirm(
                    `Disable ${node.name}? Its agent is locked out until you make it active again.`,
                  )
                )
                  return;
                void act(node, () => dropApi.setNodeState(node.id, state));
              }}
              onRotate={() => {
                if (
                  !window.confirm(
                    `Replace the agent password of ${node.name}? The agent stops working until it gets the new one.`,
                  )
                )
                  return;
                void act(node, async () =>
                  onSecret(await dropApi.rotateNodeSecret(node.id)),
                );
              }}
              onEvacuate={() => setEvacuateNode(node)}
              onDelete={() => {
                if (
                  !window.confirm(
                    `Permanently delete disabled node ${node.name}? Historical events are kept without the node link.`,
                  )
                )
                  return;
                void act(node, () => dropApi.deleteNode(node.id, node.name));
              }}
            />
          ))}
        </ul>
      )}
      {evacuateNode && (
        <EvacuateModal
          node={evacuateNode}
          nodes={nodes}
          onClose={() => setEvacuateNode(null)}
          onCompleted={onChanged}
        />
      )}
    </section>
  );
}

function NodeForm({ onCreated }: { onCreated: (s: NodeSecret) => void }) {
  const [name, setName] = useState("");
  const [hostId, setHostId] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const created = await dropApi.createNode({
        name: name.trim(),
        host_id: hostId.trim(),
      });
      setName("");
      setHostId("");
      onCreated(created);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="overdraft-config node-tool-card" aria-labelledby="node-add-title">
      <div className="overdraft-config-copy">
        <h3 id="node-add-title" className="inline-flex items-center gap-1.5">
          Add a node <Help topic="node-state" />
        </h3>
        <p className="quiet">
          New nodes start <strong>Active</strong> and accept automatic placements once online and ready.
        </p>
      </div>
      <form className="node-form" onSubmit={submit}>
        <div className="node-add-fields">
          <label>
            Name
            <input
              required
              maxLength={31}
              autoComplete="off"
              value={name}
              onChange={(event) => setName(event.target.value)}
              placeholder="node-01"
            />
          </label>
          <label>
            Host id
            <input
              required
              maxLength={63}
              autoComplete="off"
              value={hostId}
              onChange={(event) => setHostId(event.target.value)}
              placeholder="host-01"
              aria-describedby="node-host-hint"
            />
          </label>
          <button
            className="primary"
            disabled={busy || !name.trim() || !hostId.trim()}
          >
            Add node
          </button>
          <p className="hint" id="node-host-hint">
            Use the <code>hostId</code> from <code>reported.json</code>.
          </p>
        </div>
      </form>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
    </section>
  );
}

function PlaceForm({
  nodes,
  onPlaced,
}: {
  nodes: DropNode[];
  onPlaced: () => void;
}) {
  const [app, setApp] = useState("");
  const [node, setNode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");
  const [lookupStarted, setLookupStarted] = useState(false);
  const [suggestions, setSuggestions] = useState<App[]>([]);
  const [lookupError, setLookupError] = useState(false);

  useEffect(() => {
    if (!lookupStarted) return;
    let active = true;
    async function load() {
      const apps = new Map<string, App>();
      for (let offset = 0; active; offset += 500) {
        const page = await op<{ apps: App[]; has_more: boolean }>("app.list", {
          all: true,
          limit: 500,
          offset,
        });
        if (!active) return;
        for (const item of page.apps) {
          apps.set(item.id, item);
        }
        if (!page.has_more || !page.apps.length) break;
      }
      if (active) setSuggestions(Array.from(apps.values()));
    }
    void load().catch(() => {
      if (active) setLookupError(true);
    });
    return () => {
      active = false;
    };
  }, [lookupStarted]);

  const activeNodes = nodes.filter((n) => n.state === "active");

  const run = async (clear: boolean) => {
    setBusy(true);
    setError("");
    setDone("");
    try {
      if (clear) {
        await dropApi.clearPlacement(app.trim());
        setDone(`${app.trim()} is no longer placed.`);
      } else {
        const result = await dropApi.placeApp(app.trim(), node);
        setDone(
          result.moving
            ? `${app.trim()} is moving to ${node}. It moves once its old node confirms the app stopped; otherwise the move aborts within two minutes.`
            : result.moved
              ? `${app.trim()} moved to ${node}.`
              : `${app.trim()} is placed on ${node}.`,
        );
      }
      onPlaced();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="overdraft-config node-tool-card" aria-labelledby="place-title">
      <div className="overdraft-config-copy">
        <h3 id="place-title" className="inline-flex items-center gap-1.5">
          Place or move an app <Help topic="node-placement" />
        </h3>
        <p className="quiet">
          Explicitly pin or move one app to an active node. Disk size is fixed after first placement.
        </p>
      </div>
      <form
        className="node-form"
        onSubmit={(event) => {
          event.preventDefault();
          void run(false);
        }}
      >
        <div className="placement-fields">
          <label>
            App (id or slug)
            <input
              required
              maxLength={32}
              autoComplete="off"
              value={app}
              onChange={(event) => setApp(event.target.value)}
              list="placement-app-ids"
              onFocus={() => setLookupStarted(true)}
              placeholder="Type an app ID or slug"
            />
          </label>
          <datalist id="placement-app-ids">
            {suggestions.map((item) => (
              <option key={item.id} value={item.id}>
                {item.slug} · {item.name}
                {item.developer_private ? " · Custom" : ""}
              </option>
            ))}
          </datalist>
          <label>
            Node
            <select
              value={node}
              onChange={(event) => setNode(event.target.value)}
            >
              <option value="">Choose…</option>
              {activeNodes.map((n) => (
                <option key={n.id} value={n.name}>
                  {n.name}
                </option>
              ))}
            </select>
          </label>
          <button className="primary" disabled={busy || !app.trim() || !node}>
            Place
          </button>
          <button
            type="button"
            className="secondary"
            disabled={busy || !app.trim()}
            onClick={() => void run(true)}
          >
            Clear placement
          </button>
        </div>
        {lookupError && (
          <p className="quiet" role="status">
            App suggestions are unavailable. Enter an ID or slug to continue.
          </p>
        )}
      </form>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {done && <p role="status" className="node-inline-done">{done}</p>}
    </section>
  );
}

/** Admins: control plane health, nodes (hosts), and app placements. */
export default function AdminNodes({ demoAdmin = false }: { demoAdmin?: boolean }) {
  const [nodes, setNodes] = useState<DropNode[] | null>(null);
  const [controlPlane, setControlPlane] = useState<ControlPlaneStatus | null>(null);
  const [secret, setSecret] = useState<NodeSecret | null>(null);
  const [error, setError] = useState("");
  const mounted = useRef(true);

  const load = useCallback(async () => {
    try {
      const [list, cp] = await Promise.all([
        dropApi.listNodes(),
        dropApi.controlPlaneStatus().catch(() => null),
      ]);
      if (!mounted.current) return;
      setNodes(list);
      if (cp) setControlPlane(cp);
      setError("");
    } catch (e) {
      if (mounted.current) setError(message(e));
    }
  }, []);

  useEffect(() => {
    mounted.current = true;
    void load();
    return () => {
      mounted.current = false;
    };
  }, [load]);

  useLiveRefresh({
    subscribe: (notify) => api.watchAdminNodes(notify),
    onRefresh: load,
    debounceMs: 400,
    pollMs: 30_000,
  });

  const showSecret = (s: NodeSecret) => {
    setSecret(s);
    void load();
  };

  return (
    <section className="panel wide official-page" aria-labelledby="admin-nodes-title">
      <div className="row heading">
        <div>
          <div className="inline-flex items-center gap-1.5">
            <h2 id="admin-nodes-title">Nodes</h2>
            <Help topic="admin-nodes" />
          </div>
          <p className="quiet" style={{ margin: "0.2rem 0 0" }}>
            Control-plane health and active compute fleet. Every active, online, ready host accepts
            automatic app placements; set a node to <strong>Draining</strong> or use{" "}
            <strong>Evacuate</strong> for maintenance and failover.
          </p>
        </div>
      </div>

      <PageExplainer
        id={helpIds.page("admin-nodes")}
        topic="admin-nodes"
        title="How Nodes & infrastructure work"
      />

      {demoAdmin && (
        <p className="quiet" role="status">
          Node infrastructure changes (create, rotate secret, disable, evacuate, delete) are
          restricted to the instance owner in Enterprise Demo mode. You can inspect live node
          health and manage app placements below.
        </p>
      )}

      {secret && <SecretNotice secret={secret} onDismiss={() => setSecret(null)} />}

      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}

      {nodes && nodes.length > 0 && <FleetSummary nodes={nodes} />}

      {controlPlane && <ControlPlaneCard status={controlPlane} />}

      {nodes ? (
        <Nodes
          nodes={nodes}
          demoAdmin={demoAdmin}
          onChanged={() => void load()}
          onSecret={showSecret}
        />
      ) : (
        !error && <p className="quiet">Loading nodes…</p>
      )}

      <div className="node-tools-stack">
        {!demoAdmin && <NodeForm onCreated={showSecret} />}
        {nodes && <PlaceForm nodes={nodes} onPlaced={() => void load()} />}
      </div>
    </section>
  );
}
