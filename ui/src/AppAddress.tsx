import CopyButton from "./CopyButton";
import type { App } from "./dropApi";

export function appURL(hostname?: string): string {
  if (!hostname || !/^[a-z0-9-]+(?:\.[a-z0-9-]+)+$/i.test(hostname)) return "";
  return "https://" + hostname;
}

/** Official workspaces configured for this Drop can start federated sign-in directly. */
export function appOpenURL(app: App): string {
  const url = appURL(app.hostname);
  if (!url || app.archived || (app.product !== "crew" && app.product !== "atlas")) return url;
  try {
    const configuration = JSON.parse(app.env.POCKETCONTEXT_IDENTITY_LOGIN ?? "null");
    if (configuration?.issuer === location.origin) return url + "/api/drop/sign-in";
  } catch {
    // An unavailable configuration leaves the workspace's normal entry point usable.
  }
  return url;
}

/** A user can follow or copy the assigned address before their app finishes starting. */
export default function AppAddress({ hostname }: { hostname?: string }) {
  const url = appURL(hostname);
  if (!url) return null;
  return (
    <span className="app-address">
      <a href={url} target="_blank" rel="noreferrer">{url}</a>
      <CopyButton icon key={url} text={url} label="Copy app URL" />
    </span>
  );
}
