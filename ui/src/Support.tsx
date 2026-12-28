import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  ArrowLeft,
  BarChart3,
  Bug,
  CheckCircle2,
  HelpCircle,
  LifeBuoy,
  Mail,
  MessageSquare,
  Plus,
  Send,
  ShieldCheck,
  Sparkles,
  Wallet,
} from "lucide-react";
import { api } from "./api";
import { formatDate } from "./Apps";
import { useLiveRefresh } from "./liveRefresh";
import {
  dropApi,
  type App,
  type BillingMode,
  type SupportCounts,
  type SupportKind,
  type SupportMessage,
  type SupportStatus,
  type SupportTicket,
} from "./dropApi";
import { message } from "./errors";
import { Button, Switch } from "./components/ui/primitives";
import Help from "./Help";
import SupportThread from "./SupportThread";
import { helpIds, PageExplainer } from "./HideHelp";
import {
  appHash,
  supportNewHash,
  supportRouteFromHash,
  supportTicketHash,
  viewHashes,
} from "./routes";

const kindMeta: Record<SupportKind, { label: string; short: string }> = {
  bug: { label: "Bug report", short: "Bug report" },
  help: { label: "Question / Help", short: "Help" },
  billing: { label: "Billing & account", short: "Billing" },
  feature: { label: "Feature request", short: "Feature" },
};

function kindMetaFor(kind: SupportKind, metered: boolean): { label: string; short: string } {
  if (metered && kind === "billing") {
    return { label: "Quota & usage", short: "Quota & usage" };
  }
  return kindMeta[kind] || { label: kind, short: kind };
}

const statusLabels: Record<SupportStatus, string> = {
  open: "Open",
  waiting_on_user: "Waiting on you",
  resolved: "Resolved",
  closed: "Closed",
};

function StatusBadge({ status }: { status: SupportStatus }) {
  const tone =
    status === "open"
      ? "pc-chip--warn"
      : status === "waiting_on_user"
        ? "pc-chip--accent"
        : status === "resolved"
          ? "pc-chip--info"
          : "pc-chip--neutral";
  return <span className={`pc-chip ${tone}`}>{statusLabels[status] || status}</span>;
}

function KindIcon({ kind, metered = false }: { kind: SupportKind; metered?: boolean }) {
  switch (kind) {
    case "bug":
      return <Bug size={15} className="shrink-0" aria-hidden="true" />;
    case "billing":
      return metered ? (
        <BarChart3 size={15} className="shrink-0" aria-hidden="true" />
      ) : (
        <Wallet size={15} className="shrink-0" aria-hidden="true" />
      );
    case "feature":
      return <Sparkles size={15} className="shrink-0" aria-hidden="true" />;
    default:
      return <HelpCircle size={15} className="shrink-0" aria-hidden="true" />;
  }
}

function NewTicketForm({
  initialApp,
  initialKind,
  initialRequestId,
  initialSource,
  initialSubject,
  metered = false,
  onCreated,
}: {
  initialApp: string;
  initialKind: string;
  initialRequestId: string;
  initialSource: string;
  initialSubject: string;
  metered?: boolean;
  onCreated: (id: string) => void;
}) {
  const [apps, setApps] = useState<App[]>([]);
  const [kind, setKind] = useState<SupportKind>(
    (["bug", "help", "billing", "feature"].includes(initialKind)
      ? initialKind
      : "bug") as SupportKind,
  );
  const [selectedApp, setSelectedApp] = useState(initialApp);
  const [subject, setSubject] = useState(initialSubject);
  const [body, setBody] = useState("");
  const [requestId, setRequestId] = useState(initialRequestId);
  const [includeDiag, setIncludeDiag] = useState(true);
  const [notifyEmail, setNotifyEmail] = useState(true);
  const [diagPreview, setDiagPreview] = useState<Record<string, unknown> | null>(null);
  const [diagLoading, setDiagLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (["bug", "help", "billing", "feature"].includes(initialKind)) {
      setKind(initialKind as SupportKind);
    }
  }, [initialKind]);

  useEffect(() => {
    if (initialSubject) setSubject(initialSubject);
  }, [initialSubject]);

  useEffect(() => {
    let active = true;
    dropApi
      .listApps()
      .then((res) => {
        if (!active) return;
        setApps(res.apps);
        if (initialApp) {
          const match = res.apps.find((a) => a.id === initialApp || a.slug === initialApp);
          if (match) setSelectedApp(match.id);
        }
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [initialApp]);

  useEffect(() => {
    if (!includeDiag) {
      setDiagPreview(null);
      return;
    }
    let active = true;
    setDiagLoading(true);
    dropApi
      .getSupportDiagnostics(selectedApp, requestId.trim())
      .then((res) => {
        if (active) setDiagPreview(res.diagnostics);
      })
      .catch(() => {
        if (active) setDiagPreview(null);
      })
      .finally(() => {
        if (active) setDiagLoading(false);
      });
    return () => {
      active = false;
    };
  }, [includeDiag, selectedApp, requestId]);

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const res = await dropApi.createSupportTicket({
        kind,
        subject: subject.trim(),
        body: body.trim(),
        app: selectedApp || undefined,
        include_diagnostics: includeDiag,
        notify_email: notifyEmail,
        request_id: requestId.trim() || undefined,
        client_context: {
          route: location.hash || "#/support/new",
          viewport: `${window.innerWidth}x${window.innerHeight}`,
          source: initialSource || (initialApp ? "app" : "drop"),
        },
      });
      window.dispatchEvent(new Event("drop-badges-changed"));
      onCreated(res.ticket.id);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const isBuilderRoleRequest =
    initialSource === "enterprise_builder" || /builder role/i.test(subject);
  const isEnterpriseFlowRequest =
    !isBuilderRoleRequest &&
    (initialSource === "enterprise_flow" ||
      initialSource === "developer_flow" ||
      /enterprise trial|pocketcontext flow/i.test(subject));

  return (
    <section className="panel flex flex-col gap-5" aria-labelledby="support-new-title">
      <div className="flex flex-col gap-1.5">
        <a
          href={
            isBuilderRoleRequest || isEnterpriseFlowRequest
              ? viewHashes.developer
              : viewHashes.support
          }
          className="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--pc-text-muted)] hover:text-[var(--pc-text)] no-underline w-fit"
        >
          <ArrowLeft size={13} aria-hidden="true" />
          {isBuilderRoleRequest
            ? "Back to Flow & Builder"
            : isEnterpriseFlowRequest
              ? "Back to Flow & Enterprise"
              : "Back to Support"}
        </a>
        <h2 id="support-new-title" className="m-0">
          {isBuilderRoleRequest
            ? "Request Builder role (PocketContext Flow)"
            : isEnterpriseFlowRequest
              ? "Request a Drop Enterprise trial (PocketContext Flow)"
              : "Report a bug or ask for help"}
        </h2>
        <p className="text-sm text-[var(--pc-text-muted)] m-0">
          {isBuilderRoleRequest
            ? "Ask your Drop Enterprise Admins to grant your account the Builder role so you can deploy custom Flow automations."
            : isEnterpriseFlowRequest
              ? "Tell us about your team and the n8n automations you want to replace so we can spin up your dedicated company.pocketcontext.com trial."
              : "For Drop and any of your PocketContext apps."}
        </p>
      </div>

      {isBuilderRoleRequest && (
        <div className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3.5 text-xs sm:text-sm text-[var(--pc-text-muted)] space-y-1.5">
          <strong className="block text-[var(--pc-text)]">
            Include in your request to Admins:
          </strong>
          <ul className="m-0 pl-4 list-disc space-y-1">
            <li>Which internal workflow or n8n automation you want to build with PocketContext Flow.</li>
            <li>Which tools/APIs it will connect to (for example Forms, Slack, CRM, or ERP).</li>
          </ul>
        </div>
      )}

      {isEnterpriseFlowRequest && (
        <div className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3.5 text-xs sm:text-sm text-[var(--pc-text-muted)] space-y-1.5">
          <strong className="block text-[var(--pc-text)]">
            What helps us set up your trial quickly:
          </strong>
          <ul className="m-0 pl-4 list-disc space-y-1">
            <li>
              Your company email domain (for example <code>@yourcompany.com</code>) for your dedicated <code>company.pocketcontext.com</code> sandbox.
            </li>
            <li>
              1–3 automations you currently run in n8n, Make, or Zapier that you’d like to test on Flow.
            </li>
            <li>
              Roughly how many teammates (Users &amp; Builders) will try the sandbox.
            </li>
          </ul>
        </div>
      )}

      <form className="flex flex-col gap-4" onSubmit={submit}>
        <div className="flex flex-col gap-2" role="group" aria-label="Ticket category">
          <span className="text-xs font-medium text-[var(--pc-text-muted)]">
            Topic
          </span>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
            {(Object.keys(kindMeta) as SupportKind[]).map((k) => {
              const active = kind === k;
              return (
                <button
                  key={k}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setKind(k)}
                  className={`flex items-center justify-center gap-2 px-3 py-2.5 rounded-lg border text-sm font-medium whitespace-nowrap transition-colors cursor-pointer ${
                    active
                      ? "border-[var(--pc-accent)] bg-[var(--pc-accent-soft)] text-[var(--pc-accent)]"
                      : "border-[var(--pc-border)] bg-[var(--pc-surface)] text-[var(--pc-text)] hover:bg-[var(--pc-surface-subtle)]"
                  }`}
                >
                  <KindIcon kind={k} metered={metered} />
                  <span>{kindMetaFor(k, metered).short}</span>
                </button>
              );
            })}
          </div>
        </div>

        <label>
          <span className="text-xs font-medium text-[var(--pc-text-muted)]">
            App (optional)
          </span>
          <select
            value={selectedApp}
            onChange={(e) => setSelectedApp(e.target.value)}
          >
            <option value="">Drop platform / General</option>
            {apps.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name} ({a.slug}){a.product ? ` · ${a.product}` : ""}
              </option>
            ))}
          </select>
        </label>

        <label>
          <span className="text-xs font-medium text-[var(--pc-text-muted)]">
            Summary
          </span>
          <input
            required
            maxLength={200}
            value={subject}
            onChange={(e) => setSubject(e.target.value)}
            placeholder="Short summary of the issue"
          />
        </label>

        <label>
          <span className="text-xs font-medium text-[var(--pc-text-muted)]">
            Details
          </span>
          <textarea
            required
            rows={5}
            maxLength={10000}
            value={body}
            onChange={(e) => setBody(e.target.value)}
            placeholder={
              isEnterpriseFlowRequest
                ? "Example: Domain @acme.com. We want to replace 3 n8n workflows (lead triage, daily sales digest, CRM sync) with ~4 teammates testing."
                : kind === "billing" && /limit/i.test(subject)
                  ? "How many apps or what limit do you need, and what will you run?"
                  : "What were you trying to do, and what happened instead?"
            }
            className="font-sans!"
          />
        </label>

        {initialRequestId && (
          <label>
            <span className="text-xs font-medium text-[var(--pc-text-muted)]">
              Error reference ID
            </span>
            <input
              value={requestId}
              onChange={(e) => setRequestId(e.target.value)}
              maxLength={64}
              className="font-mono text-sm"
            />
          </label>
        )}

        <div className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] divide-y divide-[var(--pc-border)]">
          <div className="flex flex-col gap-3 p-3.5">
            <div className="flex items-center justify-between gap-3">
              <div className="flex items-start gap-2.5 min-w-0">
                <ShieldCheck size={16} className="text-[var(--pc-accent)] shrink-0 mt-0.5" aria-hidden="true" />
                <div className="min-w-0">
                  <div className="text-sm font-medium text-[var(--pc-text)] inline-flex items-center">
                    Attach technical diagnostics <Help topic="diagnostics" />
                  </div>
                  <div className="text-xs text-[var(--pc-text-muted)]">
                    App version, status, and event names only. Never secrets or private data.
                  </div>
                </div>
              </div>
              <Switch
                checked={includeDiag}
                onCheckedChange={setIncludeDiag}
                aria-label="Attach technical diagnostics"
              />
            </div>

            {includeDiag && (
              <details className="text-xs">
                <summary className="cursor-pointer text-[var(--pc-accent)] font-medium select-none">
                  {diagLoading ? "Loading diagnostic preview…" : "Preview exact diagnostic metadata"}
                </summary>
                <div className="flex flex-col gap-2.5 mt-2">
                  {!initialRequestId && (
                    <label>
                      <span className="text-[11px] font-medium text-[var(--pc-text-muted)]">
                        Error reference ID (optional)
                      </span>
                      <input
                        value={requestId}
                        onChange={(e) => setRequestId(e.target.value)}
                        placeholder="e.g. req_abc123…"
                        maxLength={64}
                        className="font-mono text-xs"
                      />
                    </label>
                  )}
                  <pre className="p-3 rounded-lg bg-[var(--pc-surface)] border border-[var(--pc-border)] overflow-x-auto text-[11px] leading-relaxed m-0">
                    {diagPreview ? JSON.stringify(diagPreview, null, 2) : "{}"}
                  </pre>
                </div>
              </details>
            )}
          </div>

          <div className="p-3.5 flex items-center justify-between gap-3">
            <div className="flex items-start gap-2.5 min-w-0">
              <Mail size={16} className="text-[var(--pc-accent)] shrink-0 mt-0.5" aria-hidden="true" />
              <div className="min-w-0">
                <div className="text-sm font-medium text-[var(--pc-text)]">
                  Email me when there is a reply
                </div>
                <div className="text-xs text-[var(--pc-text-muted)]">
                  You can turn this off anytime on the ticket page.
                </div>
              </div>
            </div>
            <Switch
              checked={notifyEmail}
              onCheckedChange={setNotifyEmail}
              aria-label="Email me when there is a reply"
            />
          </div>
        </div>

        {error && (
          <p role="alert" className="error m-0">
            {error}
          </p>
        )}

        <div className="flex items-center gap-2 pt-1">
          <Button type="submit" variant="primary" disabled={busy || !subject.trim() || !body.trim()}>
            <Send size={14} aria-hidden="true" />
            {busy ? "Sending…" : "Submit ticket"}
          </Button>
          <a href={viewHashes.support} className="pc-btn pc-btn--ghost no-underline">
            Cancel
          </a>
        </div>
      </form>
    </section>
  );
}

function TicketThread({ ticketId, metered = false }: { ticketId: string; metered?: boolean }) {
  const [ticket, setTicket] = useState<SupportTicket | null>(null);
  const [messages, setMessages] = useState<SupportMessage[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [reply, setReply] = useState("");
  const [busy, setBusy] = useState(false);
  const loadedTicketRef = useRef("");

  const load = useCallback(async (silent = false) => {
    if (!silent || loadedTicketRef.current !== ticketId) {
      setLoading(true);
    }
    setError("");
    try {
      const res = await dropApi.getSupportTicket(ticketId);
      setTicket(res.ticket);
      setMessages(res.messages);
      loadedTicketRef.current = ticketId;
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, [ticketId]);

  useEffect(() => {
    void load();
  }, [load]);

  useLiveRefresh({
    subscriptionKey: `support-ticket:${ticketId}`,
    subscribe: (notify) => api.watchCustomTopic("drop_support", notify),
    onRefresh: () => load(true),
    debounceMs: 300,
    pollMs: 30_000,
  });

  const sendReply = async (event: FormEvent) => {
    event.preventDefault();
    if (!reply.trim()) return;
    setBusy(true);
    setError("");
    try {
      const res = await dropApi.replySupportTicket({
        ticket: ticketId,
        body: reply.trim(),
      });
      setTicket(res.ticket);
      setMessages((prev) => [...prev, res.message]);
      setReply("");
      window.dispatchEvent(new Event("drop-badges-changed"));
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const toggleEmail = async (next: boolean) => {
    if (!ticket) return;
    setBusy(true);
    try {
      const res = await dropApi.updateSupportTicket({ ticket: ticket.id, notify_email: next });
      setTicket(res.ticket);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const toggleClose = async () => {
    if (!ticket) return;
    setBusy(true);
    try {
      const nextStatus: SupportStatus = ticket.status === "closed" ? "open" : "closed";
      const res = await dropApi.updateSupportTicket({ ticket: ticket.id, status: nextStatus });
      setTicket(res.ticket);
      window.dispatchEvent(new Event("drop-badges-changed"));
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  if (loading && !ticket) {
    return (
      <section className="panel">
        <p className="text-sm text-[var(--pc-text-muted)] m-0">Loading ticket…</p>
      </section>
    );
  }

  if (!ticket) {
    return (
      <section className="panel flex flex-col gap-2">
        <a href={viewHashes.support} className="text-xs text-[var(--pc-accent)] w-fit">
          ← Back to Support
        </a>
        <p role="alert" className="error m-0">
          {error || "Ticket not found."}
        </p>
      </section>
    );
  }

  return (
    <section className="panel flex flex-col gap-5" aria-labelledby="ticket-detail-title">
      <div className="flex items-start justify-between gap-3 flex-wrap">
        <div className="flex flex-col gap-1.5 min-w-0">
          <a
            href={viewHashes.support}
            className="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--pc-text-muted)] hover:text-[var(--pc-text)] no-underline w-fit"
          >
            <ArrowLeft size={13} aria-hidden="true" />
            All tickets
          </a>
          <div className="flex items-center gap-2 flex-wrap">
            <h2 id="ticket-detail-title" className="m-0">
              {ticket.subject}
            </h2>
            <StatusBadge status={ticket.status} />
          </div>
          <div className="flex items-center gap-3 text-xs text-[var(--pc-text-muted)] flex-wrap">
            <span className="inline-flex items-center gap-1">
              <KindIcon kind={ticket.kind} metered={metered} />
              {kindMetaFor(ticket.kind, metered).label}
            </span>
            {ticket.app && (
              <a href={appHash(ticket.app)} className="text-[var(--pc-accent)]">
                App: {ticket.app_name
                  ? (ticket.app_slug && ticket.app_name !== ticket.app_slug
                    ? `${ticket.app_name} (${ticket.app_slug})`
                    : ticket.app_name)
                  : (ticket.app_slug || ticket.app)}
              </a>
            )}
            <span>Opened {formatDate(ticket.created)}</span>
            {ticket.request_id && <code className="text-[11px]">{ticket.request_id}</code>}
          </div>
        </div>
        <div className="flex items-center gap-3 flex-wrap">
          <div className="flex items-center gap-2 text-xs text-[var(--pc-text-muted)]">
            <Switch
              checked={ticket.notify_email}
              onCheckedChange={toggleEmail}
              disabled={busy}
              aria-label="Email updates"
            />
            <span>Email replies</span>
          </div>
          <Button variant="secondary" size="sm" disabled={busy} onClick={toggleClose}>
            {ticket.status === "closed" ? "Reopen ticket" : "Close ticket"}
          </Button>
        </div>
      </div>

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

      <SupportThread messages={messages} perspective="user" />

      <form className="flex flex-col gap-3 pt-3 border-t border-[var(--pc-border)]" onSubmit={sendReply}>
        <label>
          <span className="text-xs font-medium text-[var(--pc-text-muted)]">Add a reply</span>
          <textarea
            rows={4}
            maxLength={10000}
            value={reply}
            onChange={(e) => setReply(e.target.value)}
            placeholder="Write a follow-up message…"
            className="font-sans!"
          />
        </label>
        {error && (
          <p role="alert" className="error m-0">
            {error}
          </p>
        )}
        <div>
          <Button type="submit" variant="primary" size="sm" disabled={busy || !reply.trim()}>
            <Send size={13} aria-hidden="true" />
            {busy ? "Sending…" : "Send reply"}
          </Button>
        </div>
      </form>
    </section>
  );
}

export default function Support({
  hash,
  billingMode,
}: {
  hash: string;
  billingMode?: BillingMode;
}) {
  const metered = billingMode === "metered";
  const route = supportRouteFromHash(hash);
  const [tickets, setTickets] = useState<SupportTicket[]>([]);
  const [counts, setCounts] = useState<SupportCounts>({
    open: 0,
    waiting_on_user: 0,
    resolved: 0,
    closed: 0,
  });
  const [statusFilter, setStatusFilter] = useState<string>("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const hasLoadedRef = useRef(false);

  const loadList = useCallback(async (silent = false) => {
    if (!silent || !hasLoadedRef.current) {
      setLoading(true);
    }
    setError("");
    try {
      const res = await dropApi.listSupportTickets({
        status: statusFilter || undefined,
        limit: 100,
      });
      setTickets(res.tickets);
      setCounts(res.counts);
      hasLoadedRef.current = true;
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, [statusFilter]);

  useEffect(() => {
    if (route.mode === "list") {
      void loadList();
    }
  }, [route.mode, loadList]);

  useLiveRefresh({
    enabled: route.mode === "list",
    subscriptionKey: "support-list",
    subscribe: (notify) => api.watchCustomTopic("drop_support", notify),
    onRefresh: () => loadList(true),
    debounceMs: 300,
    pollMs: 30_000,
  });

  if (route.mode === "new") {
    return (
      <NewTicketForm
        initialApp={route.app || ""}
        initialKind={route.kind || "bug"}
        initialRequestId={route.requestId || ""}
        initialSource={route.source || ""}
        initialSubject={route.subject || ""}
        metered={metered}
        onCreated={(id) => {
          location.hash = supportTicketHash(id);
        }}
      />
    );
  }

  if (route.mode === "ticket" && route.ticketId) {
    return <TicketThread ticketId={route.ticketId} metered={metered} />;
  }

  const totalCount = counts.open + counts.waiting_on_user + counts.resolved + counts.closed;

  return (
    <section className="panel flex flex-col gap-5" aria-labelledby="support-title">
      <div className="flex items-start justify-between gap-3 flex-wrap">
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <LifeBuoy size={18} className="text-[var(--pc-accent)]" aria-hidden="true" />
            <h2 id="support-title" className="m-0">
              Help &amp; Bug Reports
            </h2>
            <Help topic="support" />
          </div>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            Report bugs in Drop or any of your PocketContext apps, ask questions, or track your requests.
          </p>
        </div>
        <a href={supportNewHash()} className="pc-btn pc-btn--primary pc-btn--sm no-underline shrink-0">
          <Plus size={14} aria-hidden="true" />
          New ticket
        </a>
      </div>

      <PageExplainer id={helpIds.page("support")} topic="support" />

      <div className="flex items-center gap-1.5 flex-wrap">
        {[
          { value: "", label: `All (${totalCount})` },
          { value: "open", label: `Open (${counts.open})` },
          { value: "waiting_on_user", label: `Waiting on you (${counts.waiting_on_user})` },
          { value: "resolved", label: `Resolved (${counts.resolved})` },
          { value: "closed", label: `Closed (${counts.closed})` },
        ].map((f) => (
          <button
            key={f.value}
            type="button"
            onClick={() => setStatusFilter(f.value)}
            className={`px-3 py-1.5 rounded-lg text-xs font-medium border cursor-pointer transition-colors ${
              statusFilter === f.value
                ? "border-[var(--pc-accent)] bg-[var(--pc-accent-soft)] text-[var(--pc-accent)]"
                : "border-[var(--pc-border)] bg-[var(--pc-surface)] text-[var(--pc-text-muted)] hover:text-[var(--pc-text)]"
            }`}
          >
            {f.label}
          </button>
        ))}
      </div>

      {error && (
        <p role="alert" className="error m-0">
          {error}
        </p>
      )}

      {loading ? (
        <p className="text-sm text-[var(--pc-text-muted)] m-0">Loading support tickets…</p>
      ) : tickets.length === 0 ? (
        <div className="rounded-xl border border-dashed border-[var(--pc-border-strong)] p-8 text-center flex flex-col items-center gap-3">
          <CheckCircle2 size={24} className="text-[var(--pc-text-muted)]" aria-hidden="true" />
          <div className="flex flex-col gap-1">
            <div className="text-sm font-medium text-[var(--pc-text)]">No tickets yet</div>
            <p className="text-xs text-[var(--pc-text-muted)] m-0 max-w-md">
              Something unclear or broken in Drop, Crew, Atlas, Forms, Links, or Sites? Open a ticket and we&apos;ll look into it.
            </p>
          </div>
          <a href={supportNewHash({ kind: "bug" })} className="pc-btn pc-btn--secondary pc-btn--sm no-underline">
            <Bug size={14} aria-hidden="true" />
            Report a bug
          </a>
        </div>
      ) : (
        <div className="divide-y divide-[var(--pc-border)] rounded-xl border border-[var(--pc-border)] overflow-hidden">
          {tickets.map((t) => (
            <a
              key={t.id}
              href={supportTicketHash(t.id)}
              className="block p-4 bg-[var(--pc-surface)] hover:bg-[var(--pc-surface-subtle)] transition-colors no-underline"
            >
              <div className="flex flex-col gap-1.5 min-w-0">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-sm font-medium text-[var(--pc-text)]">{t.subject}</span>
                  <StatusBadge status={t.status} />
                </div>
                <div className="flex items-center gap-3 text-xs text-[var(--pc-text-muted)] flex-wrap">
                  <span className="inline-flex items-center gap-1">
                    <KindIcon kind={t.kind} metered={metered} />
                    {kindMetaFor(t.kind, metered).label}
                  </span>
                  {(t.app_name || t.app_slug) && (
                    <span>
                      App: {t.app_name
                        ? (t.app_slug && t.app_name !== t.app_slug
                          ? `${t.app_name} (${t.app_slug})`
                          : t.app_name)
                        : t.app_slug}
                    </span>
                  )}
                  {t.product && !t.app_name && !t.app_slug && <span>{t.product}</span>}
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
    </section>
  );
}
