import { useState } from "react";
import {
  Activity,
  ArrowRight,
  Bot,
  Building2,
  Check,
  Clock,
  ExternalLink,
  Inbox,
  KeyRound,
  Lock,
  MessageSquare,
  Play,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Workflow,
  Zap,
} from "lucide-react";
import CopyButton from "./CopyButton";
import type { BillingMode, Edition, EnterpriseDemoInfo, Role } from "./dropApi";
import { supportNewHash, viewHashes } from "./routes";
import "./flow-page.css";

type WorkflowExampleId = "lead-triage" | "daily-digest" | "webhook-sync";

interface VisualStep {
  num: string;
  badge: string;
  title: string;
  detail: string;
  tag?: string;
}

interface WorkflowExample {
  id: WorkflowExampleId;
  tab: string;
  n8nBefore: string;
  flowAfter: string;
  agentPrompt: string;
  steps: VisualStep[];
  setupKeys: string[];
  liveSettings: string[];
}

const WORKFLOW_EXAMPLES: WorkflowExample[] = [
  {
    id: "lead-triage",
    tab: "Form → AI → Approval → CRM",
    n8nBefore:
      "Webhook node + 12 fragile JSON expressions + Slack Wait link + an always-on server. One renamed field breaks the flow silently.",
    flowAfter:
      "Pair stock PocketContext Forms with a Flow automation on Drop Enterprise. Wakes on submission, pauses in Drop Action Inbox for 1-click approval, syncs to CRM, and sleeps at €0/hr.",
    agentPrompt: `Use PocketContext Flow (https://github.com/pocketcontext-labs/pocketcontext-flow) to replace my n8n lead-triage workflow:
• Trigger whenever someone submits my PocketContext Form.
• Research and score the lead with AI, drafting a short reply.
• Pause for my 1-click approval in Drop Action Inbox before sending anything.
• Once approved, send the reply and push the contact to my CRM (no duplicates).
• Put API keys in the visual Setup tab and keep the scoring prompt editable in Settings.
Build it, test it, and launch it locally in my browser first so I can try it.`,
    steps: [
      {
        num: "1",
        badge: "Trigger",
        title: "PocketContext Forms submission",
        detail: "Verified webhook wakes your workflow automatically in seconds.",
      },
      {
        num: "2",
        badge: "AI Step",
        title: "Enrich company & draft reply",
        detail: "Result is checkpointed so retries never re-run finished work.",
      },
      {
        num: "3",
        badge: "Human Approval",
        title: "Review in Drop Action Inbox",
        detail: "Approve, edit, or skip in one click — pushed live to desktop or mobile.",
        tag: "Action Inbox",
      },
      {
        num: "4",
        badge: "Action & Sleep",
        title: "Sync to CRM & sleep at €0/hr",
        detail: "Safe external write with zero duplicates, then automatic sleep when idle.",
        tag: "Auto-sleep",
      },
    ],
    setupKeys: ["OpenAI / Gemini API Key", "CRM API Key (with Test Connection)"],
    liveSettings: ["Lead scoring prompt", "Minimum score threshold"],
  },
  {
    id: "daily-digest",
    tab: "Scheduled Daily Digest",
    n8nBefore:
      "Paying 24/7 for an always-on server (or per-execution SaaS tiers) just to run a 30-second morning summary. Rate-limit errors force manual restarts.",
    flowAfter:
      "Attach a Drop Schedule in your timezone. Drop wakes your Flow automation on time, checkpoints each source, delivers the digest, and puts it back to sleep immediately.",
    agentPrompt: `Use PocketContext Flow (https://github.com/pocketcontext-labs/pocketcontext-flow) to replace my n8n daily digest workflow:
• Run every weekday morning at 08:30 in my timezone via Drop Schedules.
• Pull yesterday's updates from my tools (CRM, support, or Slack).
• Summarize the highlights using an editable AI prompt in Settings.
• Send the finished digest to my team via email or Slack without duplicates.
• Put all API keys in the visual Setup tab with Test Connection buttons.
Build it, test it, and open it locally in my browser so I can run a test first.`,
    steps: [
      {
        num: "1",
        badge: "Schedule",
        title: "Drop Schedule wakes at 08:30",
        detail: "Configured in your local timezone — zero idle cost overnight.",
      },
      {
        num: "2",
        badge: "Collect",
        title: "Fetch updates from your tools",
        detail: "Each API call is saved individually so transient errors retry cleanly.",
      },
      {
        num: "3",
        badge: "Summarize",
        title: "Generate concise executive brief",
        detail: "Uses the live prompt you can tweak anytime in the app Settings tab.",
      },
      {
        num: "4",
        badge: "Deliver & Sleep",
        title: "Send digest & sleep at €0/hr",
        detail: "Runs ~20 seconds a day and sleeps the remaining 23h 59m.",
        tag: "Auto-sleep",
      },
    ],
    setupKeys: ["Source API Keys / OAuth2", "Email or Slack Webhook"],
    liveSettings: ["Digest tone & prompt", "Recipient list"],
  },
  {
    id: "webhook-sync",
    tab: "Webhook → Retry & Fix with AI",
    n8nBefore:
      "Hunting through nested JSON execution logs when a third-party API changes format, then manually patching nodes and hoping nothing fired twice.",
    flowAfter:
      "Unexpected payloads pause safely in Drop Action Inbox (zero duplicate actions). Click Copy AI Prompt to hand the redacted error to your AI agent, update, and Retry from Step.",
    agentPrompt: `Use PocketContext Flow (https://github.com/pocketcontext-labs/pocketcontext-flow) to replace my n8n billing webhook sync:
• Receive incoming invoice webhooks and validate the fields strictly.
• Look up the customer, wait 24 hours (surviving sleep/wake), and create the accounting entry.
• If an upstream API changes format or fails, pause safely in Drop Action Inbox so I can fix it with AI and retry from that exact step without duplicating earlier actions.
• Keep all credentials in the visual Setup tab.
Build it, test it, and open it locally in my browser so I can try it.`,
    steps: [
      {
        num: "1",
        badge: "Webhook",
        title: "Receive & validate payment event",
        detail: "Strict validation catches broken payloads before any side effect.",
      },
      {
        num: "2",
        badge: "Durable Wait",
        title: "Pause 24 hours across sleep/wake",
        detail: "MicroVM sleeps during the wait and wakes automatically when due.",
      },
      {
        num: "3",
        badge: "Safe Recovery",
        title: "1-click Copy AI Prompt & Retry from Step",
        detail: "If anything fails, your AI agent fixes it and resumes right where it stopped.",
        tag: "Action Inbox",
      },
      {
        num: "4",
        badge: "Complete & Sleep",
        title: "Create receipt & sleep at €0/hr",
        detail: "Guaranteed no duplicate charges or accounting entries.",
        tag: "Auto-sleep",
      },
    ],
    setupKeys: ["Payment Webhook Secret", "Accounting API Key"],
    liveSettings: ["Grace period duration", "Alert email"],
  },
];

const N8N_COMPARISON = [
  {
    dimension: "Building workflows",
    n8n: "Drag 40+ visual nodes and debug fragile JSON expressions in a browser canvas.",
    flow: "Describe what you want in plain English to Claude, Cursor, Codex, or Antigravity — it builds and tests the workflow for you.",
  },
  {
    dimension: "Infrastructure & billing",
    n8n: "Always-on server + database (€20–50+/mo) or rising per-seat and per-execution SaaS tiers.",
    flow: "Isolated microVMs on your dedicated Drop Enterprise server that sleep when idle — zero per-execution tax.",
  },
  {
    dimension: "Secrets & prompts",
    n8n: "Credentials and prompts tangled inside the live visual editor.",
    flow: "Visual Setup tab for encrypted API keys (with Test Connection) + live Settings editable anytime in the browser.",
  },
  {
    dimension: "Approvals & failures",
    n8n: "Bolted-on wait links and manual digging through raw JSON logs after failures.",
    flow: "Native Drop Action Inbox for 1-click approvals, Retry from Step, and Copy AI Prompt for fast fixes.",
  },
];

const TRY_LOCALLY_PROMPT = `Help me try PocketContext Flow (https://github.com/pocketcontext-labs/pocketcontext-flow) locally on my computer — no cloud account needed yet.

1. Download pocketcontext-flow and launch its included Lead Triage demo locally in my browser.
2. Open the local URL for me and walk me through the Setup tab, running a test workflow, and approving a paused step.
3. Then ask me about one automation I run in n8n (or Zapier/Make) and draft a local Flow replacement I can test right here.`;

export const ENTERPRISE_TRIAL_URL = "https://www.pocketcontext.com/flow/#engage";
export const ENTERPRISE_DEMO_URL = "https://www.pocketcontext.com/drop/#company-demo";

export const ENTERPRISE_SUPPORT_HASH = supportNewHash({
  kind: "feature",
  source: "enterprise_flow",
  subject: "Request Drop Enterprise trial (company.pocketcontext.com) for PocketContext Flow",
});

export const ENTERPRISE_BUILDER_ROLE_HASH = supportNewHash({
  kind: "feature",
  source: "enterprise_builder",
  subject: "Request Builder role for PocketContext Flow",
});

export default function FlowPage({
  builder = false,
  edition,
  billingMode,
  enterpriseDemo,
  onSwitchRole,
}: {
  builder?: boolean;
  edition?: Edition;
  billingMode?: BillingMode;
  enterpriseDemo?: EnterpriseDemoInfo;
  onSwitchRole?: (role: Role) => void;
}) {
  const [selectedExample, setSelectedExample] =
    useState<WorkflowExampleId>("lead-triage");
  const activeExample =
    WORKFLOW_EXAMPLES.find((e) => e.id === selectedExample) ??
    WORKFLOW_EXAMPLES[0];
  const metered = billingMode === "metered";
  const enterprise =
    edition === "enterprise" ||
    edition === "enterprise_demo" ||
    Boolean(enterpriseDemo?.enabled) ||
    metered;
  const canSwitchToBuilder =
    !builder && Boolean(enterpriseDemo?.enabled && enterpriseDemo?.can_switch_role && onSwitchRole);
  const orgLabel = enterpriseDemo?.org_name
    ? `${enterpriseDemo.org_name} Drop Enterprise`
    : "Drop Enterprise";

  return (
    <section
      className="devflow-page flex flex-col gap-5"
      aria-labelledby="devflow-title"
    >
      {/* Hero Banner */}
      <div className="panel devflow-hero">
        <div className="devflow-hero-top">
          <div className="devflow-hero-copy">
            <span className="devflow-kicker">
              <Workflow size={13} aria-hidden="true" />
              {builder
                ? "Builder Role Active · PocketContext Flow"
                : "Drop Enterprise · PocketContext Flow"}
            </span>
            <h1 id="devflow-title" className="devflow-title">
              Replace n8n with AI-built automations on Drop Enterprise.
            </h1>
            <p className="devflow-lede">
              {builder ? (
                <>
                  Your account has the <strong>Builder</strong> role enabled.
                  Have your AI assistant create custom automations with{" "}
                  <strong>PocketContext Flow</strong>, test them locally, and
                  deploy them straight to Drop — sleeping automatically when
                  idle and connecting to Action Inbox and Schedules.
                </>
              ) : enterprise ? (
                <>
                  You’re signed in to <strong>{orgLabel}</strong> with the{" "}
                  <strong>User</strong> role (stock apps &amp; approvals). To
                  replace <strong>n8n, Make, or Zapier</strong> with AI-built{" "}
                  <strong>PocketContext Flow</strong> automations on this
                  instance,{" "}
                  {canSwitchToBuilder ? (
                    <>
                      switch your demo role to <strong>Builder</strong> right
                      now — no fragile node canvases, and your AI agent handles
                      all the code.
                    </>
                  ) : (
                    <>
                      ask your workspace Admin to grant your account the{" "}
                      <strong>Builder</strong> role — no fragile node canvases,
                      and your AI agent handles all the code.
                    </>
                  )}
                </>
              ) : (
                <>
                  <strong>Drop Pay-As-You-Go</strong> runs our 5 vetted stock
                  apps safely out of the box. When you’re ready to replace{" "}
                  <strong>n8n, Make, or Zapier</strong>,{" "}
                  <strong>PocketContext Flow</strong> runs on your own dedicated{" "}
                  <strong>Drop Enterprise</strong> server (
                  <code>company.pocketcontext.com</code>) with the{" "}
                  <strong>Builder</strong> role — no fragile node canvases, no
                  always-on server tax, and your AI agent handles all the code.
                </>
              )}
            </p>
            <div className="devflow-cta-row">
              {builder ? (
                <a className="button primary" href={viewHashes["custom-new"]}>
                  <Sparkles size={15} aria-hidden="true" />
                  Deploy a Flow workflow
                </a>
              ) : canSwitchToBuilder ? (
                <button
                  type="button"
                  className="button primary"
                  onClick={() => onSwitchRole?.("builder")}
                >
                  <Sparkles size={15} aria-hidden="true" />
                  Switch to Builder role
                </button>
              ) : enterprise ? (
                <a
                  className="button primary"
                  href={ENTERPRISE_BUILDER_ROLE_HASH}
                >
                  <KeyRound size={15} aria-hidden="true" />
                  Request Builder role from Admin
                </a>
              ) : (
                <a
                  className="button primary"
                  href={ENTERPRISE_TRIAL_URL}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <Building2 size={15} aria-hidden="true" />
                  Request Enterprise trial
                  <ExternalLink size={13} aria-hidden="true" />
                </a>
              )}
              <a
                className="button secondary"
                href="#devflow-local"
                onClick={(e) => {
                  e.preventDefault();
                  document
                    .getElementById("devflow-local")
                    ?.scrollIntoView({ behavior: "smooth", block: "start" });
                }}
              >
                <Bot size={15} aria-hidden="true" />
                Try locally with AI
              </a>
              <a
                className="button secondary"
                href="https://www.pocketcontext.com/demos/flow-drop/"
                target="_blank"
                rel="noopener noreferrer"
              >
                <Play size={14} aria-hidden="true" />
                Watch 2-min demo
                <ExternalLink size={12} aria-hidden="true" />
              </a>
            </div>
          </div>

          <aside
            className="devflow-status-card"
            aria-label="Edition comparison"
          >
            <div className="devflow-status-row">
              <span className="devflow-status-label">Your workspace</span>
              <span
                className={`devflow-workspace-pill${builder ? " is-builder" : ""}`}
              >
                {builder
                  ? "Builder · Custom Flows"
                  : metered
                    ? "User · Stock apps"
                    : "Pay-As-You-Go · Stock apps"}
              </span>
            </div>
            <ul className="devflow-status-list">
              <li>
                <span className="devflow-dot is-on" aria-hidden="true">
                  <Check size={11} />
                </span>
                <span>5 vetted stock apps (Forms, Links, Sites, Atlas, Crew)</span>
              </li>
              <li>
                <span className="devflow-dot is-on" aria-hidden="true">
                  <Check size={11} />
                </span>
                <span>Try Flow locally via AI prompt (MIT open source)</span>
              </li>
              <li>
                <span
                  className={`devflow-dot ${builder ? "is-on" : "is-locked"}`}
                  aria-hidden="true"
                >
                  {builder ? <Check size={11} /> : <Lock size={10} />}
                </span>
                <span>
                  <strong>Builder role</strong> — custom Flow automations (Drop
                  Enterprise)
                </span>
              </li>
              <li>
                <span
                  className={`devflow-dot ${builder ? "is-on" : "is-locked"}`}
                  aria-hidden="true"
                >
                  {builder ? <Check size={11} /> : <Lock size={10} />}
                </span>
                <span>
                  Dedicated <code>company.pocketcontext.com</code> &amp;{" "}
                  <code>@company.com</code> sign-in
                </span>
              </li>
            </ul>
            {!builder && (
              <p className="devflow-status-footnote">
                {enterprise ? (
                  <>
                    <strong>Role governance:</strong> On Drop Enterprise, Admins
                    decide which teammates hold the <strong>Builder</strong>{" "}
                    role to deploy custom Flow automations.
                  </>
                ) : (
                  <>
                    <strong>Why Drop Enterprise?</strong> Shared Pay-As-You-Go
                    runs reviewed stock apps only. Custom automations run on
                    your own isolated server inside your company’s boundary.
                  </>
                )}
              </p>
            )}
          </aside>
        </div>
      </div>

      {/* Interactive n8n -> Flow Showcase (ZERO Go code!) */}
      <section
        className="panel flex flex-col gap-4"
        aria-labelledby="devflow-examples-title"
      >
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2 flex-wrap">
            <Zap
              size={16}
              className="text-[var(--pc-accent)] shrink-0"
              aria-hidden="true"
            />
            <h2 id="devflow-examples-title" className="m-0">
              How your n8n workflows work on Flow — no coding required
            </h2>
          </div>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            Describe the workflow in plain English to your AI assistant. Pick an
            example to see the prompt and what Drop Enterprise runs for you.
          </p>
        </div>

        <div
          className="devflow-tabs"
          role="tablist"
          aria-label="Workflow examples"
        >
          {WORKFLOW_EXAMPLES.map((ex) => {
            const active = ex.id === activeExample.id;
            return (
              <button
                key={ex.id}
                type="button"
                role="tab"
                aria-selected={active}
                className={`devflow-tab${active ? " is-active" : ""}`}
                onClick={() => setSelectedExample(ex.id)}
              >
                {ex.tab}
              </button>
            );
          })}
        </div>

        <div className="devflow-example-grid">
          <div className="devflow-example-notes">
            <div className="devflow-note-pair">
              <div className="devflow-note-box devflow-note-box--before">
                <span className="devflow-note-label">Before · n8n</span>
                <p>{activeExample.n8nBefore}</p>
              </div>
              <div className="devflow-note-box devflow-note-box--after">
                <span className="devflow-note-label">After · Flow + Drop</span>
                <p>{activeExample.flowAfter}</p>
              </div>
            </div>
            <div className="devflow-prompt-card">
              <div className="devflow-prompt-card-head">
                <span className="devflow-prompt-badge">
                  <Bot size={14} aria-hidden="true" />
                  What you tell your AI agent
                </span>
                <CopyButton
                  text={activeExample.agentPrompt}
                  label="Copy prompt"
                />
              </div>
              <pre className="devflow-prompt-text">
                {activeExample.agentPrompt}
              </pre>
            </div>
          </div>

          <div
            className="devflow-blueprint"
            aria-label="Visual workflow preview"
          >
            <div className="devflow-blueprint-head">
              <strong className="devflow-blueprint-title">
                What Drop Enterprise runs
              </strong>
              <span className="devflow-code-pill">
                Isolated microVM · Sleeps when idle
              </span>
            </div>

            <ol className="devflow-pipeline">
              {activeExample.steps.map((step) => (
                <li key={step.num} className="devflow-pipeline-step">
                  <span className="devflow-pipeline-num" aria-hidden="true">
                    {step.num}
                  </span>
                  <div className="devflow-pipeline-body">
                    <div className="devflow-pipeline-meta">
                      <span className="devflow-pipeline-badge">
                        {step.badge}
                      </span>
                      {step.tag && (
                        <span className="devflow-pipeline-tag">{step.tag}</span>
                      )}
                    </div>
                    <strong className="devflow-pipeline-title">
                      {step.title}
                    </strong>
                    <p>{step.detail}</p>
                  </div>
                </li>
              ))}
            </ol>

            <div className="devflow-blueprint-footer">
              <div className="devflow-config-group">
                <span className="devflow-config-label">
                  <KeyRound size={12} aria-hidden="true" />
                  In-app Setup (encrypted secrets)
                </span>
                <div className="devflow-chip-row">
                  {activeExample.setupKeys.map((k) => (
                    <span key={k} className="devflow-config-chip">
                      {k}
                    </span>
                  ))}
                </div>
              </div>
              <div className="devflow-config-group">
                <span className="devflow-config-label">
                  <SlidersHorizontal size={12} aria-hidden="true" />
                  Live Settings (editable in browser)
                </span>
                <div className="devflow-chip-row">
                  {activeExample.liveSettings.map((s) => (
                    <span key={s} className="devflow-config-chip">
                      {s}
                    </span>
                  ))}
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* Clean, scannable n8n vs Flow comparison table */}
      <section
        className="panel flex flex-col gap-3"
        aria-labelledby="devflow-compare-title"
      >
        <h2 id="devflow-compare-title" className="m-0">
          Why teams leave n8n for PocketContext Flow + Drop Enterprise
        </h2>
        <div className="devflow-table-wrap">
          <table className="devflow-table">
            <thead>
              <tr>
                <th scope="col">Area</th>
                <th scope="col">n8n</th>
                <th scope="col" className="is-flow-col">
                  Flow on Drop Enterprise
                </th>
              </tr>
            </thead>
            <tbody>
              {N8N_COMPARISON.map((row) => (
                <tr key={row.dimension}>
                  <th scope="row">{row.dimension}</th>
                  <td className="is-muted-col">{row.n8n}</td>
                  <td className="is-flow-col">{row.flow}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      {/* What lights up inside Drop Enterprise */}
      <section
        className="panel flex flex-col gap-3"
        aria-labelledby="devflow-unlocks-title"
      >
        <div className="flex flex-col gap-1">
          <h2 id="devflow-unlocks-title" className="m-0">
            Already built into the Drop console you’re testing now
          </h2>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            Pay-As-You-Go and <strong>Drop Enterprise</strong> share the exact
            same console and engine. <strong>Inbox</strong> and{" "}
            <strong>Schedules</strong> in your sidebar pair directly with Flow
            automations and stock <strong>PocketContext Forms</strong>.
          </p>
        </div>

        <div className="devflow-feature-grid">
          <div className="devflow-feature">
            <span className="devflow-feature-icon" aria-hidden="true">
              <Inbox size={16} />
            </span>
            <div className="devflow-feature-body">
              <strong className="devflow-feature-title">
                Unified Action Inbox
              </strong>
              <p>
                Human approvals and paused runs push live to your Drop Inbox
                without waking sleeping automations until you click Approve or
                Retry.
              </p>
            </div>
          </div>
          <div className="devflow-feature">
            <span className="devflow-feature-icon" aria-hidden="true">
              <Clock size={16} />
            </span>
            <div className="devflow-feature-body">
              <strong className="devflow-feature-title">
                Zero-Idle Schedules
              </strong>
              <p>
                Drop Schedules wake sleeping workflows on time in your timezone,
                run the job, and put them straight back to sleep.
              </p>
            </div>
          </div>
          <div className="devflow-feature">
            <span className="devflow-feature-icon" aria-hidden="true">
              <Sparkles size={16} />
            </span>
            <div className="devflow-feature-body">
              <strong className="devflow-feature-title">
                Pair with Stock Forms &amp; Crew
              </strong>
              <p>
                Capture public submissions with stock PocketContext Forms and
                route them straight into durable Flow automations with verified
                webhooks.
              </p>
            </div>
          </div>
          <div className="devflow-feature">
            <span className="devflow-feature-icon" aria-hidden="true">
              <Activity size={16} />
            </span>
            <div className="devflow-feature-body">
              <strong className="devflow-feature-title">
                Builder Governance &amp; Fix with AI
              </strong>
              <p>
                On Drop Enterprise, Admins control who holds the{" "}
                <strong>Builder</strong> role, monitor fleet health, and hand
                redacted error bundles to AI agents for fast fixes.
              </p>
            </div>
          </div>
        </div>
      </section>

      {/* 1 + 2 Balanced Journey: Full-width Step 1 prompt + 2 equal Enterprise cards */}
      <section
        id="devflow-local"
        className="panel flex flex-col gap-4"
        aria-labelledby="devflow-path-title"
      >
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <ShieldCheck
              size={17}
              className="text-[var(--pc-accent)] shrink-0"
              aria-hidden="true"
            />
            <h2 id="devflow-path-title" className="m-0">
              How to try PocketContext Flow today
            </h2>
          </div>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            No terminal commands — paste one prompt into your AI assistant to
            try Flow locally, then book your dedicated{" "}
            <code>company.pocketcontext.com</code> trial.
          </p>
        </div>

        {/* Step 1: Full-width local AI prompt card */}
        <div className="devflow-step devflow-step--wide">
          <div className="devflow-step-head">
            <span className="devflow-step-num">1</span>
            <div>
              <strong className="devflow-step-title">
                Try Flow locally with your AI agent
              </strong>
              <span className="devflow-step-tag">
                Free · MIT Open Source · Paste into Claude, Cursor, Codex, or Antigravity
              </span>
            </div>
          </div>
          <div className="devflow-prompt-card">
            <div className="devflow-prompt-card-head">
              <span className="devflow-prompt-badge">
                <Bot size={14} aria-hidden="true" />
                AI starter prompt (zero terminal setup)
              </span>
              <CopyButton
                text={TRY_LOCALLY_PROMPT}
                label="Copy AI starter prompt"
              />
            </div>
            <pre className="devflow-prompt-text">{TRY_LOCALLY_PROMPT}</pre>
          </div>
        </div>

        {/* Steps 2 & 3: Two balanced side-by-side cards */}
        <div className="devflow-steps-pair">
          <div className="devflow-step devflow-step--highlight">
            <div className="devflow-step-head">
              <span className="devflow-step-num">2</span>
              <div>
                <strong className="devflow-step-title">
                  {builder
                    ? "Deploy a Flow workflow now"
                    : canSwitchToBuilder
                      ? "Switch to Builder role in this demo"
                      : enterprise
                        ? "Ask your Admin for the Builder role"
                        : "Start a free company.pocketcontext.com trial"}
                </strong>
                <span className="devflow-step-tag">
                  {builder
                    ? "Builder role active on this instance"
                    : canSwitchToBuilder
                      ? "Instant demo switcher · Keep your existing apps"
                      : enterprise
                        ? "Managed inside your organization’s Drop Enterprise"
                        : "Dedicated Drop Enterprise sandbox · No credit card"}
                </span>
              </div>
            </div>
            <p className="devflow-step-copy">
              {builder ? (
                <>
                  Have your AI assistant build and upload your workflow via Drop
                  MCP, or drop the packaged workflow directly into Create custom
                  app.
                </>
              ) : canSwitchToBuilder ? (
                <>
                  You’re already in <strong>{orgLabel}</strong> Demo. Click
                  below (or use the top bar) to switch to{" "}
                  <strong>Builder</strong> and unlock custom Flow deployments,
                  Builder MCP, and Custom App Incidents immediately.
                </>
              ) : enterprise ? (
                <>
                  Open a quick internal request to your workspace Admins to
                  enable the <strong>Builder</strong> role on your account so
                  you can deploy custom Flow automations right here.
                </>
              ) : (
                <>
                  We spin up a dedicated{" "}
                  <code>yourcompany.pocketcontext.com</code> trial locked to{" "}
                  <code>@yourcompany.com</code> with an instant{" "}
                  <strong>User · Builder · Admin</strong> switcher so your team
                  can deploy real Flow automations together.
                </>
              )}
            </p>
            <div className="devflow-step-actions">
              {builder ? (
                <>
                  <a className="button primary" href={viewHashes["custom-new"]}>
                    Create custom app
                    <ArrowRight size={14} aria-hidden="true" />
                  </a>
                  <a className="button secondary" href={viewHashes.connect}>
                    Connect Drop MCP
                  </a>
                </>
              ) : canSwitchToBuilder ? (
                <button
                  type="button"
                  className="button primary"
                  onClick={() => onSwitchRole?.("builder")}
                >
                  <Sparkles size={14} aria-hidden="true" />
                  Switch to Builder role
                </button>
              ) : enterprise ? (
                <a
                  className="button primary"
                  href={ENTERPRISE_BUILDER_ROLE_HASH}
                >
                  Request Builder role
                  <ArrowRight size={14} aria-hidden="true" />
                </a>
              ) : (
                <>
                  <a
                    className="button primary"
                    href={ENTERPRISE_TRIAL_URL}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Request Enterprise trial
                    <ExternalLink size={13} aria-hidden="true" />
                  </a>
                  <a
                    className="button secondary"
                    href={ENTERPRISE_SUPPORT_HASH}
                  >
                    <MessageSquare size={13} aria-hidden="true" />
                    Message us inside Drop
                  </a>
                </>
              )}
            </div>
          </div>

          <div className="devflow-step">
            <div className="devflow-step-head">
              <span className="devflow-step-num">3</span>
              <div>
                <strong className="devflow-step-title">
                  Migrate off n8n with our team
                </strong>
                <span className="devflow-step-tag">
                  Turnkey Drop Enterprise + Ongoing Support
                </span>
              </div>
            </div>
            <p className="devflow-step-copy">
              Want a turnkey replacement for n8n across your company? We set up
              your dedicated European <strong>Drop Enterprise</strong> server,
              help migrate your first workflows, and back it with a transparent
              hardware + support engagement — zero per-task SaaS rent.
            </p>
            <div className="devflow-step-actions">
              <a
                className="button secondary"
                href={ENTERPRISE_DEMO_URL}
                target="_blank"
                rel="noopener noreferrer"
              >
                See how Drop Enterprise works
                <ExternalLink size={13} aria-hidden="true" />
              </a>
            </div>
          </div>
        </div>
      </section>
    </section>
  );
}
