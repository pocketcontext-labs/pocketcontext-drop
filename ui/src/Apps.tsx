import { ArrowRight, ChevronDown, ExternalLink, Inbox, Plus, Workflow } from "lucide-react";
import { AppLimitBanner, getAppLimitState } from "./AppLimitBanner";
import { ENTERPRISE_BUILDER_ROLE_HASH, ENTERPRISE_TRIAL_URL } from "./FlowPage";
import GetStarted from "./GetStarted";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import "./backups.css";
import "./inbox.css";
import { productName } from "./Catalog";
import { MiniCellBar } from "./DeploymentProgress";
import {
  deploymentInProgress,
  openAppUnavailableReason,
  readDeploymentStarted,
  RuntimeBadge,
  useRuntimeStatus,
} from "./RuntimeState";
import OpenArrow from "./OpenArrow";
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "./api";
import { appOpenURL, appURL } from "./AppAddress";
import CopyButton from "./CopyButton";
import { op, dropApi, type App, type BillingMode, type EnterpriseDemoInfo, type MeCredits } from "./dropApi";
import { message } from "./errors";
import { appHash, inboxHash, viewHashes } from "./routes";

const dateFormat = new Intl.DateTimeFormat(undefined, {
  dateStyle: "medium",
  timeStyle: "short",
});
export function formatDate(value: string): string {
  // PocketBase stores "YYYY-MM-DD HH:MM:SS.sssZ" in UTC.
  const date = new Date(value.replace(" ", "T"));
  return Number.isNaN(date.getTime()) ? value : dateFormat.format(date);
}

export const stateLabels: Record<App["desired_state"], string> = {
  running: "Running",
  "on-request": "On request",
  stopped: "Stopped",
};

function CreateAppAction({
  developer,
  disabled = false,
  disabledReason = "",
}: {
  developer: boolean;
  disabled?: boolean;
  disabledReason?: string;
}) {
  const [open, setOpen] = useState(false);
  const group = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (disabled && open) setOpen(false);
  }, [disabled, open]);

  useEffect(() => {
    if (!open) return;
    const dismiss = (event: PointerEvent) => {
      if (!group.current?.contains(event.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", dismiss);
    return () => document.removeEventListener("pointerdown", dismiss);
  }, [open]);

  return (
    <div
      className="dashboard-create-actions"
      ref={group}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setOpen(false);
      }}
      onKeyDown={(event) => {
        if (open && event.key === "Escape") {
          setOpen(false);
          toggle.current?.focus();
        }
      }}
    >
      {disabled ? (
        <button
          className="button primary"
          type="button"
          disabled
          aria-disabled="true"
          aria-describedby="app-limit-notice-apps"
          title={disabledReason || "App limit reached"}
        >
          Create app
        </button>
      ) : (
        <a className="button primary" href={viewHashes.catalog}>
          <Plus size={15} aria-hidden="true" />
          Create app
        </a>
      )}
      <button
        className="button primary create-toggle"
        type="button"
        ref={toggle}
        disabled={disabled}
        aria-disabled={disabled || undefined}
        aria-label="More app creation options"
        aria-expanded={open}
        aria-controls="create-options"
        onClick={() => !disabled && setOpen(!open)}
      >
        <ChevronDown size={15} aria-hidden="true" />
      </button>
      <div id="create-options" hidden={!open || disabled}>
        {developer ? (
          <a href={viewHashes["custom-new"]}>Create custom app</a>
        ) : (
          <a href={viewHashes.developer}>
            Build custom workflow (Flow · Enterprise)
          </a>
        )}
      </div>
    </div>
  );
}

function AppRow({ app, developer }: { app: App; developer: boolean }) {
  const status = useRuntimeStatus(app.archived ? "" : app.id, app.deployment_id);
  const url = appURL(app.hostname);
  const customURL =
    !app.archived && app.custom_domain?.state === "active"
      ? appURL(app.custom_domain.hostname)
      : "";
  const product = app.product || (app.developer_private && app.executable_name);
  const deploying = !app.archived && Boolean(status && deploymentInProgress(status));
  const openUnavailable = app.archived
    ? ""
    : openAppUnavailableReason(status, app, Boolean(readDeploymentStarted(app.id)));

  return (
    <li className="dashboard-row">
      <div>
        <div className="dashboard-identity">
          <a className="dashboard-title" href={appHash(app.id)}>
            {app.name}
          </a>
          <code className="slug">{app.slug}</code>
          {app.action_inbox_supported && !app.archived && (app.inbox_open_count ?? 0) > 0 && (
            <a
              className="app-inbox-pill"
              href={inboxHash(app.slug)}
              title={`Open ${app.inbox_open_count} pending action(s) in Inbox`}
            >
              <Inbox size={12} aria-hidden="true" />
              {app.inbox_open_count} {app.inbox_open_count === 1 ? "action" : "actions"}
            </a>
          )}
          {customURL && !openUnavailable && (
            <a
              className="dashboard-custom-domain"
              href={customURL}
              target="_blank"
              rel="noreferrer"
              title={`Open ${customURL}`}
            >
              {app.custom_domain!.hostname} <OpenArrow />
            </a>
          )}
        </div>
        <div className="dashboard-meta">
          {app.archived ? (
            <span className="dashboard-state">Archived</span>
          ) : (
            <RuntimeBadge status={status} />
          )}
          {developer && (app.product || app.private_tiered) && (
            <span className="dashboard-tier">{app.memory_mib / 256}×</span>
          )}
          {product && <span>{productName(product)}</span>}
          {app.developer_private && <span className="dashboard-tier">Custom</span>}
          {!product && app.kind === "managed" && <span>Managed · {app.crew_owner_email}</span>}
          <time dateTime={app.created.replace(" ", "T")}>{formatDate(app.created)}</time>
        </div>
      </div>
      {url && (
        <div className="dashboard-actions">
          {deploying && <MiniCellBar status={status} />}
          <CopyButton text={url} icon label="Copy app URL" />
          {openUnavailable ? (
            <span className="open-app-wrap is-locked">
              <button
                type="button"
                className="button secondary open-app-locked"
                disabled
                aria-disabled="true"
              >
                Open <OpenArrow />
              </button>
              <span className="open-app-tooltip" role="tooltip">
                {openUnavailable}
              </span>
            </span>
          ) : (
            <a className="button secondary" href={appOpenURL(app)} target="_blank" rel="noreferrer">
              Open <OpenArrow />
            </a>
          )}
        </div>
      )}
    </li>
  );
}

export default function Apps({
  developer = false,
  credits,
  enterpriseDemo,
  billingMode,
}: {
  developer?: boolean;
  credits?: MeCredits;
  enterpriseDemo?: EnterpriseDemoInfo;
  billingMode?: BillingMode;
}) {
  const [apps, setApps] = useState<App[] | null>(null);
  const [error, setError] = useState("");
  const [commitURL, setCommitURL] = useState("");
  const [submission, setSubmission] = useState("");
  const mounted = useRef(true);
  const reads = useRef(0);
  const load = useCallback(async () => {
    const read = ++reads.current;
    try {
      const list = await dropApi.listApps();
      if (mounted.current && read === reads.current) {
        setApps(list.apps);
        setError("");
      }
    } catch (e) {
      if (mounted.current && read === reads.current) setError(message(e));
    }
  }, []);
  useEffect(() => {
    mounted.current = true;
    void load();
    let stop: (() => void) | undefined;
    // Changes from the CLI, MCP or another tab appear without a reload.
    api
      .watchApps(() => void load())
      .then((unsubscribe) => {
        if (mounted.current) stop = unsubscribe;
        else unsubscribe();
      })
      .catch(() => {});
    return () => {
      mounted.current = false;
      stop?.();
    };
  }, [load]);
  const appsCount = apps !== null ? apps.length : undefined;
  const limit = getAppLimitState(credits, appsCount);
  return (
    <section className="app-dashboard backups-page" aria-labelledby="apps-title">
      <div className="backups-page-head">
        <div>
          <div className="inline-flex items-center gap-1">
            <h1 id="apps-title">Your apps</h1>
            <Help topic="apps" />
          </div>
          <p className="quiet">
            Private PocketContext apps that sleep automatically when idle and wake in seconds.
          </p>
        </div>
        <div className="backups-header-controls">
          <CreateAppAction
            developer={developer}
            disabled={limit.reached}
            disabledReason={limit.detail}
          />
        </div>
      </div>
      <PageExplainer id={helpIds.page("apps")} topic="apps" />
      {apps !== null && (
        <GetStarted
          apps={apps}
          developer={developer}
          credits={credits}
          enterpriseDemo={enterpriseDemo}
          billingMode={billingMode}
        />
      )}
      <AppLimitBanner credits={credits} appsCount={appsCount} context="apps" />
      {developer && (
        <form
          className="panel mb-4 space-y-3"
          onSubmit={async (e) => {
            e.preventDefault();
            try {
              await op("builder.submit", { commit_url: commitURL.trim() });
              setSubmission("Submitted for catalog review.");
              setError("");
            } catch (err) {
              setError(message(err));
              setSubmission("");
            }
          }}
        >
          <div className="flex flex-wrap items-end gap-2.5">
            <label className="flex-1 min-w-[220px]">
              GitHub commit URL{" "}
              <input
                type="url"
                required
                placeholder="https://github.com/org/repo/commit/…"
                value={commitURL}
                onChange={(e) => setCommitURL(e.target.value)}
              />
            </label>
            <button className="secondary">Submit for catalog review</button>
          </div>
          {submission && <span role="status" className="block text-sm text-[var(--pc-accent)]">{submission}</span>}
        </form>
      )}
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {apps === null ? (
        !error && <p className="quiet">Loading apps…</p>
      ) : apps.length === 0 ? (
        <p className="empty">No apps yet.</p>
      ) : (
        <ol className="apps" aria-label="Apps, newest first">
          {apps.map((app) => (
            <AppRow key={app.id} app={app} developer={developer} />
          ))}
        </ol>
      )}
      {!developer && apps !== null && (() => {
        const enterprise = billingMode === "metered" || Boolean(enterpriseDemo?.enabled);
        return (
        <aside className="panel apps-flow-callout" aria-label="PocketContext Flow and Drop Enterprise">
          <div className="apps-flow-callout-copy">
            <Workflow size={18} className="text-[var(--pc-accent)] shrink-0 mt-0.5" aria-hidden="true" />
            <div>
              <strong>Coming from n8n? Build AI-driven automations with PocketContext Flow.</strong>
              <p>
                {enterprise ? (
                  <>
                    Your account currently has the <strong>User</strong> role (stock apps).{" "}
                    {enterpriseDemo?.can_switch_role ? (
                      <>
                        Switch to <strong>Builder</strong> in the top bar (or explore Flow) to deploy custom automations that pair with Forms, Schedules, and Action Inbox.
                      </>
                    ) : (
                      <>
                        Ask your workspace Admin for the <strong>Builder</strong> role to deploy custom automations that pair with Forms, Schedules, and Action Inbox.
                      </>
                    )}
                  </>
                ) : (
                  <>
                    Pay-As-You-Go runs our 5 vetted stock apps out of the box. Custom Flow workflows and the{" "}
                    <strong>Builder</strong> role run on your own dedicated{" "}
                    <strong>Drop Enterprise</strong> server (<code>company.pocketcontext.com</code>) — pairing with Forms, Schedules, and Action Inbox.
                  </>
                )}
              </p>
            </div>
          </div>
          <div className="apps-flow-callout-actions">
            <a className="button secondary" href={viewHashes.developer}>
              See how Flow replaces n8n
              <ArrowRight size={14} aria-hidden="true" />
            </a>
            {enterprise ? (
              !enterpriseDemo?.can_switch_role && (
                <a className="button primary" href={ENTERPRISE_BUILDER_ROLE_HASH}>
                  Request Builder role
                </a>
              )
            ) : (
              <a
                className="button primary"
                href={ENTERPRISE_TRIAL_URL}
                target="_blank"
                rel="noopener noreferrer"
              >
                Request Enterprise trial
                <ExternalLink size={13} aria-hidden="true" />
              </a>
            )}
          </div>
        </aside>
        );
      })()}
    </section>
  );
}
