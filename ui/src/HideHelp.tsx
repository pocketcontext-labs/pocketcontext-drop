import { useRef } from "react";
import { ArrowUpRight, Lightbulb } from "lucide-react";
import { guideHash, helpContent, type HelpTopic } from "./helpContent";
import { isHelpHidden, setHelpHidden, useHelpPrefs } from "./helpPrefs";

export const helpIds = {
  getStarted: "apps.get_started",
  page: (view: string) => `page.${view}`,
} as const;

/**
 * Crew-style "Don't show this again" checkbox backed by server-side user prefs.
 * Ticking it saves immediately across devices while keeping the current card
 * visible until the user navigates away, so nothing jumps unexpectedly.
 */
export default function HideHelp({
  id,
  className,
}: {
  id: string;
  className?: string;
}) {
  const prefs = useHelpPrefs();
  return (
    <label className={`drop-hide-help${className ? ` ${className}` : ""}`}>
      <input
        type="checkbox"
        checked={isHelpHidden(prefs, id)}
        onChange={(e) => void setHelpHidden(id, e.target.checked)}
      />
      <span>Don&apos;t show this again</span>
    </label>
  );
}

/**
 * Decides once (when prefs finish loading) whether an auto-shown help banner
 * should appear on this visit. Checking "Don't show this again" leaves it in
 * place until the user leaves the page.
 */
export function useHelpShown(id: string): boolean {
  const prefs = useHelpPrefs();
  const decided = useRef<boolean | null>(null);
  const lastReset = useRef(prefs.resetVersion);
  if (lastReset.current !== prefs.resetVersion) {
    lastReset.current = prefs.resetVersion;
    decided.current = !isHelpHidden(prefs, id);
  } else if (decided.current === null && prefs.loaded) {
    decided.current = !isHelpHidden(prefs, id);
  }
  return decided.current ?? false;
}

/**
 * Calm, dismissible first-time explainer card placed at the top of a page.
 * Explains the page in plain non-technical language, links to the full Guide,
 * and remembers "Don't show this again" per account on the server.
 */
export function PageExplainer({
  id,
  topic,
  title,
  summary,
  detail,
}: {
  id: string;
  topic: HelpTopic;
  title?: string;
  summary?: string;
  detail?: string;
}) {
  const shown = useHelpShown(id);
  if (!shown) return null;
  const entry = helpContent[topic];
  return (
    <aside
      className="drop-page-explainer rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3.5 sm:p-4 flex flex-col gap-2.5"
      aria-label={`About ${title || entry.name}`}
    >
      <div className="flex items-start gap-2.5">
        <Lightbulb
          size={16}
          className="text-[var(--pc-accent)] shrink-0 mt-0.5"
          aria-hidden="true"
        />
        <div className="flex flex-col gap-1 min-w-0 text-xs sm:text-sm">
          <strong className="text-[var(--pc-text)] font-semibold">
            {title || `How ${entry.name} works`}
          </strong>
          <p className="m-0 text-[var(--pc-text-muted)] leading-relaxed">
            {summary || entry.what}
          </p>
          {(detail || entry.action) && (
            <p className="m-0 text-[var(--pc-text-muted)] leading-relaxed">
              {detail || entry.action}
            </p>
          )}
        </div>
      </div>
      <div className="flex items-center justify-between gap-3 flex-wrap pt-2 border-t border-[var(--pc-border)]">
        <HideHelp id={id} />
        <a
          href={guideHash(topic)}
          className="inline-flex items-center gap-1 text-xs font-medium text-[var(--pc-accent)] hover:underline no-underline"
        >
          Read in Guide
          <ArrowUpRight size={13} aria-hidden="true" />
        </a>
      </div>
    </aside>
  );
}
