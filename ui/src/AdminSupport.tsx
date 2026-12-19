import { useCallback, useEffect, useState, type FormEvent } from "react";
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  Bell,
  CheckCircle2,
  KeyRound,
  LifeBuoy,
  Lock,
  MessageSquare,
  RefreshCw,
  Send,
  Webhook,
} from "lucide-react";
import { formatDate } from "./Apps";
import CopyButton from "./CopyButton";
import {
  dropApi,
  type Incident,
  type IncidentStatus,
  type IncidentSummary,
  type SupportCounts,
  type SupportLiveContext,
  type SupportMessage,
  type SupportStatus,
  type SupportTicket,
  type WakeStatus,
  type WakeTokenResult,
  type WakeWebhookStatus,
} from "./dropApi";
import { message } from "./errors";
import { Button, Switch } from "./components/ui/primitives";
import {
  adminSupportTicketFromHash,
  adminSupportTicketHash,
  viewHashes,
} from "./routes";

type AdminSupportTab = "tickets" | "incidents" | "wake";

const statusChipTone = (status: string) => {
  switch (status) {
    case "open":
    case "critical":
      return "pc-chip--danger";
    case "waiting_on_user":
    case "acknowledged":
    case "warning":
      return "pc-chip--warn";
    case "resolved":
      return "pc-chip--accent";
    default:
      return "pc-chip--neutral";
  }
};

function Badge({ label, tone }: { label: string; tone: string }) {
  return <span className={`pc-chip ${statusChipTone(tone)}`}>{label}</span>;
}

function AdminTicketDetail({ ticketId }: { ticketId: string }) {
  const [ticket, setTicket] = useState<SupportTicket | null>(null);
  const [messages, setMessages] = useState<SupportMessage[]>([]);
  const [live, setLive] = useState<SupportLiveContext | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [reply, setReply] = useState("");
  const [internalNote, setInternalNote] = useState(false);
  const [nextStatus, setNextStatus] = useState<SupportStatus | "">("");
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await dropApi.getSupportTicket(ticketId);
      setTicket(res.ticket);
      setMessages(res.messages);
      setLive(res.live_context || null);
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, [ticketId]);

  useEffect(() => {
    void load();
  }, [load]);

  const postReply = async (overrideStatus?: SupportStatus) => {
    if (!reply.trim()) return;
    setBusy(true);
    setError("");
    setNotice("");
    const statusToSet = overrideStatus ?? (nextStatus || undefined);
    try {
      const res = await dropApi.replySupportTicket({
        ticket: ticketId,
        body: reply.trim(),
        internal_note: internalNote,
        status: statusToSet,
      });
      setTicket(res.ticket);
      setMessages((prev) => [...prev, res.message]);
      setReply("");
      setNextStatus("");
      window.dispatchEvent(new Event("drop-badges-changed"));
      const statusSuffix = res.ticket.status !== ticket?.status
        ? ` Status set to ${res.ticket.status.replace(/_/g, " ")}.`
        : "";
      setNotice(
        internalNote
          ? `Internal note saved (hidden from customer).${statusSuffix}`
          : res.email_queued
            ? `Public reply sent and email queued.${statusSuffix}`
            : `Public reply sent (customer opted out of email).${statusSuffix}`,
      );
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };

  const sendReply = async (e: FormEvent) => {
    e.preventDefault();
    await postReply();
  };

  const changeStatus = async (status: SupportStatus) => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.updateSupportTicket({ ticket: ticketId, status });
      setTicket(res.ticket);
      setNotice(`Ticket marked as ${status.replace(/_/g, " ")}.`);
      window.dispatchEvent(new Event("drop-badges-changed"));
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };

  if (loading && !ticket) {
    return <p className="text-sm text-[var(--pc-text-muted)] m-0">Loading ticket…</p>;
  }
  if (!ticket) {
    return (
      <div className="flex flex-col gap-2">
        <a href={viewHashes["admin-support"]} className="text-xs text-[var(--pc-accent)] w-fit">
          ← Back to Support Inbox
        </a>
        <p role="alert" className="error m-0">
          {error || "Ticket not found."}
        </p>
      </div>
    );
  }

  const statusLabel = (s: SupportStatus) => {
    switch (s) {
      case "open":
        return "Open";
      case "waiting_on_user":
        return "Waiting on user";
      case "resolved":
        return "Resolved";
      case "closed":
        return "Closed";
    }
  };

  const autoStatusHint =
    !internalNote && ticket.status === "open"
      ? "Auto (set Waiting on user)"
      : `Auto (keep ${statusLabel(ticket.status)})`;

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-col sm:flex-row sm:items-start justify-between gap-3">
        <div className="flex flex-col gap-1.5 min-w-0 flex-1">
          <a
            href={viewHashes["admin-support"]}
            className="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--pc-text-muted)] hover:text-[var(--pc-text)] no-underline w-fit"
          >
            <ArrowLeft size={13} aria-hidden="true" />
            Back to Inbox
          </a>
          <div className="flex items-center gap-2 flex-wrap">
            <h3 className="m-0 text-lg font-semibold text-[var(--pc-text)]">{ticket.subject}</h3>
            <Badge label={ticket.status.replace(/_/g, " ")} tone={ticket.status} />
            <Badge label={ticket.kind} tone="default" />
          </div>
          <div className="flex items-center gap-3 text-xs text-[var(--pc-text-muted)] flex-wrap">
            <span>From: <strong className="text-[var(--pc-text)]">{ticket.owner_email || ticket.owner}</strong></span>
            {ticket.app_slug && <span>App: <code>{ticket.app_slug}</code></span>}
            {ticket.product && <span>Product: {ticket.product}</span>}
            <span>Email replies: {ticket.notify_email ? "on" : "opted out"}</span>
            {ticket.request_id && <code>{ticket.request_id}</code>}
          </div>
        </div>
        <div className="flex items-center gap-1.5 flex-wrap shrink-0" role="group" aria-label="Ticket status actions">
          {ticket.status === "open" && (
            <>
              <Button
                variant="secondary"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("waiting_on_user")}
              >
                Waiting on user
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("resolved")}
              >
                Resolve
              </Button>
              <Button
                variant="ghost"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("closed")}
              >
                Close
              </Button>
            </>
          )}
          {ticket.status === "waiting_on_user" && (
            <>
              <Button
                variant="secondary"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("open")}
              >
                Mark open
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("resolved")}
              >
                Resolve
              </Button>
              <Button
                variant="ghost"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("closed")}
              >
                Close
              </Button>
            </>
          )}
          {ticket.status === "resolved" && (
            <>
              <Button
                variant="secondary"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("open")}
              >
                Reopen
              </Button>
              <Button
                variant="ghost"
                size="sm"
                disabled={busy}
                onClick={() => void changeStatus("closed")}
              >
                Close
              </Button>
            </>
          )}
          {ticket.status === "closed" && (
            <Button
              variant="secondary"
              size="sm"
              disabled={busy}
              onClick={() => void changeStatus("open")}
            >
              Reopen
            </Button>
          )}
        </div>
      </div>

      {live && (
        <div className="grid grid-cols-2 sm:grid-cols-5 gap-3 rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3 text-xs">
          <div>
            <div className="text-[var(--pc-text-muted)]">Account role</div>
            <div className="font-medium text-[var(--pc-text)] capitalize">
              {live.account_role || "—"} {live.account_suspended ? "(suspended)" : ""}
            </div>
          </div>
          {live.account_limits && (
            <div>
              <div className="text-[var(--pc-text-muted)]">App limit</div>
              <div className="font-medium text-[var(--pc-text)]">
                {live.account_limits.apps_count} / {live.account_limits.app_limit}{" "}
                <span className="text-[var(--pc-text-muted)] font-normal">
                  ({live.account_limits.unfunded_app_limit}/{live.account_limits.funded_app_limit})
                </span>
              </div>
            </div>
          )}
          <div>
            <div className="text-[var(--pc-text-muted)]">Live app phase</div>
            <div className="font-medium text-[var(--pc-text)]">{live.app_phase || "—"}</div>
          </div>
          <div>
            <div className="text-[var(--pc-text-muted)]">Node</div>
            <div className="font-medium text-[var(--pc-text)]">{live.node_name || "—"}</div>
          </div>
          <div>
            <div className="text-[var(--pc-text-muted)]">Installed version</div>
            <div className="font-medium text-[var(--pc-text)]">{live.installed_version || "—"}</div>
          </div>
        </div>
      )}

      {ticket.diagnostics && Object.keys(ticket.diagnostics).length > 0 && (
        <details className="rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3 text-xs">
          <summary className="cursor-pointer font-medium text-[var(--pc-text)] select-none">
            Attached diagnostic metadata
          </summary>
          <pre className="mt-2 p-2.5 rounded bg-[var(--pc-surface)] border border-[var(--pc-border)] overflow-x-auto text-[11px] m-0">
            {JSON.stringify(ticket.diagnostics, null, 2)}
          </pre>
        </details>
      )}

      <div className="flex flex-col gap-3">
        {messages.map((m) => (
          <article
            key={m.id}
            className={`rounded-xl border p-4 flex flex-col gap-1.5 ${
              m.internal_note
                ? "border-[var(--pc-warn)]/40 bg-[var(--pc-warn-soft)]"
                : m.author_role === "admin"
                  ? "border-[var(--pc-accent)]/35 bg-[var(--pc-accent-soft)]/35"
                  : "border-[var(--pc-border)] bg-[var(--pc-surface)]"
            }`}
          >
            <div className="flex items-center justify-between gap-2 text-xs flex-wrap">
              <div className="flex items-center gap-2 flex-wrap">
                <span className="font-semibold text-[var(--pc-text)]">
                  {m.author_email || m.author} ({m.author_role})
                </span>
                {m.internal_note && (
                  <span className="pc-chip pc-chip--warn">
                    <Lock size={11} aria-hidden="true" />
                    Internal note
                  </span>
                )}
              </div>
              <span className="text-[var(--pc-text-muted)]">{formatDate(m.created)}</span>
            </div>
            <div className="text-sm text-[var(--pc-text)] whitespace-pre-wrap leading-relaxed">
              {m.body}
            </div>
          </article>
        ))}
      </div>

      <form
        className={`rounded-xl border p-4 flex flex-col gap-3 transition-colors ${
          internalNote
            ? "border-[var(--pc-warn)]/45 bg-[var(--pc-warn-soft)]/50"
            : "border-[var(--pc-border)] bg-[var(--pc-surface-subtle)]/50"
        }`}
        onSubmit={sendReply}
      >
        <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
          <div className="inline-flex rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface)] p-0.5 w-fit" role="group" aria-label="Reply visibility">
            <button
              type="button"
              aria-pressed={!internalNote}
              onClick={() => setInternalNote(false)}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-xs font-medium cursor-pointer transition-colors border-0 ${
                !internalNote
                  ? "bg-[var(--pc-accent-soft)] text-[var(--pc-accent)]"
                  : "bg-transparent text-[var(--pc-text-muted)] hover:text-[var(--pc-text)]"
              }`}
            >
              <MessageSquare size={13} aria-hidden="true" />
              Public reply
            </button>
            <button
              type="button"
              aria-pressed={internalNote}
              onClick={() => setInternalNote(true)}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-xs font-medium cursor-pointer transition-colors border-0 ${
                internalNote
                  ? "bg-[var(--pc-warn-soft)] text-[var(--pc-warn)]"
                  : "bg-transparent text-[var(--pc-text-muted)] hover:text-[var(--pc-text)]"
              }`}
            >
              <Lock size={13} aria-hidden="true" />
              Internal note
            </button>
          </div>
          <span className="text-xs text-[var(--pc-text-muted)]">
            {internalNote
              ? "Private to admins and AI agents — never shown or emailed to the customer."
              : ticket.notify_email
                ? `Visible to the customer and emailed to ${ticket.owner_email || ticket.owner}.`
                : "Visible to the customer in Drop (customer opted out of email notifications)."}
          </span>
        </div>

        <textarea
          rows={4}
          maxLength={10000}
          value={reply}
          onChange={(e) => setReply(e.target.value)}
          placeholder={internalNote ? "Write a private internal note for admins or AI agents…" : "Write a public reply to the customer…"}
          className="font-sans! bg-[var(--pc-surface)]!"
        />

        {notice && (
          <p role="status" className="text-xs text-[var(--pc-accent)] m-0">
            {notice}
          </p>
        )}
        {error && (
          <p role="alert" className="error m-0">
            {error}
          </p>
        )}

        <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
          <div className="flex items-center gap-2 flex-wrap">
            <Button type="submit" variant="primary" size="sm" disabled={busy || !reply.trim()}>
              {internalNote ? <Lock size={13} aria-hidden="true" /> : <Send size={13} aria-hidden="true" />}
              {busy ? "Saving…" : internalNote ? "Save internal note" : "Send public reply"}
            </Button>
            {!internalNote && ticket.status !== "resolved" && ticket.status !== "closed" && (
              <Button
                type="button"
                variant="secondary"
                size="sm"
                disabled={busy || !reply.trim()}
                onClick={() => void postReply("resolved")}
              >
                <CheckCircle2 size={13} aria-hidden="true" />
                Send &amp; resolve
              </Button>
            )}
          </div>
          <label className="inline-flex items-center gap-2 text-xs text-[var(--pc-text-muted)]">
            <span className="shrink-0">After sending:</span>
            <select
              aria-label="Status after reply"
              value={nextStatus}
              onChange={(e) => setNextStatus(e.target.value as SupportStatus | "")}
              className="text-xs w-auto min-w-[11.5rem] bg-[var(--pc-surface)]!"
            >
              <option value="">{autoStatusHint}</option>
              <option value="open">Keep Open</option>
              <option value="waiting_on_user">Set Waiting on user</option>
              <option value="resolved">Set Resolved</option>
              <option value="closed">Set Closed</option>
            </select>
          </label>
        </div>
      </form>
    </div>
  );
}

function IncidentsPanel() {
  const [incidents, setIncidents] = useState<Incident[]>([]);
  const [summary, setSummary] = useState<IncidentSummary | null>(null);
  const [statusFilter, setStatusFilter] = useState<string>("open");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [busyId, setBusyId] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await dropApi.listIncidents({
        status: statusFilter || undefined,
        limit: 100,
      });
      setIncidents(res.incidents);
      setSummary(res.summary);
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, [statusFilter]);

  useEffect(() => {
    void load();
  }, [load]);

  const setStatus = async (id: string, status: IncidentStatus) => {
    setBusyId(id);
    setError("");
    try {
      await dropApi.updateIncident(id, status);
      window.dispatchEvent(new Event("drop-badges-changed"));
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusyId("");
    }
  };

  return (
    <div className="flex flex-col gap-4">
      {summary && (
        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2.5">
          {[
            { label: "Open incidents", value: summary.open, alert: summary.open > 0 },
            { label: "Critical", value: summary.critical, alert: summary.critical > 0 },
            { label: "Offline nodes", value: summary.offline_nodes, alert: summary.offline_nodes > 0 },
            { label: "Degraded apps", value: summary.degraded_apps, alert: summary.degraded_apps > 0 },
            { label: "App HTTP 5xx (24h)", value: summary.recent_http_5xx, alert: summary.recent_http_5xx > 0 },
          ].map((stat, idx) => (
            <div
              key={stat.label}
              className={`rounded-xl border p-3 ${
                idx === 4 ? "col-span-2 sm:col-span-1" : ""
              } ${
                stat.alert
                  ? "border-[var(--pc-danger)]/35 bg-[var(--pc-danger-soft)]"
                  : "border-[var(--pc-border)] bg-[var(--pc-surface-subtle)]"
              }`}
            >
              <div className="text-xs text-[var(--pc-text-muted)]">{stat.label}</div>
              <div className="text-xl font-semibold text-[var(--pc-text)] mt-0.5">
                {stat.value}
              </div>
            </div>
          ))}
        </div>
      )}

      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5 flex-wrap">
          {[
            { value: "open", label: `Open${summary ? ` (${summary.open})` : ""}` },
            { value: "acknowledged", label: `Acknowledged${summary ? ` (${summary.acknowledged})` : ""}` },
            { value: "resolved", label: `Resolved${summary ? ` (${summary.resolved})` : ""}` },
            { value: "", label: "All" },
          ].map((f) => (
            <button
              key={f.value}
              type="button"
              onClick={() => setStatusFilter(f.value)}
              className={`px-3 py-1.5 rounded-lg text-xs font-medium border cursor-pointer transition-colors ${
                statusFilter === f.value
                  ? "border-[var(--pc-accent)] bg-[var(--pc-accent-soft)] text-[var(--pc-accent)]"
                  : "border-[var(--pc-border)] bg-[var(--pc-surface)] text-[var(--pc-text-muted)]"
              }`}
            >
              {f.label}
            </button>
          ))}
        </div>
        <Button variant="ghost" size="sm" onClick={() => void load()}>
          <RefreshCw size={13} aria-hidden="true" />
          Refresh
        </Button>
      </div>

      {error && (
        <p role="alert" className="error m-0">
          {error}
        </p>
      )}

      {loading ? (
        <p className="text-sm text-[var(--pc-text-muted)] m-0">Loading incidents…</p>
      ) : incidents.length === 0 ? (
        <div className="rounded-xl border border-dashed border-[var(--pc-border-strong)] p-8 text-center flex flex-col items-center gap-2">
          <CheckCircle2 size={24} className="text-[var(--pc-success)]" aria-hidden="true" />
          <div className="text-sm font-medium text-[var(--pc-text)]">No matching incidents</div>
          <p className="text-xs text-[var(--pc-text-muted)] m-0 max-w-md">
            Drop monitors app phases, crash loops, lifecycle hooks, node heartbeats, failed jobs, control-plane 500s, and node HTTP 5xx counters automatically.
          </p>
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          {incidents.map((inc) => (
            <article
              key={inc.id}
              className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface)] p-4 flex flex-col gap-2.5"
            >
              <div className="flex flex-col sm:flex-row sm:items-start justify-between gap-3">
                <div className="flex flex-col gap-1 min-w-0 flex-1">
                  <div className="flex items-center gap-2 flex-wrap">
                    <AlertTriangle
                      size={15}
                      className={inc.severity === "critical" ? "text-[var(--pc-danger)] shrink-0" : "text-[var(--pc-warn)] shrink-0"}
                      aria-hidden="true"
                    />
                    <span className="text-sm font-semibold text-[var(--pc-text)]">{inc.summary}</span>
                    <Badge label={inc.severity} tone={inc.severity} />
                    <Badge label={inc.status} tone={inc.status} />
                    <code className="text-[11px]">{inc.kind}</code>
                  </div>
                  <div className="flex items-center gap-3 text-xs text-[var(--pc-text-muted)] flex-wrap">
                    {inc.app_slug && <span>App: <code>{inc.app_slug}</code></span>}
                    {inc.product && <span>Product: {inc.product} {inc.product_version}</span>}
                    {inc.node_name && <span>Node: <code>{inc.node_name}</code></span>}
                    <span>Count: {inc.count}</span>
                    <span>Last seen {formatDate(inc.last_seen)}</span>
                  </div>
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  {inc.status === "open" && (
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={busyId === inc.id}
                      onClick={() => void setStatus(inc.id, "acknowledged")}
                    >
                      Acknowledge
                    </Button>
                  )}
                  {inc.status !== "resolved" ? (
                    <Button
                      variant="primary"
                      size="sm"
                      disabled={busyId === inc.id}
                      onClick={() => void setStatus(inc.id, "resolved")}
                    >
                      Resolve
                    </Button>
                  ) : (
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={busyId === inc.id}
                      onClick={() => void setStatus(inc.id, "open")}
                    >
                      Reopen
                    </Button>
                  )}
                </div>
              </div>
              {inc.detail && Object.keys(inc.detail).length > 0 && (
                <details className="text-xs">
                  <summary className="cursor-pointer text-[var(--pc-text-muted)] select-none">
                    Technical details
                  </summary>
                  <pre className="mt-2 p-2.5 rounded bg-[var(--pc-surface-subtle)] border border-[var(--pc-border)] overflow-x-auto text-[11px] m-0">
                    {JSON.stringify(inc.detail, null, 2)}
                  </pre>
                </details>
              )}
            </article>
          ))}
        </div>
      )}
    </div>
  );
}

function WakeAndWebhookPanel() {
  const [wakeStatus, setWakeStatus] = useState<WakeStatus | null>(null);
  const [minted, setMinted] = useState<WakeTokenResult | null>(null);
  const [webhook, setWebhook] = useState<WakeWebhookStatus | null>(null);
  const [whEnabled, setWhEnabled] = useState(false);
  const [whUrl, setWhUrl] = useState("");
  const [whSecret, setWhSecret] = useState("");
  const [whTopics, setWhTopics] = useState<string[]>(["support", "incidents"]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const load = useCallback(async () => {
    setError("");
    try {
      const [ws, wh] = await Promise.all([
        dropApi.getWakeStatus(),
        dropApi.getWakeWebhook(),
      ]);
      setWakeStatus(ws);
      setWebhook(wh);
      setWhEnabled(wh.enabled);
      setWhTopics(wh.topics.length > 0 ? wh.topics : ["support", "incidents"]);
    } catch (e) {
      setError(message(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const mint = async (rotate: boolean) => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.mintWakeToken({
        rotate,
        topics: ["support", "incidents"],
      });
      setMinted(res);
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const ringTest = async () => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.testWake("support");
      setNotice(`Test ring sent on topic "support" (seq ${res.seq}, ${res.subscribers} active subscriber(s)).`);
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const saveWebhook = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.setWakeWebhook({
        enabled: whEnabled,
        url: whUrl.trim() ? whUrl.trim() : undefined,
        secret: whSecret.trim() ? whSecret.trim() : undefined,
        topics: whTopics,
      });
      setWebhook(res);
      setWhUrl("");
      setWhSecret("");
      setNotice("Outbound wake webhook updated.");
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };

  const pingWebhook = async () => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await dropApi.testWakeWebhook("support");
      setNotice(
        res.ok
          ? `Webhook test ping succeeded (HTTP ${res.status_code}).`
          : `Webhook test ping failed: ${res.error || `HTTP ${res.status_code}`}`,
      );
      await load();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };

  const origin = wakeStatus?.wake_host ? `https://${wakeStatus.wake_host}` : location.origin;
  const watchCmd = minted
    ? `drop watch --url ${origin} --wake-token '${minted.token}' --topic support,incidents --runner claude`
    : `drop watch --url ${origin} --wake-token '<TOKEN>' --topic support,incidents --runner claude`;

  const toggleTopic = (t: string) => {
    setWhTopics((prev) =>
      prev.includes(t) ? prev.filter((x) => x !== t) : [...prev, t],
    );
  };

  return (
    <div className="flex flex-col gap-5">
      {notice && (
        <p role="status" className="text-xs text-[var(--pc-accent)] m-0">
          {notice}
        </p>
      )}
      {error && (
        <p role="alert" className="error m-0">
          {error}
        </p>
      )}

      {/* SSE Doorbell */}
      <section className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface)] p-4 flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-2 flex-wrap">
            <Bell size={16} className="text-[var(--pc-accent)] shrink-0" aria-hidden="true" />
            <h3 className="m-0 text-base font-semibold">SSE Doorbell</h3>
            <span className="pc-chip pc-chip--neutral font-mono">wake_stream_v1</span>
          </div>
          <p className="text-xs text-[var(--pc-text-muted)] m-0 leading-relaxed">
            Wakes local agents immediately on new support tickets or platform incidents without polling. Sends opaque sequence numbers only — agents read details via Drop MCP.
          </p>
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          <Button variant="primary" size="sm" disabled={busy} onClick={() => void mint(false)}>
            <KeyRound size={13} aria-hidden="true" />
            Mint token
          </Button>
          <Button variant="secondary" size="sm" disabled={busy} onClick={() => void ringTest()}>
            Send test ring
          </Button>
          <Button variant="secondary" size="sm" disabled={busy} onClick={() => void mint(true)}>
            Rotate key
          </Button>
        </div>

        {wakeStatus && (
          <div className="rounded-lg bg-[var(--pc-surface-subtle)] p-3 border border-[var(--pc-border)] flex flex-col gap-3 text-xs">
            <div>
              <div className="text-[var(--pc-text-muted)]">Endpoint</div>
              <code className="block text-xs mt-0.5 break-all">{wakeStatus.wake_path}</code>
            </div>
            <div className="grid grid-cols-3 gap-2 pt-2.5 border-t border-[var(--pc-border)]">
              <div>
                <div className="text-[var(--pc-text-muted)]">Subscribers</div>
                <div className="font-semibold text-[var(--pc-text)] mt-0.5">{wakeStatus.subscribers_total}</div>
              </div>
              <div>
                <div className="text-[var(--pc-text-muted)]">Mode</div>
                <div className="font-medium text-[var(--pc-text)] mt-0.5">{wakeStatus.mode}</div>
              </div>
              <div>
                <div className="text-[var(--pc-text-muted)]">Active topics</div>
                <div className="font-medium text-[var(--pc-text)] mt-0.5">
                  {wakeStatus.connected_topics.length > 0 ? wakeStatus.connected_topics.join(", ") : "None"}
                </div>
              </div>
            </div>
          </div>
        )}

        {minted && (
          <div className="rounded-lg border border-[var(--pc-accent)]/40 bg-[var(--pc-accent-soft)]/35 p-3 flex flex-col gap-2.5 text-xs">
            <div className="font-semibold text-[var(--pc-text)]">
              Admin wake token (shown once — copy now)
            </div>
            <div className="flex flex-col sm:flex-row sm:items-center gap-2">
              <code className="flex-1 break-all bg-[var(--pc-surface)] p-2 rounded border border-[var(--pc-border)]">
                {minted.token}
              </code>
              <CopyButton text={minted.token} />
            </div>
            <div className="font-medium text-[var(--pc-text-muted)]">Run local agent watcher:</div>
            <div className="flex flex-col sm:flex-row sm:items-center gap-2">
              <code className="flex-1 break-all bg-[var(--pc-surface)] p-2 rounded border border-[var(--pc-border)]">
                {watchCmd}
              </code>
              <CopyButton text={watchCmd} />
            </div>
          </div>
        )}
      </section>

      {/* Outbound Wake Webhook */}
      <section className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface)] p-4 flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2 min-w-0">
              <Webhook size={16} className="text-[var(--pc-accent)] shrink-0" aria-hidden="true" />
              <h3 className="m-0 text-base font-semibold">Outbound Wake Webhook</h3>
            </div>
            {webhook && (
              <span className={`pc-chip ${webhook.enabled ? "pc-chip--accent" : "pc-chip--neutral"}`}>
                {webhook.enabled ? "Enabled" : "Disabled"}
              </span>
            )}
          </div>
          <p className="text-xs text-[var(--pc-text-muted)] m-0 leading-relaxed">
            Push minimal metadata-only wake events to a cloud agent routine or automation webhook (SSRF-protected HTTPS only; secrets stay out of SQLite and MCP).
          </p>
        </div>

        {webhook && (webhook.receiver_host || webhook.secret_configured || webhook.last_delivery_at || webhook.last_error) && (
          <div className="text-xs text-[var(--pc-text-muted)] flex items-center gap-x-4 gap-y-1 flex-wrap">
            {webhook.receiver_host && <span>Receiver: <code>{webhook.receiver_host}</code></span>}
            <span>Secret: {webhook.secret_configured ? "Configured" : "None"}</span>
            {webhook.last_delivery_at && (
              <span>Last delivery: HTTP {webhook.last_status || "?"} ({formatDate(webhook.last_delivery_at)})</span>
            )}
            {webhook.last_error && <span className="text-[var(--pc-danger)]">Last error: {webhook.last_error}</span>}
          </div>
        )}

        <form className="flex flex-col gap-3.5" onSubmit={saveWebhook}>
          <div className="flex items-center justify-between gap-3 rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] px-3 py-2.5">
            <span className="text-xs font-medium text-[var(--pc-text)]">
              Enable outbound wake webhook
            </span>
            <Switch
              checked={whEnabled}
              onCheckedChange={setWhEnabled}
              aria-label="Enable outbound wake webhook"
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label>
              <span className="text-xs text-[var(--pc-text-muted)]">
                HTTPS Webhook URL {webhook?.url_configured ? "(blank keeps current)" : ""}
              </span>
              <input
                type="url"
                value={whUrl}
                onChange={(e) => setWhUrl(e.target.value)}
                placeholder="https://agent.example.com/wake"
              />
            </label>
            <label>
              <span className="text-xs text-[var(--pc-text-muted)]">
                Signing / Bearer Secret {webhook?.secret_configured ? "(blank keeps current)" : "(optional)"}
              </span>
              <input
                type="password"
                autoComplete="new-password"
                value={whSecret}
                onChange={(e) => setWhSecret(e.target.value)}
                placeholder="Optional shared secret"
              />
            </label>
          </div>

          <div className="flex items-center gap-3 text-xs flex-wrap">
            <span className="text-[var(--pc-text-muted)] font-medium">Topics:</span>
            {["support", "incidents"].map((t) => (
              <div key={t} className="inline-flex items-center gap-1.5">
                <input
                  id={`wh-topic-${t}`}
                  type="checkbox"
                  checked={whTopics.includes(t)}
                  onChange={() => toggleTopic(t)}
                />
                <label htmlFor={`wh-topic-${t}`} className="inline! font-normal! cursor-pointer">
                  <code>{t}</code>
                </label>
              </div>
            ))}
          </div>

          <div className="flex items-center gap-2 flex-wrap pt-1">
            <Button type="submit" variant="primary" size="sm" disabled={busy}>
              Save webhook settings
            </Button>
            {webhook?.url_configured && (
              <Button type="button" variant="secondary" size="sm" disabled={busy} onClick={() => void pingWebhook()}>
                Send test ping
              </Button>
            )}
          </div>
        </form>
      </section>
    </div>
  );
}

export default function AdminSupport({
  hash,
  initialTab = "tickets",
}: {
  hash: string;
  initialTab?: AdminSupportTab;
}) {
  const ticketId = adminSupportTicketFromHash(hash);
  const [tab, setTab] = useState<AdminSupportTab>(initialTab);
  const [tickets, setTickets] = useState<SupportTicket[]>([]);
  const [counts, setCounts] = useState<SupportCounts>({
    open: 0,
    waiting_on_user: 0,
    resolved: 0,
    closed: 0,
  });
  const [statusFilter, setStatusFilter] = useState<string>("open");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    setTab(initialTab);
  }, [initialTab]);

  const loadTickets = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await dropApi.listSupportTickets({
        all: true,
        status: statusFilter || undefined,
        limit: 100,
      });
      setTickets(res.tickets);
      setCounts(res.counts);
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, [statusFilter]);

  useEffect(() => {
    if (!ticketId && tab === "tickets") {
      void loadTickets();
    }
  }, [ticketId, tab, loadTickets]);

  return (
    <section className="panel flex flex-col gap-5" aria-labelledby="admin-support-title">
      <div className="flex flex-col gap-1">
        <div className="flex items-center gap-2">
          {tab === "incidents" ? (
            <Activity size={18} className="text-[var(--pc-accent)]" aria-hidden="true" />
          ) : (
            <LifeBuoy size={18} className="text-[var(--pc-accent)]" aria-hidden="true" />
          )}
          <h2 id="admin-support-title" className="m-0">
            Support &amp; Platform Health
          </h2>
        </div>
        <p className="text-sm text-[var(--pc-text-muted)] m-0">
          Customer bug reports, platform incidents, and agent wake notifications.
        </p>
      </div>

      <div className="pc-tabs-list" role="tablist" aria-label="Support and platform health sections">
        {[
          { id: "tickets" as const, label: `Tickets (${counts.open})`, href: viewHashes["admin-support"] },
          { id: "incidents" as const, label: "Incidents", href: viewHashes["admin-incidents"] },
          { id: "wake" as const, label: "Agent Wake", href: "" },
        ].map((item) => {
          const active = tab === item.id && !ticketId;
          return (
            <button
              key={item.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => {
                setTab(item.id);
                if (item.href && location.hash !== item.href) {
                  location.hash = item.href;
                }
              }}
              className="pc-tabs-tab"
            >
              {item.label}
            </button>
          );
        })}
      </div>

      {ticketId ? (
        <AdminTicketDetail ticketId={ticketId} />
      ) : tab === "incidents" ? (
        <IncidentsPanel />
      ) : tab === "wake" ? (
        <WakeAndWebhookPanel />
      ) : (
        <div className="flex flex-col gap-4">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-1.5 flex-wrap">
              {[
                { value: "open", label: `Open (${counts.open})` },
                { value: "waiting_on_user", label: `Waiting on user (${counts.waiting_on_user})` },
                { value: "resolved", label: `Resolved (${counts.resolved})` },
                { value: "closed", label: `Closed (${counts.closed})` },
                { value: "", label: "All" },
              ].map((f) => (
                <button
                  key={f.value}
                  type="button"
                  onClick={() => setStatusFilter(f.value)}
                  className={`px-3 py-1.5 rounded-lg text-xs font-medium border cursor-pointer transition-colors ${
                    statusFilter === f.value
                      ? "border-[var(--pc-accent)] bg-[var(--pc-accent-soft)] text-[var(--pc-accent)]"
                      : "border-[var(--pc-border)] bg-[var(--pc-surface)] text-[var(--pc-text-muted)]"
                  }`}
                >
                  {f.label}
                </button>
              ))}
            </div>
            <Button variant="ghost" size="sm" onClick={() => void loadTickets()}>
              <RefreshCw size={13} aria-hidden="true" />
              Refresh
            </Button>
          </div>

          {error && (
            <p role="alert" className="error m-0">
              {error}
            </p>
          )}

          {loading ? (
            <p className="text-sm text-[var(--pc-text-muted)] m-0">Loading support inbox…</p>
          ) : tickets.length === 0 ? (
            <div className="rounded-xl border border-dashed border-[var(--pc-border-strong)] p-8 text-center text-sm text-[var(--pc-text-muted)]">
              No tickets in this queue.
            </div>
          ) : (
            <div className="divide-y divide-[var(--pc-border)] rounded-xl border border-[var(--pc-border)] overflow-hidden">
              {tickets.map((t) => (
                <a
                  key={t.id}
                  href={adminSupportTicketHash(t.id)}
                  className="block p-4 bg-[var(--pc-surface)] hover:bg-[var(--pc-surface-subtle)] transition-colors no-underline"
                >
                  <div className="flex flex-col gap-1.5 min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-sm font-medium text-[var(--pc-text)]">{t.subject}</span>
                      <Badge label={t.status.replace(/_/g, " ")} tone={t.status} />
                      <Badge label={t.kind} tone="default" />
                    </div>
                    <div className="flex items-center gap-3 text-xs text-[var(--pc-text-muted)] flex-wrap">
                      <span>{t.owner_email || t.owner}</span>
                      {t.app_slug && <span>App: <code>{t.app_slug}</code></span>}
                      {t.product && <span>{t.product}</span>}
                      <span className="inline-flex items-center gap-1">
                        <MessageSquare size={12} aria-hidden="true" />
                        {t.message_count}
                      </span>
                      <span>Updated {formatDate(t.updated)}</span>
                    </div>
                  </div>
                </a>
              ))}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
