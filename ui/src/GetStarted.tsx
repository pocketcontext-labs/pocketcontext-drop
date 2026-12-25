import { useEffect, useState } from "react";
import { ArrowRight, BookOpen, Check, Sparkles, Workflow } from "lucide-react";
import { api } from "./api";
import type { App, BillingMode, EnterpriseDemoInfo, MeCredits } from "./dropApi";
import Help from "./Help";
import HideHelp, { helpIds, useHelpShown } from "./HideHelp";
import { appHash, viewHashes } from "./routes";

/**
 * First-run onboarding wizard shown at the top of the Apps page until the user
 * ticks "Don't show this again" (saved per-account on the server).
 */
export default function GetStarted({
  apps,
  developer = false,
  credits,
  enterpriseDemo,
  billingMode,
}: {
  apps: App[];
  developer?: boolean;
  credits?: MeCredits;
  enterpriseDemo?: EnterpriseDemoInfo;
  billingMode?: BillingMode;
}) {
  const shown = useHelpShown(helpIds.getStarted);
  const [connectedCount, setConnectedCount] = useState<number>(0);

  useEffect(() => {
    if (!shown) return;
    let active = true;
    api
      .connectedApps()
      .then((list) => {
        if (active) setConnectedCount(list.length);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [shown]);

  if (!shown) return null;

  const metered = billingMode === "metered" || Boolean(enterpriseDemo?.enabled);
  const activeApps = apps.filter((a) => !a.archived);
  const firstApp = activeApps[0];
  const hasApp = activeApps.length > 0;
  const hasConnectedAI = connectedCount > 0;
  const hasCredits = !metered && (credits?.balance ?? 0) > 0;

  const steps = [
    {
      title: "Launch your first app",
      done: hasApp,
      summary: hasApp
        ? `You have ${activeApps.length} ${activeApps.length === 1 ? "app" : "apps"} ready. Open ${firstApp.name} anytime — sleeping apps wake up automatically.`
        : "Pick a ready-made PocketContext app (Crew, Atlas, Forms, Links, or Sites) from the Catalog. Drop launches it privately in seconds.",
      ctaLabel: hasApp ? `Open ${firstApp.name}` : "Browse Catalog",
      ctaHref: hasApp ? appHash(firstApp.id) : viewHashes.catalog,
      primary: !hasApp,
    },
    {
      title: "Connect your AI assistant (optional)",
      done: hasConnectedAI,
      summary: hasConnectedAI
        ? `${connectedCount} ${connectedCount === 1 ? "assistant is" : "assistants are"} connected to your Drop account via MCP.`
        : "Link Claude, ChatGPT, Codex, or Antigravity with one MCP address so your assistant can manage apps for you.",
      ctaLabel: hasConnectedAI ? "Manage connections" : "Connect an assistant",
      ctaHref: viewHashes.connect,
      primary: hasApp && !hasConnectedAI,
    },
    {
      title: metered ? "Track usage & backups" : "Know how credits & backups work",
      done: hasCredits,
      summary: metered
        ? "Apps consume compute credits only while awake — sleeping apps use zero compute. Monitor per-app usage and turn on automatic backups anytime."
        : "Sleeping apps use zero compute credits — you only pay while an app is awake. Turn on automatic backups anytime to keep your data safe.",
      ctaLabel: metered ? "View Usage" : "Check Credits",
      ctaHref: viewHashes.credits,
      primary: false,
    },
  ];

  const doneCount = steps.filter((s) => s.done).length;

  return (
    <section
      className="panel flex flex-col gap-4"
      aria-labelledby="get-started-title"
    >
      <div className="flex items-start justify-between gap-3 flex-wrap">
        <div className="flex flex-col gap-1 min-w-0">
          <div className="flex items-center gap-2 flex-wrap">
            <Sparkles
              size={16}
              className="text-[var(--pc-accent)] shrink-0"
              aria-hidden="true"
            />
            <h2 id="get-started-title" className="m-0">
              Welcome to Drop
            </h2>
            <Help topic="get-started" />
          </div>
          <p className="text-xs sm:text-sm text-[var(--pc-text-muted)] m-0">
            New here? Follow these three quick steps — no server setup required.
          </p>
        </div>
        <span className="pc-chip pc-chip--accent">
          {doneCount} of {steps.length} done
        </span>
      </div>

      <ol className="grid grid-cols-1 md:grid-cols-3 gap-3 m-0 p-0 list-none">
        {steps.map((step, index) => (
          <li
            key={step.title}
            className={`get-started-step rounded-xl border p-3.5 flex flex-col justify-between gap-3 ${
              step.done ? "get-started-step--done" : ""
            }`}
          >
            <div className="flex flex-col gap-1.5">
              <div className="flex items-start gap-2.5">
                <span
                  aria-hidden="true"
                  className={`w-6 h-6 rounded-full text-xs font-bold grid place-items-center shrink-0 mt-0.5 ${
                    step.done
                      ? "bg-[var(--pc-accent)] text-[var(--pc-accent-text)]"
                      : "bg-[var(--pc-surface)] border border-[var(--pc-border-strong)] text-[var(--pc-text)]"
                  }`}
                >
                  {step.done ? <Check size={13} /> : index + 1}
                </span>
                <strong className="text-sm font-semibold leading-snug text-[var(--pc-text)]">
                  {step.title}
                </strong>
              </div>
              <p className="text-xs text-[var(--pc-text-muted)] m-0 leading-relaxed">
                {step.summary}
              </p>
            </div>
            <div className="flex items-center gap-2">
              <a
                href={step.ctaHref}
                className={`pc-btn pc-btn--sm no-underline ${
                  step.primary ? "pc-btn--primary" : "pc-btn--secondary"
                }`}
              >
                {step.ctaLabel}
                <ArrowRight size={13} aria-hidden="true" />
              </a>
            </div>
          </li>
        ))}
      </ol>

      <div className="flex items-center justify-between gap-3 flex-wrap pt-2 border-t border-[var(--pc-border)]">
        <HideHelp id={helpIds.getStarted} />
        <div className="flex items-center gap-4 flex-wrap">
          {!developer && (
            <a
              href={viewHashes.developer}
              className="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--pc-accent)] hover:underline no-underline"
            >
              <Workflow size={13} aria-hidden="true" />
              Moving from n8n? Explore Flow &amp; Enterprise
            </a>
          )}
          <a
            href={viewHashes.guide}
            className="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--pc-accent)] hover:underline no-underline"
          >
            <BookOpen size={13} aria-hidden="true" />
            Open full Guide &amp; glossary
          </a>
        </div>
      </div>
    </section>
  );
}
