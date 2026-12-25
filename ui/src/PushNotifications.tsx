import { useCallback, useEffect, useState } from "react";
import {
  Bell,
  BellOff,
  BellRing,
  CheckCircle2,
  Send,
  Smartphone,
  Trash2,
  X,
} from "lucide-react";
import {
  dropApi,
  type PushStatusResult,
  type PushSubscriptionView,
  type PushTopic,
  type Role,
} from "./dropApi";
import { message } from "./errors";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { viewHashes } from "./routes";
import { Button } from "./components/ui/primitives";
import { toast } from "./components/ui/toast";

function topicMeta(topic: PushTopic, role?: Role): { label: string; description: string } {
  switch (topic) {
    case "incidents":
      if (role === "developer") {
        return {
          label: "Custom app incidents",
          description:
            "Crash loops, degraded phases, HTTP 5xx spikes, memory/OOM alerts, and backup or schedule failures on your custom apps.",
        };
      }
      return {
        label: "Platform & catalog incidents",
        description:
          "New offline nodes, unexpected reboots, replica barriers, critical app failures, and DNS/webhook errors.",
      };
    case "inbox":
      return {
        label: "Action Inbox approvals & alerts",
        description:
          "New pending human-in-the-loop approvals and Flow workflows needing attention.",
      };
    case "doorbell":
      return {
        label: "App doorbell (Forms, Sites, Crew)",
        description:
          "Instant alerts when your apps ring their doorbell (new form submissions, site activity, workspace updates).",
      };
    case "support":
      return {
        label: "Support tickets & replies",
        description:
          role === "admin"
            ? "New customer support tickets and customer replies."
            : "Replies from Drop support on your open tickets.",
      };
  }
}

export function isAppleMobile(): boolean {
  if (typeof navigator === "undefined") return false;
  const ua = navigator.userAgent || "";
  if (/iPhone|iPad|iPod/i.test(ua)) return true;
  // iPadOS 13+ reports Macintosh in UA with touch points > 1.
  return navigator.platform === "MacIntel" && (navigator.maxTouchPoints ?? 0) > 1;
}

export function isStandalonePWA(): boolean {
  if (typeof window === "undefined") return false;
  const nav = navigator as Navigator & { standalone?: boolean };
  if (nav.standalone === true) return true;
  if (typeof window.matchMedia === "function") {
    return window.matchMedia("(display-mode: standalone)").matches;
  }
  return false;
}

export function browserPushSupported(): boolean {
  return (
    typeof window !== "undefined" &&
    "serviceWorker" in navigator &&
    "PushManager" in window &&
    "Notification" in window
  );
}

export function detectDeviceLabel(): string {
  if (typeof navigator === "undefined") return "Browser device";
  const ua = navigator.userAgent || "";
  if (/iPhone/i.test(ua)) return "iPhone Safari";
  if (/iPad/i.test(ua) || (navigator.platform === "MacIntel" && (navigator.maxTouchPoints ?? 0) > 1)) {
    return "iPad Safari";
  }
  if (/Android/i.test(ua)) return "Android Browser";
  if (/Edg\//i.test(ua)) return "Microsoft Edge";
  if (/Firefox\//i.test(ua)) return "Firefox";
  if (/Chrome\//i.test(ua)) return "Chrome";
  if (/Safari\//i.test(ua)) return "Mac Safari";
  return "Browser device";
}

export function urlBase64ToUint8Array(base64URL: string): Uint8Array<ArrayBuffer> {
  const padded = base64URL.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (base64URL.length % 4)) % 4);
  const raw = atob(padded);
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}

export function arrayBufferToBase64URL(buf: ArrayBuffer | null): string {
  if (!buf) return "";
  const bytes = new Uint8Array(buf);
  let bin = "";
  for (let i = 0; i < bytes.length; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function keysEqual(a: Uint8Array, b: Uint8Array): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

async function getActiveRegistration(): Promise<ServiceWorkerRegistration | undefined> {
  if (!browserPushSupported()) return undefined;
  try {
    const reg = await navigator.serviceWorker.getRegistration();
    if (reg) return reg;
  } catch {
    // Fall through to root-scoped lookup.
  }
  try {
    return await navigator.serviceWorker.getRegistration("/");
  } catch {
    return undefined;
  }
}

async function subscribeCurrentBrowser(
  publicKey: string,
  label: string,
  topics: PushTopic[],
): Promise<{ id: string; endpoint: string }> {
  const reg = await navigator.serviceWorker.register("/sw.js", { scope: "/" });
  await navigator.serviceWorker.ready;
  const appServerKey = urlBase64ToUint8Array(publicKey);

  let sub = await reg.pushManager.getSubscription();
  if (sub && sub.options?.applicationServerKey) {
    const existingKey = new Uint8Array(sub.options.applicationServerKey);
    if (!keysEqual(existingKey, appServerKey)) {
      await sub.unsubscribe().catch(() => {});
      sub = null;
    }
  }
  if (!sub) {
    sub = await reg.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: appServerKey,
    });
  }
  const p256dh = arrayBufferToBase64URL(sub.getKey("p256dh"));
  const auth = arrayBufferToBase64URL(sub.getKey("auth"));
  if (!sub.endpoint || !p256dh || !auth) {
    throw new Error("Your browser returned an incomplete push subscription.");
  }
  const res = await dropApi.pushSubscribe({
    endpoint: sub.endpoint,
    p256dh,
    auth,
    label: label.trim() || detectDeviceLabel(),
    topics,
  });
  return { id: res.subscription.id, endpoint: sub.endpoint };
}

function formatShortTime(iso?: string): string {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return iso;
  return new Date(ms).toLocaleString();
}

export default function PushNotifications({ role }: { role?: Role } = {}) {
  const [status, setStatus] = useState<PushStatusResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [testingId, setTestingId] = useState<string>("");
  const [deviceLabel, setDeviceLabel] = useState(() => detectDeviceLabel());
  const [selectedTopics, setSelectedTopics] = useState<PushTopic[]>([]);
  const [localEndpoint, setLocalEndpoint] = useState<string>("");
  const [permission, setPermission] = useState<NotificationPermission>(() =>
    typeof window !== "undefined" && "Notification" in window ? Notification.permission : "default",
  );

  const iosBrowserTab = isAppleMobile() && !isStandalonePWA();
  const supported = browserPushSupported();

  const refreshLocalSubscription = useCallback(async () => {
    if (!browserPushSupported()) {
      setLocalEndpoint("");
      return;
    }
    try {
      const reg = await getActiveRegistration();
      const sub = await reg?.pushManager.getSubscription();
      setLocalEndpoint(sub?.endpoint ?? "");
      setPermission(Notification.permission);
    } catch {
      setLocalEndpoint("");
    }
  }, []);

  const load = useCallback(async () => {
    setError("");
    try {
      const res = await dropApi.pushStatus();
      setStatus(res);
      setSelectedTopics((prev) =>
        prev.length > 0
          ? prev.filter((t) => res.available_topics.includes(t))
          : [...res.available_topics],
      );
    } catch (e) {
      setError(message(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
    void refreshLocalSubscription();
  }, [load, refreshLocalSubscription, role]);

  const toggleDraftTopic = (topic: PushTopic) => {
    setSelectedTopics((prev) => {
      if (prev.includes(topic)) {
        return prev.length > 1 ? prev.filter((t) => t !== topic) : prev;
      }
      return [...prev, topic];
    });
  };

  const handleEnableOnThisDevice = async () => {
    if (!status?.enabled || !status.public_key) return;
    setError("");
    setNotice("");
    setBusy(true);
    try {
      // CRITICAL iOS Safari requirement: requestPermission() must be invoked
      // directly inside the click event handler before any other await.
      let perm: NotificationPermission = Notification.permission;
      if (perm === "default") {
        perm = await Notification.requestPermission();
      }
      setPermission(perm);
      if (perm !== "granted") {
        setError(
          perm === "denied"
            ? "Notifications are blocked for Drop. Re-enable them in iOS Settings → Notifications → Drop (or your browser's site settings)."
            : "Notification permission was dismissed. Tap the button again to allow alerts.",
        );
        return;
      }
      const topics = selectedTopics.length > 0 ? selectedTopics : status.available_topics;
      const result = await subscribeCurrentBrowser(status.public_key, deviceLabel, topics);
      setLocalEndpoint(result.endpoint);
      setNotice("Push notifications enabled on this device.");
      toast({ title: "Push notifications enabled" });
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const handleSendTest = async (id?: string) => {
    setError("");
    setNotice("");
    setTestingId(id ?? "all");
    try {
      const res = await dropApi.pushTest(id);
      if (res.sent > 0 && res.failed === 0) {
        const msg =
          res.sent === 1
            ? "Test notification sent! Check your lock screen or notification center."
            : `Test notification sent to ${res.sent} devices.`;
        setNotice(msg);
        toast({ title: "Test notification sent" });
      } else if (res.sent > 0) {
        setNotice(`Sent to ${res.sent} device(s); ${res.failed} failed${res.removed ? ` (${res.removed} expired removed)` : ""}.`);
      } else {
        const detail = res.outcomes[0]?.error || "Push delivery failed.";
        setError(
          res.removed > 0
            ? `${detail} The expired subscription was removed — re-enable push on this device.`
            : detail,
        );
      }
      await load();
      await refreshLocalSubscription();
    } catch (e) {
      setError(message(e));
    } finally {
      setTestingId("");
    }
  };

  const handleToggleDeviceTopic = async (sub: PushSubscriptionView, topic: PushTopic) => {
    const next = sub.topics.includes(topic)
      ? sub.topics.filter((t) => t !== topic)
      : [...sub.topics, topic];
    if (next.length === 0) {
      setError("Keep at least one topic enabled, or remove the device.");
      return;
    }
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await dropApi.pushSubscribe({ id: sub.id, topics: next });
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const handleRemoveDevice = async (sub: PushSubscriptionView) => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await dropApi.pushUnsubscribe({ id: sub.id });
      if (localEndpoint && browserPushSupported()) {
        // If this was the only remaining device or matches current browser, also clear local SW subscription when removed.
        const remaining = (status?.subscriptions ?? []).filter((s) => s.id !== sub.id);
        if (remaining.length === 0) {
          const reg = await getActiveRegistration();
          const localSub = await reg?.pushManager.getSubscription().catch(() => null);
          await localSub?.unsubscribe().catch(() => {});
          setLocalEndpoint("");
        }
      }
      setNotice(`Removed ${sub.label || sub.endpoint_host}.`);
      await load();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const subscriptions = status?.subscriptions ?? [];

  return (
    <section className="panel flex flex-col gap-5" aria-labelledby="notifications-title">
      <div className="flex items-start justify-between gap-3 flex-wrap">
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <Bell size={18} className="text-[var(--pc-accent)]" aria-hidden="true" />
            <h2 id="notifications-title" className="m-0">
              Push Notifications
            </h2>
            <Help topic="notifications" />
          </div>
          <p className="text-sm text-[var(--pc-text-muted)] m-0">
            First-party Web Push alerts directly to your iPhone Home Screen Web App or desktop browser — no app store or third-party push service required.
          </p>
        </div>
        {status && (
          <span className={`pc-chip ${status.enabled ? "pc-chip--accent" : "pc-chip--neutral"}`}>
            {status.enabled
              ? subscriptions.length > 0
                ? `${subscriptions.length} ${subscriptions.length === 1 ? "device" : "devices"} registered`
                : "Ready to enable"
              : "Not configured"}
          </span>
        )}
      </div>

      <PageExplainer
        id={helpIds.page("notifications")}
        topic="notifications"
        title="How Push Notifications work"
      />

      {error && (
        <p role="alert" className="error m-0">
          {error}
        </p>
      )}
      {notice && (
        <p role="status" className="text-sm text-[var(--pc-accent)] m-0 flex items-center gap-1.5">
          <CheckCircle2 size={15} aria-hidden="true" />
          <span>{notice}</span>
        </p>
      )}

      {loading ? (
        <p role="status" className="text-sm text-[var(--pc-text-muted)] m-0">
          Loading notification settings…
        </p>
      ) : !status?.enabled ? (
        <div className="rounded-xl border border-dashed border-[var(--pc-border-strong)] p-5 text-sm text-[var(--pc-text-muted)] flex flex-col gap-1.5">
          <strong className="text-[var(--pc-text)]">Web Push is not configured on this server</strong>
          <p className="m-0">
            An instance operator can enable Web Push by generating VAPID keys with{" "}
            <code>drop vapid-keygen --env</code> and setting <code>DROP_VAPID_PUBLIC_KEY</code>,{" "}
            <code>DROP_VAPID_PRIVATE_KEY</code>, and <code>DROP_VAPID_SUBJECT</code>.
          </p>
        </div>
      ) : (
        <>
          {/* Current device setup */}
          <div className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-4 flex flex-col gap-4">
            <div className="flex items-center gap-2">
              <Smartphone size={16} className="text-[var(--pc-accent)] shrink-0" aria-hidden="true" />
              <h3 className="m-0 text-base font-semibold">This device</h3>
              <Help topic="web-push" />
            </div>

            {iosBrowserTab ? (
              <div className="rounded-lg border border-[var(--pc-border-strong)] bg-[var(--pc-surface)] p-3.5 text-sm flex flex-col gap-1.5" role="note">
                <strong>Install Drop to your Home Screen first</strong>
                <p className="m-0 text-[var(--pc-text-muted)] leading-relaxed">
                  On iPhone/iPad: tap <strong>Share → Add to Home Screen</strong>, then open Drop from your Home Screen to enable push notifications.
                </p>
              </div>
            ) : !supported ? (
              <div className="rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface)] p-3.5 text-sm text-[var(--pc-text-muted)] flex items-center gap-2">
                <BellOff size={16} aria-hidden="true" className="shrink-0" />
                <span>
                  This browser does not support Web Push notifications. Use Safari (Home Screen Web App on iOS 16.4+), Chrome, Firefox, or Edge.
                </span>
              </div>
            ) : (
              <>
                {permission === "denied" && (
                  <div className="rounded-lg border border-[var(--pc-danger)]/40 bg-[var(--pc-surface)] p-3.5 text-sm flex flex-col gap-1" role="alert">
                    <strong className="text-[var(--pc-danger)]">Notifications are blocked in browser settings</strong>
                    <p className="m-0 text-xs text-[var(--pc-text-muted)]">
                      Allow notifications for Drop in your browser&apos;s site permissions (or on iPhone: Settings → Notifications → Drop), then reload this page.
                    </p>
                  </div>
                )}

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <label className="flex flex-col gap-1">
                    <span className="text-xs font-medium text-[var(--pc-text-muted)]">
                      Device label
                    </span>
                    <input
                      type="text"
                      maxLength={80}
                      value={deviceLabel}
                      onChange={(e) => setDeviceLabel(e.target.value)}
                      placeholder="iPhone Safari"
                    />
                  </label>
                </div>

                <div className="flex flex-col gap-2">
                  <span className="text-xs font-medium text-[var(--pc-text-muted)]">
                    Notify me about
                  </span>
                  <div className="flex flex-col gap-2">
                    {status.available_topics.map((topic) => {
                      const meta = topicMeta(topic, role);
                      const checked = selectedTopics.includes(topic);
                      return (
                        <label
                          key={topic}
                          className="flex items-start gap-2.5 rounded-lg border border-[var(--pc-border)] bg-[var(--pc-surface)] px-3 py-2.5 cursor-pointer"
                        >
                          <input
                            type="checkbox"
                            className="mt-0.5"
                            checked={checked}
                            onChange={() => toggleDraftTopic(topic)}
                          />
                          <span className="flex flex-col gap-0.5 min-w-0">
                            <span className="text-sm font-medium text-[var(--pc-text)]">
                              {meta.label}
                            </span>
                            <span className="text-xs text-[var(--pc-text-muted)]">
                              {meta.description}
                            </span>
                          </span>
                        </label>
                      );
                    })}
                  </div>
                </div>

                <div className="flex flex-col sm:flex-row sm:items-center gap-2">
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    className="w-full sm:w-auto max-w-full whitespace-normal! text-center"
                    disabled={busy || permission === "denied"}
                    onClick={() => void handleEnableOnThisDevice()}
                  >
                    <BellRing size={14} aria-hidden="true" className="shrink-0" />
                    <span>
                      {busy
                        ? "Saving…"
                        : localEndpoint
                          ? "Update this device"
                          : "Enable on this device"}
                    </span>
                  </Button>
                  {subscriptions.length > 0 && (
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="w-full sm:w-auto max-w-full"
                      disabled={busy || testingId !== ""}
                      onClick={() => void handleSendTest()}
                    >
                      <Send size={14} aria-hidden="true" className="shrink-0" />
                      <span>{testingId === "all" ? "Sending…" : "Send test notification"}</span>
                    </Button>
                  )}
                </div>
              </>
            )}
          </div>

          {/* Registered devices */}
          <div className="flex flex-col gap-3">
            <h3 className="m-0 text-base font-semibold">Registered devices</h3>
            {subscriptions.length === 0 ? (
              <p className="text-sm text-[var(--pc-text-muted)] m-0">
                No devices registered yet. Enable push notifications above to receive alerts on your phone or desktop.
              </p>
            ) : (
              <div className="divide-y divide-[var(--pc-border)] rounded-xl border border-[var(--pc-border)] overflow-hidden">
                {subscriptions.map((sub) => (
                  <div
                    key={sub.id}
                    className="p-4 bg-[var(--pc-surface)] flex flex-col gap-3"
                  >
                    <div className="flex items-start justify-between gap-3 flex-wrap">
                      <div className="flex flex-col gap-1 min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                          <span className="text-sm font-medium text-[var(--pc-text)]">
                            {sub.label || sub.endpoint_host}
                          </span>
                          <code className="text-xs text-[var(--pc-text-muted)]">
                            {sub.endpoint_host}
                          </code>
                          {sub.fail_count > 0 && (
                            <span className="pc-chip pc-chip--warn">
                              {sub.fail_count} failed
                            </span>
                          )}
                        </div>
                        <div className="text-xs text-[var(--pc-text-muted)] flex items-center gap-x-3 gap-y-1 flex-wrap">
                          <span>Added {formatShortTime(sub.created)}</span>
                          {sub.last_ok_at && (
                            <span>Last delivered {formatShortTime(sub.last_ok_at)}</span>
                          )}
                          {sub.last_error && (
                            <span className="text-[var(--pc-danger)]">
                              Last error: {sub.last_error}
                            </span>
                          )}
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          disabled={busy || testingId !== ""}
                          onClick={() => void handleSendTest(sub.id)}
                        >
                          <Send size={13} aria-hidden="true" />
                          {testingId === sub.id ? "Sending…" : "Test"}
                        </Button>
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          disabled={busy}
                          aria-label={`Remove ${sub.label || sub.endpoint_host}`}
                          onClick={() => void handleRemoveDevice(sub)}
                        >
                          <Trash2 size={13} aria-hidden="true" />
                          Remove
                        </Button>
                      </div>
                    </div>

                    <div className="flex items-center gap-3 flex-wrap text-xs">
                      <span className="text-[var(--pc-text-muted)] font-medium">Topics:</span>
                      {status.available_topics.map((topic) => (
                        <label
                          key={topic}
                          className="inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          <input
                            type="checkbox"
                            disabled={busy}
                            checked={sub.topics.includes(topic)}
                            onChange={() => void handleToggleDeviceTopic(sub, topic)}
                          />
                          <code>{topic}</code>
                        </label>
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </>
      )}
    </section>
  );
}

/**
 * Subtle shortcut banner displayed on Admin Incidents and Action Inbox when
 * server-side Web Push is enabled and this device has not enabled push yet.
 */
export function PushQuickBanner({ context }: { context: "incidents" | "inbox" }) {
  const [status, setStatus] = useState<PushStatusResult | null>(null);
  const [localReady, setLocalReady] = useState(false);
  const [hasLocalSub, setHasLocalSub] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let active = true;
    if (typeof dropApi.pushStatus === "function") {
      void dropApi
        .pushStatus()
        .then((res) => {
          if (active) setStatus(res);
        })
        .catch(() => {});
    }

    if (browserPushSupported()) {
      void getActiveRegistration()
        .then((reg) => reg?.pushManager.getSubscription())
        .then((sub) => {
          if (active) {
            setHasLocalSub(Boolean(sub?.endpoint));
            setLocalReady(true);
          }
        })
        .catch(() => {
          if (active) setLocalReady(true);
        });
    } else {
      setLocalReady(true);
    }
    return () => {
      active = false;
    };
  }, []);

  if (dismissed || !status?.enabled || !localReady) return null;
  if (hasLocalSub) return null;

  const iosBrowserTab = isAppleMobile() && !isStandalonePWA();
  const supported = browserPushSupported();
  if (!iosBrowserTab && (!supported || Notification.permission === "denied")) {
    return null;
  }

  const handleQuickEnable = async () => {
    if (!status.public_key) return;
    setBusy(true);
    setError("");
    try {
      let perm: NotificationPermission = Notification.permission;
      if (perm === "default") {
        perm = await Notification.requestPermission();
      }
      if (perm !== "granted") {
        setError("Notification permission was not granted.");
        return;
      }
      await subscribeCurrentBrowser(
        status.public_key,
        detectDeviceLabel(),
        status.available_topics,
      );
      setHasLocalSub(true);
      toast({ title: "Push notifications enabled on this device" });
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="rounded-xl border border-[var(--pc-border)] bg-[var(--pc-surface-subtle)] p-3.5 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2.5 text-xs"
      role="region"
      aria-label="Push notification shortcut"
    >
      <div className="flex items-start gap-2 min-w-0">
        <BellRing size={15} className="text-[var(--pc-accent)] shrink-0 mt-0.5" aria-hidden="true" />
        <div className="min-w-0 flex-1 leading-relaxed text-[var(--pc-text)]">
          {iosBrowserTab ? (
            <>
              Get {context === "incidents" ? "incident" : "Action Inbox"} alerts on your iPhone: tap{" "}
              <strong>Share → Add to Home Screen</strong>, then open Drop from your Home Screen.
            </>
          ) : (
            <>
              Get instant {context === "incidents" ? "incident" : "Action Inbox"} alerts on this device.
            </>
          )}
          {error && <div className="text-[var(--pc-danger)] mt-1">{error}</div>}
        </div>
        <button
          type="button"
          className="pc-btn pc-btn--ghost pc-btn--icon sm:hidden shrink-0 -mt-1 -mr-1"
          aria-label="Dismiss push notification prompt"
          onClick={() => setDismissed(true)}
        >
          <X size={13} aria-hidden="true" />
        </button>
      </div>
      <div className="flex items-center gap-2.5 flex-wrap sm:shrink-0">
        {!iosBrowserTab && (
          <Button
            type="button"
            variant="primary"
            size="sm"
            disabled={busy}
            onClick={() => void handleQuickEnable()}
          >
            {busy ? "Enabling…" : "Enable push"}
          </Button>
        )}
        <a
          href={viewHashes.notifications}
          className="text-xs font-medium text-[var(--pc-accent)] underline underline-offset-2"
        >
          Notifications
        </a>
        <button
          type="button"
          className="pc-btn pc-btn--ghost pc-btn--icon hidden sm:inline-flex"
          aria-label="Dismiss push notification prompt"
          onClick={() => setDismissed(true)}
        >
          <X size={13} aria-hidden="true" />
        </button>
      </div>
    </div>
  );
}
