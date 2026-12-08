import type { ReactNode } from "react";
import CopyButton from "./CopyButton";
import type { App } from "./dropApi";

function ExternalIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M5 11 11 5M6 5h5v5" />
    </svg>
  );
}

export function appURL(hostname?: string): string {
  if (!hostname || !/^[a-z0-9-]+(?:\.[a-z0-9-]+)+$/i.test(hostname)) return "";
  return "https://" + hostname;
}

/** Apps configured with this Drop's managed identity env can start federated sign-in directly. */
export function appOpenURL(app: App): string {
  const url = appURL(app.hostname);
  if (!url || app.archived) return url;
  try {
    const raw = app.env.DROP_IDENTITY_LOGIN ?? app.env.POCKETCONTEXT_IDENTITY_LOGIN ?? "null";
    const configuration = JSON.parse(raw);
    if (configuration?.issuer === location.origin) {
      const loginPath = app.identity_login_path || "/api/drop/sign-in";
      return url + loginPath;
    }
  } catch {
    // An unavailable configuration leaves the workspace's normal entry point usable.
  }
  return url;
}

export type AddressStatusChip = {
  label: string;
  tone: "pending" | "serving" | "failed";
};

/** A user can follow or copy the assigned address before their app finishes starting. */
export default function AppAddress({
  hostname,
  statusChip,
  prefixLabel,
  showOpenLink,
  copyLabel,
}: {
  hostname?: string;
  statusChip?: AddressStatusChip;
  prefixLabel?: ReactNode;
  showOpenLink?: boolean;
  copyLabel?: string;
}) {
  const url = appURL(hostname);
  if (!url) return null;
  return (
    <span className="app-address" data-route-tone={statusChip?.tone}>
      {prefixLabel && <span className="app-address-label">{prefixLabel}</span>}
      <a className="app-address-url" href={url} target="_blank" rel="noreferrer">{url}</a>
      {statusChip && (
        <span className={`route-chip route-chip-${statusChip.tone}`}>
          {statusChip.label}
        </span>
      )}
      <span className="app-address-actions">
        {showOpenLink && (
          <a
            className="button secondary app-address-open"
            href={url}
            target="_blank"
            rel="noreferrer"
            aria-label={`Open ${hostname}`}
            title={`Open https://${hostname}`}
          >
            <ExternalIcon />
          </a>
        )}
        <CopyButton icon key={url} text={url} label={copyLabel ?? "Copy app URL"} />
      </span>
    </span>
  );
}
