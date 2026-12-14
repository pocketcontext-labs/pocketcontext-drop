import type { MeCredits } from "./dropApi";
import { supportNewHash, viewHashes } from "./routes";

export type AppLimitState = {
  appsCount: number;
  appLimit?: number;
  reached: boolean;
  nextStep: "add_credits" | "delete_app" | "";
  minTopUp: string;
  title: string;
  detail: string;
};

function pluralApps(n: number): string {
  return n === 1 ? "app" : "apps";
}

export function getAppLimitState(
  credits?: MeCredits,
  appsCountOverride?: number,
): AppLimitState {
  const appsCount = appsCountOverride ?? credits?.apps_count ?? 0;
  const appLimit = credits?.app_limit;
  const reached = Boolean(
    credits?.app_limit_reached ||
      (appLimit !== undefined && appsCount >= appLimit),
  );
  const minTopUp = credits?.min_top_up_label || "€5.00";
  const canUnlockWithCredits =
    credits?.app_limit_next_step === "add_credits" ||
    (credits?.app_limit_next_step === undefined &&
      reached &&
      credits !== undefined &&
      credits.balance <= 0 &&
      (credits.funded_app_limit ?? 0) > (credits.unfunded_app_limit ?? 0));
  const nextStep: AppLimitState["nextStep"] = !reached
    ? ""
    : canUnlockWithCredits
      ? "add_credits"
      : "delete_app";

  if (!reached || appLimit === undefined) {
    return {
      appsCount,
      appLimit,
      reached: false,
      nextStep: "",
      minTopUp,
      title: "",
      detail: "",
    };
  }

  const title =
    nextStep === "add_credits"
      ? `App limit reached (${appsCount} of ${appLimit} without credits)`
      : `App limit reached (${appsCount} of ${appLimit})`;

  const fundedLimit = credits?.funded_app_limit ?? appLimit;
  const fallbackDetail =
    nextStep === "add_credits"
      ? appLimit === 0
        ? `Add credits (from ${minTopUp}) to create apps. Accounts with a positive credit balance can create up to ${fundedLimit} ${pluralApps(fundedLimit)}.`
        : `Add credits (from ${minTopUp}) to create up to ${fundedLimit} ${pluralApps(fundedLimit)}, or delete an unused app.`
      : "Delete an unused app or contact support to request a higher limit.";

  return {
    appsCount,
    appLimit,
    reached: true,
    nextStep,
    minTopUp,
    title,
    detail: credits?.app_limit_message || fallbackDetail,
  };
}

export function AppLimitBanner({
  credits,
  appsCount,
  context,
}: {
  credits?: MeCredits;
  appsCount?: number;
  context: "apps" | "catalog" | "create";
}) {
  const limit = getAppLimitState(credits, appsCount);
  if (!limit.reached) return null;

  return (
    <div
      className="panel credit-banner credit-banner-warn app-limit-banner"
      role="status"
      id={`app-limit-notice-${context}`}
    >
      <div className="credit-banner-body">
        <strong>{limit.title}</strong>
        <span> {limit.detail}</span>
      </div>
      <div className="app-limit-actions">
        {limit.nextStep === "add_credits" && (
          <a className="button primary app-limit-cta" href={viewHashes.credits}>
            Add credits
          </a>
        )}
        {context !== "apps" && (
          <a
            className={
              limit.nextStep === "add_credits"
                ? "button secondary app-limit-cta"
                : "button primary app-limit-cta"
            }
            href={viewHashes.apps}
          >
            Manage your apps
          </a>
        )}
        <a
          className={
            limit.nextStep === "delete_app" && context === "apps"
              ? "button primary app-limit-cta"
              : "button secondary app-limit-cta"
          }
          href={supportNewHash({
            kind: "billing",
            subject: "Request app limit increase",
            source: "app_limit_banner",
          })}
        >
          Request higher limit
        </a>
      </div>
    </div>
  );
}
