import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import CopyButton from "./CopyButton";
import { formatCredits } from "./creditRunway";
import { dropApi, type App, type BillingMode, type CustomDomainDetail, type CustomDomainView } from "./dropApi";
import { message } from "./errors";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";

function formatDomainPrice(view: CustomDomainView | null): string {
  const micro = view?.daily_microcredits ?? 4_000_000;
  return `${formatCredits(micro)} credits/day`;
}

function formatGraceDeadline(unixSeconds: number): string {
  const date = new Date(unixSeconds * 1000);
  const diffHours = Math.max(0, Math.ceil((unixSeconds * 1000 - Date.now()) / 3600000));
  const days = Math.floor(diffHours / 24);
  const hours = diffHours % 24;
  const remaining = days > 0 ? `${days}d ${hours}h` : `${hours}h`;
  return `${date.toLocaleDateString(undefined, { month: "short", day: "numeric" })} (${remaining} left)`;
}

function normalizeHostnameInput(raw: string): string {
  let s = raw.trim();
  if (s.includes("://")) {
    try {
      const u = new URL(s);
      if (u.hostname) s = u.hostname;
    } catch {
      // let backend validate
    }
  } else {
    const idx = s.search(/[/?#]/);
    if (idx >= 0) s = s.slice(0, idx);
  }
  return s.toLowerCase().replace(/\.+$/, "");
}

function looksLikeApex(host: string): boolean {
  const h = normalizeHostnameInput(host);
  if (!h || !h.includes(".")) return false;
  return h.split(".").length === 2;
}

function dnsStepStatus(domain: CustomDomainDetail): "done" | "warn" | "pending" {
  if (domain.state === "active") return "done";
  const recs = domain.required_records || [];
  if (recs.length > 0 && recs.every((r) => r.verified === true)) return "done";
  if (recs.some((r) => r.verified === false && r.observed)) return "warn";
  return "pending";
}

function sslStepStatus(domain: CustomDomainDetail): "done" | "failed" | "pending" {
  if (domain.state === "active" || domain.ssl_status === "active") return "done";
  if (domain.state === "failed") return "failed";
  return "pending";
}

function CompactCopy({ value, label }: { value: string; label: string }) {
  const [copied, setCopied] = useState(false);
  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore if clipboard blocked
    }
  }
  return (
    <button
      type="button"
      className={copied ? "cd-copy-icon copied" : "cd-copy-icon"}
      aria-label={copied ? "Copied" : label}
      title={copied ? "Copied!" : label}
      onClick={() => void copy()}
    >
      <svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
        {copied ? (
          <path d="m4 12 5 5L20 6" />
        ) : (
          <>
            <rect x="8" y="8" width="12" height="13" rx="2" />
            <path d="M15 5V3H3v13h2" />
          </>
        )}
      </svg>
    </button>
  );
}

const AUTO_POLL_MS = 12_000;

export function AppCustomDomainPanel({
  app,
  onChanged,
  billingMode,
}: {
  app: App;
  onChanged?: () => void;
  billingMode?: BillingMode;
}) {
  const metered = billingMode === "metered";
  const [view, setView] = useState<CustomDomainView | null>(null);
  const [hostname, setHostname] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [showRecordsWhenActive, setShowRecordsWhenActive] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const panelRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const scrolledRef = useRef(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const next = await dropApi.getCustomDomain(app.id);
      setView(next);
      setError("");
    } catch (err) {
      setError(message(err));
    } finally {
      setLoading(false);
    }
  }, [app.id]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (scrolledRef.current || loading) return;
    if (!location.hash.includes("section=custom-domain")) return;
    scrolledRef.current = true;
    panelRef.current?.scrollIntoView({ behavior: "smooth", block: "center" });
    if (!view?.domain) {
      window.setTimeout(() => inputRef.current?.focus(), 250);
    }
  }, [loading, view]);

  const pendingState = view?.domain?.state === "pending";
  useEffect(() => {
    if (!pendingState) return;
    let cancelled = false;
    const id = window.setInterval(() => {
      if (cancelled) return;
      void dropApi
        .checkCustomDomain(app.id)
        .then((next) => {
          if (cancelled) return;
          setView(next);
          if (next.domain?.state === "active") {
            setNotice(`Live! ${next.domain.hostname} is active with HTTPS.`);
            onChanged?.();
          }
        })
        .catch(() => {
          // keep polling quietly
        });
    }, AUTO_POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(id);
    };
  }, [app.id, onChanged, pendingState]);

  async function onAttach(event: FormEvent) {
    event.preventDefault();
    const cleaned = normalizeHostnameInput(hostname);
    if (busy || !cleaned) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const next = await dropApi.setCustomDomain(app.id, cleaned);
      setView(next);
      setHostname("");
      setNotice(
        next.domain?.state === "active"
          ? `${next.domain.hostname} is live with HTTPS.`
          : `Added ${next.domain?.hostname}. Save the DNS record${(next.domain?.required_records.length ?? 0) === 1 ? "" : "s"} below — we check automatically every 12 seconds.`,
      );
      onChanged?.();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  async function onCheck() {
    if (busy) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const next = await dropApi.checkCustomDomain(app.id);
      setView(next);
      setNotice(
        next.domain?.state === "active"
          ? `Verified! ${next.domain.hostname} is live with HTTPS.`
          : next.domain?.state === "paused"
            ? "Still paused — add credits first, and this custom domain will reactivate automatically."
            : "DNS checked. Still waiting for propagation or certificate activation.",
      );
      onChanged?.();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  async function onRemove() {
    if (busy) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await dropApi.deleteCustomDomain(app.id);
      setConfirmRemove(false);
      setShowRecordsWhenActive(false);
      await load();
      setNotice(
        metered
          ? "Custom domain removed. Daily metering stopped."
          : "Custom domain removed. Daily billing stopped.",
      );
      onChanged?.();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  const domain = view?.domain ?? null;
  const priceLabel = formatDomainPrice(view);
  const dnsStep = domain ? dnsStepStatus(domain) : "pending";
  const sslStep = domain ? sslStepStatus(domain) : "pending";
  const isPaused = domain?.state === "paused";
  const showRecords = Boolean(domain && ((domain.state !== "active" && !isPaused) || showRecordsWhenActive));
  const showEdgeErrors = Boolean(
    domain?.edge_errors?.length &&
      (domain.state === "failed" || (domain.state === "pending" && dnsStep === "done")),
  );

  return (
    <div className="cd-panel" id="custom-domain" ref={panelRef}>
      <div className="cd-header">
        <div className="inline-flex items-center gap-1">
          <h2>Custom domain</h2>
          <Help topic="custom-domain" />
        </div>
        <span className="cd-price">
          {metered
            ? `${priceLabel} · metered daily`
            : `${priceLabel} · prepaid daily (non-refundable) · auto-pauses when credits run out`}
        </span>
      </div>
      {!domain && (
        <div className="mb-3">
          <PageExplainer id={helpIds.page("custom_domain")} topic="custom-domain" />
        </div>
      )}

      {loading && !view ? (
        <p className="quiet" style={{ margin: 0 }}>Loading custom domain…</p>
      ) : (
        <>
          {view && !view.supported && (
            <p className="quiet" style={{ margin: 0 }}>
              {view.unsupported_reason || "This release does not declare custom_domain_v1 support."}
            </p>
          )}

          {view && view.supported && !view.provider_available && !domain && (
            <p className="quiet" style={{ margin: 0 }}>
              Custom domains require Cloudflare for SaaS to be configured on this Drop server.
            </p>
          )}

          {domain ? (
            <>
              <div className="cd-domain-bar">
                {domain.state === "active" ? (
                  <a href={`https://${domain.hostname}`} target="_blank" rel="noreferrer" className="cd-domain-host">
                    https://{domain.hostname}
                  </a>
                ) : (
                  <span className="cd-domain-host">{domain.hostname}</span>
                )}
                <span
                  className={`route-chip route-chip-${
                    domain.state === "active"
                      ? "serving"
                      : domain.state === "failed" || domain.state === "paused"
                        ? "failed"
                        : "pending"
                  }`}
                >
                  {domain.state === "active"
                    ? "Live"
                    : domain.state === "paused"
                      ? "Paused · no credits"
                      : domain.state === "failed"
                        ? "Needs attention"
                        : "Waiting for DNS"}
                </span>
                {domain.dns_provider?.name ? (
                  <span className="quiet" style={{ fontSize: "13px" }}>
                    DNS provider: <strong>{domain.dns_provider.name}</strong>
                  </span>
                ) : null}
              </div>

              {isPaused ? (
                <div className="cd-tip" role="alert">
                  <strong>Custom domain paused</strong> — your positive credit balance fell below 1 prepaid day ({priceLabel}; overdraft cannot be used for custom domains). Disabled on Cloudflare so it incurs no cost.{" "}
                  <a href="#/credits">Add credits</a> and it will reactivate automatically with your existing DNS records
                  {domain.grace_until && domain.grace_until > 0
                    ? ` (saved until ${formatGraceDeadline(domain.grace_until)}).`
                    : "."}
                </div>
              ) : (
                <div className="cd-steps">
                  <div className={`cd-step ${dnsStep === "done" ? "cd-step-done" : dnsStep === "warn" ? "cd-step-warn" : ""}`}>
                    <div className="cd-step-title">
                      {dnsStep === "done" ? "✓" : "1."} DNS records
                    </div>
                    <div className="cd-step-sub">
                      {dnsStep === "done"
                        ? "Confirmed"
                        : dnsStep === "warn"
                          ? "Different target found"
                          : "Waiting for DNS…"}
                    </div>
                  </div>
                  <div className={`cd-step ${sslStep === "done" ? "cd-step-done" : sslStep === "failed" ? "cd-step-warn" : ""}`}>
                    <div className="cd-step-title">
                      {sslStep === "done" ? "✓" : "2."} HTTPS certificate
                    </div>
                    <div className="cd-step-sub">
                      {sslStep === "done"
                        ? "Issued & active"
                        : sslStep === "failed"
                          ? "Validation failed"
                          : "Issuing automatically…"}
                    </div>
                  </div>
                  <div className={`cd-step ${domain.state === "active" ? "cd-step-done" : ""}`}>
                    <div className="cd-step-title">
                      {domain.state === "active" ? "✓" : "3."} Live domain
                    </div>
                    <div className="cd-step-sub">
                      {domain.state === "active"
                        ? `Serving https://${domain.hostname}`
                        : "Activates automatically"}
                    </div>
                  </div>
                </div>
              )}

              {!isPaused && domain.state !== "active" && domain.dns_provider?.proxy_note ? (
                <p className="cd-tip">
                  <strong>{domain.dns_provider.name} tip:</strong> {domain.dns_provider.proxy_note}
                </p>
              ) : null}

              {!isPaused && domain.state !== "active" && domain.is_apex && domain.dns_provider?.apex_note ? (
                <p role="alert" style={{ margin: 0, fontSize: "13px" }}>
                  {domain.dns_provider.apex_note}
                </p>
              ) : null}

              {showEdgeErrors && (
                <div role="alert" style={{ fontSize: "13px" }}>
                  {domain.edge_errors?.map((e, i) => (
                    <div key={i}>{e}</div>
                  ))}
                </div>
              )}

              {domain.required_records.length > 0 && showRecords && (
                <div style={{ display: "grid", gap: "8px" }}>
                  <p className="quiet" style={{ margin: 0, fontSize: "13px" }}>
                    Add {domain.required_records.length === 1 ? "this DNS record" : "these DNS records"} in{" "}
                    <strong>{domain.dns_provider?.name || "your DNS provider"}</strong>
                    {domain.apex_domain
                      ? ` (paste the bold Host — most DNS dashboards add .${domain.apex_domain} automatically)`
                      : ""}
                    :
                  </p>
                  <div className="cd-table-wrap">
                    <table className="cd-table">
                      <thead>
                        <tr>
                          <th className="cd-col-type">Type</th>
                          <th className="cd-col-host">Host / Name</th>
                          <th className="cd-col-target">Target / Value</th>
                          <th className="cd-col-status">Status</th>
                        </tr>
                      </thead>
                      <tbody>
                        {domain.required_records.map((rec) => {
                          const shortName = rec.relative_name || rec.name;
                          const hasDifferentFull = shortName !== rec.name;
                          return (
                            <tr key={rec.name}>
                              <td className="cd-col-type">
                                <span className="cd-type-badge">{rec.type}</span>
                              </td>
                              <td className="cd-col-host">
                                <div className="cd-copy-row">
                                  <span className="cd-code"><strong>{shortName}</strong></span>
                                  <CompactCopy value={shortName} label={`Copy host ${shortName}`} />
                                </div>
                                {hasDifferentFull && (
                                  <div className="cd-full-hint" title={rec.name}>
                                    Full: {rec.name}
                                  </div>
                                )}
                              </td>
                              <td className="cd-col-target">
                                <div className="cd-copy-row">
                                  <span className="cd-code">{rec.target}</span>
                                  <CompactCopy value={rec.target} label={`Copy target ${rec.target}`} />
                                </div>
                              </td>
                              <td className="cd-col-status">
                                {rec.verified === true ? (
                                  <span className="cd-status-ok">✓ Confirmed</span>
                                ) : rec.verified === false && rec.observed ? (
                                  <span className="cd-status-warn" title={`Found: ${rec.observed}`}>
                                    Different target
                                  </span>
                                ) : (
                                  <span className="cd-status-wait">Not visible yet</span>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}

              <div className="cd-actions">
                <button type="button" className="secondary" disabled={busy} onClick={() => void onCheck()}>
                  {busy ? "Checking…" : isPaused ? "Check & reactivate" : "Check DNS now"}
                </button>
                {(domain.state === "active" || isPaused) && domain.required_records.length > 0 && (
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => setShowRecordsWhenActive((v) => !v)}
                  >
                    {showRecordsWhenActive ? "Hide DNS records" : "View DNS records"}
                  </button>
                )}
                {domain.dns_setup_prompt && domain.state !== "active" && !isPaused && (
                  <CopyButton text={domain.dns_setup_prompt} label="Copy AI DNS setup guide" size="md" />
                )}
                {!confirmRemove ? (
                  <button
                    type="button"
                    className="danger-outline"
                    disabled={busy}
                    onClick={() => setConfirmRemove(true)}
                  >
                    Remove domain
                  </button>
                ) : (
                  <>
                    <button type="button" className="danger" disabled={busy} onClick={() => void onRemove()}>
                      Confirm remove {domain.hostname}
                    </button>
                    <button
                      type="button"
                      className="secondary"
                      disabled={busy}
                      onClick={() => setConfirmRemove(false)}
                    >
                      Cancel
                    </button>
                  </>
                )}
              </div>
            </>
          ) : (
            view?.supported &&
            view.provider_available && (
              <form onSubmit={onAttach} style={{ display: "grid", gap: "8px" }}>
                {app.product === "sites" && (
                  <p className="cd-tip">
                    <strong>Required to publish your site publicly:</strong> Your Drop URL stays
                    strictly private for the PocketContext Sites app and MCP. Connect your own
                    domain here (or via Drop MCP) to serve your published releases over HTTPS.
                    {!metered && " Requires positive Drop credits (overdraft cannot be used)."}
                  </p>
                )}
                <div style={{ display: "flex", gap: "8px", flexWrap: "wrap" }}>
                  <input
                    ref={inputRef}
                    type="text"
                    placeholder={app.product === "sites" ? "www.yourdomain.com" : "go.yourdomain.com"}
                    value={hostname}
                    onChange={(e) => setHostname(e.target.value)}
                    disabled={busy}
                    aria-label="Custom domain hostname"
                    style={{ minWidth: "240px", flex: "1 1 240px" }}
                  />
                  <button type="submit" className="primary" disabled={busy || !hostname.trim()}>
                    {busy ? "Connecting…" : "Connect domain"}
                  </button>
                </div>
                <p className="quiet" style={{ margin: 0, fontSize: "13px" }}>
                  Tip: A subdomain like{" "}
                  <code>{app.product === "sites" ? "www.yourdomain.com" : "go.yourdomain.com"}</code>{" "}
                  works with every DNS provider in ~2 minutes.
                  {looksLikeApex(hostname)
                    ? " Root domains (@) require a DNS provider with ALIAS/ANAME or CNAME flattening (such as Cloudflare, Namecheap, or Porkbun)."
                    : ""}
                </p>
              </form>
            )
          )}

          {notice && (
            <p className="quiet" role="status" style={{ margin: 0, fontSize: "13px" }}>
              {notice}
            </p>
          )}
          {error && (
            <p role="alert" style={{ margin: 0 }}>
              {error}
            </p>
          )}
        </>
      )}
    </div>
  );
}
