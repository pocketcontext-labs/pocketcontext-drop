import { useEffect, useState, type ReactNode } from "react";
import { ArrowUpRight, BookOpen, RotateCcw } from "lucide-react";
import {
  adminTopics,
  glossaryTopics,
  guideAnchor,
  guideTopicFromHash,
  helpContent,
  pageTopics,
  type HelpPageTopic,
  type HelpTopic,
} from "./helpContent";
import { showAllHelp, useHelpPrefs } from "./helpPrefs";
import { Button } from "./components/ui/primitives";
import type { BillingMode } from "./dropApi";
import { viewHashes, type View } from "./routes";

const pageViews: Record<HelpPageTopic, Exclude<View, "app">> = {
  apps: "apps",
  inbox: "inbox",
  catalog: "catalog",
  credits: "credits",
  usage: "credits",
  backups: "backups",
  schedules: "schedules",
  connect: "connect",
  notifications: "notifications",
  support: "support",
};

const prepaidFlowSteps = [
  {
    title: "Pick an app",
    detail:
      "Choose Crew, Atlas, Forms, Links, or Sites from the Catalog. Drop launches your own private copy in seconds.",
  },
  {
    title: "Open or connect AI",
    detail:
      "Use your app directly in the browser, or connect Claude, ChatGPT, or Codex once with your MCP address.",
  },
  {
    title: "Sleeps automatically",
    detail:
      "When you aren’t using an app, it goes to sleep on its own and uses zero compute credits — waking up fast when you return.",
  },
  {
    title: "Pay only for use",
    detail:
      "No fixed monthly plan. Start with a small negative balance allowance, top up credits anytime, and keep automatic backups.",
  },
];

const meteredFlowSteps = [
  prepaidFlowSteps[0],
  prepaidFlowSteps[1],
  prepaidFlowSteps[2],
  {
    title: "Transparent usage & backups",
    detail:
      "Resource usage is metered in credits under your organization’s agreement — no personal balance or checkout. Keep automatic backups anytime.",
  },
];

const prepaidOnlyGlossary = new Set<HelpTopic>([
  "credits-balance",
  "negative-balance",
  "estimated-time",
]);

const meteredEntryOverrides: Partial<Record<HelpTopic, { what: string; action: string }>> = {
  "app-limit": {
    what: "A soft safety cap on how many apps your account can create at once.",
    action: "Need to run more apps? Click “Request increase” on the Usage page to open a quick support request and tell your admins what you need.",
  },
  "custom-domain": {
    what: "Your own web address (like forms.yourcompany.com or www.yoursite.com) pointed to one of your Drop apps, with automatic HTTPS certificates.",
    action: "Open an app’s Settings, enter your domain, and copy the two DNS records shown into your domain registrar. Metered daily in credits under your organization’s agreement.",
  },
};

function Entry({
  topic,
  current,
  metered = false,
  children,
}: {
  topic: HelpTopic;
  current: HelpTopic | null;
  metered?: boolean;
  children?: ReactNode;
}) {
  const base = helpContent[topic];
  const override = metered ? meteredEntryOverrides[topic] : undefined;
  const entry = override ? { ...base, ...override } : base;
  return (
    <div
      id={guideAnchor(topic)}
      className={`rounded-xl border p-4 flex flex-col gap-1.5 transition-colors ${
        topic === current
          ? "border-[var(--pc-accent)] bg-[var(--pc-accent-soft)]/35"
          : "border-[var(--pc-border)] bg-[var(--pc-surface)]"
      }`}
    >
      <h3 className="text-sm font-semibold text-[var(--pc-text)] m-0">
        {entry.name}
      </h3>
      <p className="text-xs sm:text-sm text-[var(--pc-text-muted)] m-0 leading-relaxed">
        {entry.what}
      </p>
      <p className="text-xs sm:text-sm text-[var(--pc-text-muted)] m-0 leading-relaxed">
        {entry.action}
      </p>
      {children}
    </div>
  );
}

export default function Guide({
  hash,
  billingMode,
  admin = false,
}: {
  hash: string;
  billingMode?: BillingMode;
  admin?: boolean;
}) {
  const metered = billingMode === "metered";
  const flowSteps = metered ? meteredFlowSteps : prepaidFlowSteps;
  const visiblePageTopics = pageTopics.filter((t) =>
    metered ? t !== "credits" : t !== "usage",
  );
  const visibleGlossaryTopics = glossaryTopics.filter((t) =>
    metered ? !prepaidOnlyGlossary.has(t) : t !== "usage-rate",
  );
  const [topic, setTopic] = useState<HelpTopic | null>(() =>
    guideTopicFromHash(hash),
  );
  const prefs = useHelpPrefs();
  const [resetNotice, setResetNotice] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setTopic(guideTopicFromHash(hash));
  }, [hash]);

  useEffect(() => {
    if (!topic) return;
    const target = document.getElementById(guideAnchor(topic));
    target?.scrollIntoView?.({ block: "start", behavior: "smooth" });
  }, [topic]);

  const openPages = Boolean(
    !topic || (pageTopics as readonly string[]).includes(topic),
  );
  const openGlossary = Boolean(
    !topic || (glossaryTopics as readonly string[]).includes(topic),
  );
  const isAdminTopic = Boolean(
    topic && (adminTopics as readonly string[]).includes(topic),
  );
  const showAdminSection = admin || isAdminTopic;
  const openAdmin = Boolean(!topic || isAdminTopic);

  const restoreTips = async () => {
    setBusy(true);
    setResetNotice("");
    try {
      await showAllHelp();
      setResetNotice("All tips, walkthroughs, and page guides will appear again.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-5">
      <section className="panel flex flex-col gap-4" aria-labelledby="guide-title">
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <BookOpen size={18} className="text-[var(--pc-accent)] shrink-0" aria-hidden="true" />
            <h2 id="guide-title" className="m-0">
              How Drop works
            </h2>
          </div>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            {metered
              ? "Drop Enterprise hosts private PocketContext apps for your organization without servers or infrastructure setup."
              : "Drop hosts private PocketContext apps for you without servers, terminals, or monthly subscriptions."}
          </p>
        </div>

        <ol className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3 m-0 p-0 list-none">
          {flowSteps.map((step, index) => (
            <li
              key={step.title}
              className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3.5 flex flex-col gap-1.5"
            >
              <span
                aria-hidden="true"
                className="w-6 h-6 rounded-full bg-[var(--pc-accent-soft)] text-[var(--pc-accent)] text-xs font-bold grid place-items-center"
              >
                {index + 1}
              </span>
              <strong className="text-sm font-semibold text-[var(--pc-text)]">
                {step.title}
              </strong>
              <span className="text-xs text-[var(--pc-text-muted)] leading-relaxed">
                {step.detail}
              </span>
            </li>
          ))}
        </ol>
      </section>

      <section className="panel flex flex-col gap-3" aria-labelledby="guide-know">
        <h2 id="guide-know" className="m-0">
          Good to know
        </h2>
        <ul className="flex flex-col gap-2.5 text-sm text-[var(--pc-text-muted)] m-0 pl-5 list-disc">
          <li>
            <strong className="text-[var(--pc-text)]">
              Sleeping apps use zero compute credits.
            </strong>{" "}
            Your apps nap automatically when idle and wake up in seconds when you open them.
          </li>
          <li>
            <strong className="text-[var(--pc-text)]">
              Your apps are private by default.
            </strong>{" "}
            Each app has its own isolated disk and sign-in protection. Nothing is public unless you explicitly attach a custom domain or share a link.
          </li>
          <li>
            {metered ? (
              <>
                <strong className="text-[var(--pc-text)]">
                  Covered by your organization.
                </strong>{" "}
                No personal credit balance, checkout, or credit pauses apply. Credits simply measure compute, storage, and backup usage across your apps.
              </>
            ) : (
              <>
                <strong className="text-[var(--pc-text)]">
                  No card required to try.
                </strong>{" "}
                Your account starts with a small negative balance allowance so you can test apps first; anything used is settled from your first credit purchase.
              </>
            )}
          </li>
          <li>
            <strong className="text-[var(--pc-text)]">
              Need help or a higher limit?
            </strong>{" "}
            Open{" "}
            <a href={viewHashes.support} className="font-medium">
              Support
            </a>{" "}
            anytime to report a bug, ask a question, or request more app slots.
          </li>
        </ul>
      </section>

      <details open={openPages} className="panel">
        <summary
          id="guide-pages"
          className="text-base font-semibold cursor-pointer select-none text-[var(--pc-text)]"
        >
          Pages ({visiblePageTopics.length})
        </summary>
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3">
          {visiblePageTopics.map((item) => (
            <Entry key={item} topic={item} current={topic} metered={metered}>
              <a
                href={viewHashes[pageViews[item]]}
                className="inline-flex items-center gap-1 text-xs font-medium text-[var(--pc-accent)] hover:underline pt-1 no-underline w-fit"
              >
                Open {helpContent[item].name}
                <ArrowUpRight size={13} aria-hidden="true" />
              </a>
            </Entry>
          ))}
        </div>
      </details>

      <details open={openGlossary} className="panel">
        <summary
          id="guide-words"
          className="text-base font-semibold cursor-pointer select-none text-[var(--pc-text)]"
        >
          Words Drop uses ({visibleGlossaryTopics.length})
        </summary>
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3">
          {visibleGlossaryTopics.map((item) => (
            <Entry key={item} topic={item} current={topic} metered={metered} />
          ))}
        </div>
      </details>

      {showAdminSection && (
        <details open={openAdmin} className="panel">
          <summary
            id="guide-admin"
            className="text-base font-semibold cursor-pointer select-none text-[var(--pc-text)]"
          >
            Admin &amp; operations ({adminTopics.length})
          </summary>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-3">
            {adminTopics.map((item) => (
              <Entry key={item} topic={item} current={topic} metered={metered} />
            ))}
          </div>
        </details>
      )}

      <section className="panel flex items-center justify-between gap-3 flex-wrap" aria-labelledby="guide-tips">
        <div className="flex flex-col gap-1 min-w-0">
          <h3 id="guide-tips" className="m-0 text-sm font-semibold text-[var(--pc-text)]">
            Tips &amp; walkthroughs
          </h3>
          <p className="text-xs text-[var(--pc-text-muted)] m-0">
            {prefs.hiddenHelp.length > 0
              ? `${prefs.hiddenHelp.length} dismissed ${prefs.hiddenHelp.length === 1 ? "tip is" : "tips are"} hidden across your devices.`
              : "All first-time walkthroughs and page tips are currently enabled."}
          </p>
          {resetNotice && (
            <p role="status" className="text-xs text-[var(--pc-accent)] m-0 pt-0.5">
              {resetNotice}
            </p>
          )}
        </div>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy || prefs.hiddenHelp.length === 0}
          onClick={() => void restoreTips()}
        >
          <RotateCcw size={13} aria-hidden="true" />
          Show all tips again
        </Button>
      </section>
    </div>
  );
}
