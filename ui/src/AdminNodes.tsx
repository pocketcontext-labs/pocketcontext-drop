import MemoryHistory from "./MemoryHistory";
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";
import { formatDate } from "./Apps";
import CopyButton from "./CopyButton";
import {
  dropApi,
  op,
  type App,
  type DropNode,
  type NodeEvacuateResult,
  type NodeSecret,
  type NodePool,
  type NodeState,
} from "./dropApi";
import { message } from "./errors";

const stateNames: Record<NodeState, string> = {
  active: "Active",
  draining: "Draining",
  disabled: "Disabled",
};

/** A node's agent password, shown once after create or rotate. */
function SecretNotice({ secret }: { secret: NodeSecret }) {
  return (
    <div role="status" className="invite-link">
      <p>
        Agent password for {secret.identity} (shown once; give it to the
        agent as its node-secret credential):
      </p>
      <div className="row">
        <code className="endpoint">{secret.password}</code>
        <CopyButton text={secret.password} />
      </div>
    </div>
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
    <section className="node-surface" aria-labelledby="node-add-title">
      <h3 id="node-add-title">Add a node</h3>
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
              aria-describedby="node-host-hint"
            />
          </label>
          <button
            className="primary"
            disabled={busy || !name.trim() || !hostId.trim()}
          >
            Add node
          </button>
          <p className="hint" id="node-host-hint">Use the <code>hostId</code> from <code>reported.json</code>.</p>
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
        const page = await op<{ apps: App[]; has_more: boolean }>("app.list", { all: true, limit: 500, offset });
        if (!active) return;
        for (const item of page.apps) {
          apps.set(item.id, item);
        }
        if (!page.has_more || !page.apps.length) break;
      }
      if (active) setSuggestions(Array.from(apps.values()));
    }
    void load().catch(() => { if (active) setLookupError(true); });
    return () => { active = false; };
  }, [lookupStarted]);
  const active = nodes.filter((n) => n.state === "active");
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
    <section className="node-surface" aria-labelledby="place-title">
      <h3 id="place-title">Place an app</h3>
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
            {suggestions.map(item => (
              <option key={item.id} value={item.id}>
                {item.slug} · {item.name}{item.developer_private ? " · Custom" : ""}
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
              {active.map((n) => (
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
        {lookupError && <p className="quiet" role="status">App suggestions are unavailable. Enter an ID or slug to continue.</p>}
        <p className="quiet">
          A moved app stops on its old node, which keeps its data, before
          its new node starts it. The disk size is fixed from the first
          placement.
        </p>
      </form>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {done && <p role="status">{done}</p>}
    </section>
  );
}

function formatGiB(bytes: number): string {
  const gib = bytes / (1024 ** 3);
  return gib >= 100 ? `${Math.round(gib).toLocaleString()} GiB` : `${gib.toFixed(1)} GiB`;
}

function capacityText(node: DropNode): string {
  const a = node.allocatable ?? {};
  const c = node.capacity ?? {};
  const freeMem = typeof a.memoryMib === "number" ? a.memoryMib : null;
  const totalMem = typeof c.memoryMib === "number" ? c.memoryMib : null;
  const freeDisk = typeof a.cacheBytes === "number" && a.cacheBytes > 0 ? a.cacheBytes : null;
  const totalDisk = typeof c.cacheBytes === "number" && c.cacheBytes > 0 ? c.cacheBytes : null;
  const hostVcpu = typeof c.vcpuCount === "number" ? c.vcpuCount : typeof a.vcpuCount === "number" ? a.vcpuCount : null;
  if (freeMem === null && totalMem === null && freeDisk === null && totalDisk === null && hostVcpu === null) {
    return "no report yet";
  }
  const parts: string[] = [];
  if (freeMem !== null && totalMem !== null) {
    parts.push(`${freeMem.toLocaleString()} / ${totalMem.toLocaleString()} MiB RAM free`);
  } else if (freeMem !== null) {
    parts.push(`${freeMem.toLocaleString()} MiB RAM free`);
  } else if (totalMem !== null) {
    parts.push(`${totalMem.toLocaleString()} MiB RAM`);
  }
  if (freeDisk !== null && totalDisk !== null) {
    parts.push(`${formatGiB(freeDisk)} / ${formatGiB(totalDisk)} disk free`);
  } else if (freeDisk !== null) {
    parts.push(`${formatGiB(freeDisk)} disk free`);
  } else if (totalDisk !== null) {
    parts.push(`${formatGiB(totalDisk)} disk`);
  }
  if (hostVcpu !== null) {
    parts.push(`${hostVcpu} host ${hostVcpu === 1 ? "vCPU" : "vCPUs"}`);
  }
  return parts.join(" · ");
}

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
  const isMaintenance = (node.state === "active" || node.state === "draining") && node.online;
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
    (isMaintenance || (isEmergency && confirmFenced && confirmName.trim() === node.name));

  return (
    <div
      className="evacuate-modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-labelledby="evacuate-modal-title"
    >
      <div className="evacuate-modal">
        <div className="evacuate-modal-head">
          <div>
            <h3 id="evacuate-modal-title">Evacuate {node.name}</h3>
            <p className="quiet">
              {isMaintenance
                ? "Maintenance Evacuate drains this node and starts two-phase fenced moves for placed apps."
                : isEmergency
                  ? "Emergency Evacuate reassigns apps off a disabled, offline, fenced dead node."
                  : "This node is not ready for evacuation yet."}
            </p>
          </div>
          <button type="button" className="secondary" onClick={onClose}>
            Close
          </button>
        </div>

        <div className="evacuate-modal-body">
          {!isMaintenance && !isEmergency && (
            <div className="evacuate-warning" role="status">
              {node.state === "disabled" && node.online ? (
                <p>
                  <strong>{node.name}</strong> is disabled but still online. Confirm the host is
                  powered off or fenced from S3, then wait for it to go offline (up to 90 seconds)
                  to run Emergency Evacuate.
                </p>
              ) : (
                <p>
                  <strong>{node.name}</strong> is offline, so live fenced moves cannot complete.
                  Wait for it to reconnect, or disable this node after confirming it is powered off,
                  then wait for it to go offline to run Emergency Evacuate.
                </p>
              )}
            </div>
          )}

          {(isMaintenance || isEmergency) && !executed && (
            <label>
              Target node (optional)
              <select
                value={targetNode}
                disabled={busy}
                onChange={(event) => setTargetNode(event.target.value)}
              >
                <option value="">Automatic (best fit in pool)</option>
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
            <p role="status">
              {executed.mode === "emergency"
                ? `Emergency evacuation complete: ${executed.summary.reassigned} reassigned, ${executed.summary.cleared_archived} archived cleared, ${executed.summary.skipped} skipped.`
                : `Maintenance evacuation started: ${executed.summary.moving} moving, ${executed.summary.moved} moved immediately, ${executed.summary.skipped} skipped.`}
            </p>
          )}

          {activeResult && (
            <div>
              <p className="quiet">
                {activeResult.dry_run ? "Dry-run preview" : "Result"}: {activeResult.summary.total}{" "}
                {activeResult.summary.total === 1 ? "app" : "apps"} inspected
                {activeResult.mode === "maintenance"
                  ? ` · ${activeResult.summary.moving + activeResult.summary.moved} to move · ${activeResult.summary.skipped} skipped`
                  : ` · ${activeResult.summary.reassigned} to reassign · ${activeResult.summary.cleared_archived} archived to clear · ${activeResult.summary.skipped} skipped`}
              </p>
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
                        <td>{evacuateActionLabels[item.action] ?? item.action}</td>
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
            <div className="evacuate-warning">
              <label className="evacuate-check">
                <input
                  type="checkbox"
                  checked={confirmFenced}
                  disabled={busy}
                  onChange={(event) => setConfirmFenced(event.target.checked)}
                />
                <span>I confirm this host is powered off or fenced from S3</span>
              </label>
              <label>
                Type <code>{node.name}</code> to confirm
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
          <button type="button" className="secondary" onClick={onClose}>
            {executed ? "Done" : "Cancel"}
          </button>
          {isMaintenance && !executed && (
            <button
              type="button"
              className="primary"
              disabled={!canExecute}
              onClick={() => void runEvacuate()}
            >
              Maintenance Evacuate
            </button>
          )}
          {isEmergency && !executed && (
            <button
              type="button"
              className="primary"
              disabled={!canExecute}
              onClick={() => void runEvacuate()}
            >
              Emergency Evacuate (Dead Node)
            </button>
          )}
        </div>
      </div>
    </div>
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
    <section className="node-surface node-directory" aria-label="Registered nodes">
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {nodes.length === 0 ? (
        <p className="empty">No nodes yet.</p>
      ) : (
        <ul className="node-list" aria-label="Nodes by name">
          {nodes.map((node) => (
            <li key={node.id}>
              <div className="node-details">
                <div className="node-identity">
                  <strong>{node.name}</strong>
                  <span className={node.online ? "node-status online" : "node-status"}>
                    {node.online ? "Online" : "Offline"}
                  </span>
                </div>
                <span>{node.apps} {node.apps === 1 ? "app" : "apps"} · {capacityText(node)}</span>
                <small className="quiet">
                  {node.agent_version && `agent ${node.agent_version} · `}
                  seq {node.desired_seq}
                  {node.boot_id && (
                    <>
                      {" · "}
                      <span title={`Kernel boot ID: ${node.boot_id}`}>boot {node.boot_id.slice(0, 8)}</span>
                    </>
                  )}
                  {node.last_boot_changed_at && ` · rebooted ${formatDate(node.last_boot_changed_at)}`}
                  {node.last_heartbeat && ` · seen ${formatDate(node.last_heartbeat)}`}
                </small>
              </div>
              {!demoAdmin && (
              <div className="node-actions">
              <label>
                State
                <select
                  value={node.state}
                  disabled={busy === node.id}
                  onChange={(event) => {
                    const state = event.target.value as NodeState;
                    if (
                      state === "disabled" &&
                      !window.confirm(
                        `Disable ${node.name}? Its agent is locked out until you make it active again.`,
                      )
                    )
                      return;
                    void act(node, () => dropApi.setNodeState(node.id, state));
                  }}
                >
                  {(Object.keys(stateNames) as NodeState[]).map((s) => (
                    <option key={s} value={s}>
                      {stateNames[s]}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Pool
                <select
                  value={node.pool}
                  disabled={busy === node.id}
                  onChange={(event) => {
                    const pool = event.target.value as NodePool;
                    void act(node, () => dropApi.setNodePool(node.id, pool));
                  }}
                >
                  <option value="">None</option>
                  <option value="shared">Shared</option>
                  <option value="owner">Owner</option>
                </select>
              </label>
              <button
                type="button"
                className="secondary"
                disabled={busy === node.id}
                onClick={() => {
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
              >
                Rotate password
              </button>
              {node.apps > 0 && (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy === node.id}
                  onClick={() => setEvacuateNode(node)}
                >
                  Evacuate
                </button>
              )}
              {node.state === "disabled" && !node.online && node.apps === 0 && (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy === node.id}
                  onClick={() => {
                    if (
                      !window.confirm(
                        `Permanently delete disabled node ${node.name}? Historical events are kept without the node link.`,
                      )
                    )
                      return;
                    void act(node, () => dropApi.deleteNode(node.id, node.name));
                  }}
                >
                  Delete node
                </button>
              )}
              </div>
              )}
              <MemoryHistory node={node} />
            </li>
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

/** Admins: nodes (hosts) and app placements. */
export default function AdminNodes({ demoAdmin = false }: { demoAdmin?: boolean }) {
  const [nodes, setNodes] = useState<DropNode[] | null>(null);
  const [secret, setSecret] = useState<NodeSecret | null>(null);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  const load = useCallback(async () => {
    try {
      const list = await dropApi.listNodes();
      if (!mounted.current) return;
      setNodes(list);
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
  const showSecret = (s: NodeSecret) => {
    setSecret(s);
    void load();
  };
  return (
    <section className="nodes-page" aria-labelledby="admin-nodes-title">
      <h2 id="admin-nodes-title">Nodes</h2>
      {demoAdmin && (
        <p className="quiet" role="status">
          Node infrastructure changes (create, rotate secret, disable, pool, evacuate, delete) are restricted to the instance owner in Enterprise Demo mode. You can inspect live node health and manage app placements below.
        </p>
      )}
      {secret && <SecretNotice secret={secret} />}
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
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
      {!demoAdmin && <NodeForm onCreated={showSecret} />}
      {nodes && <PlaceForm nodes={nodes} onPlaced={() => void load()} />}
    </section>
  );
}
