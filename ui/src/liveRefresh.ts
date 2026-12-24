import { useEffect, useRef } from "react";

export interface LiveRefreshOptions {
  /** Whether live subscription and fallback polling are active. Defaults to true. */
  enabled?: boolean;
  /** Key that re-establishes the subscription when changed (e.g. role or topic set). */
  subscriptionKey?: string;
  /** Subscribe to realtime signals; receives a callback to schedule a coalesced reload. */
  subscribe: (notify: () => void) => Promise<() => void>;
  /** Reload callback (kept in a ref so filter/callback changes never re-subscribe). */
  onRefresh: () => void | Promise<void>;
  /** Debounce delay in ms to coalesce bursts of realtime events. Defaults to 300ms. */
  debounceMs?: number;
  /** Slow safety fallback poll interval in ms when the tab is visible. Defaults to 30000ms. */
  pollMs?: number;
}

/**
 * Keeps a view fresh without manual Refresh buttons by combining:
 * 1. PocketBase SSE push notifications (debounced + coalesced in-flight),
 * 2. Refetch on tab return (visibilitychange) and network reconnect (online),
 * 3. A slow visibility-aware fallback poll in case SSE drops behind proxies.
 */
export function useLiveRefresh({
  enabled = true,
  subscriptionKey = "",
  subscribe,
  onRefresh,
  debounceMs = 300,
  pollMs = 30_000,
}: LiveRefreshOptions): void {
  const onRefreshRef = useRef(onRefresh);
  onRefreshRef.current = onRefresh;
  const subscribeRef = useRef(subscribe);
  subscribeRef.current = subscribe;

  useEffect(() => {
    if (!enabled) return;
    let active = true;
    let stopRealtime: (() => void) | undefined;
    let debounceTimer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setInterval> | undefined;
    let inFlight = false;
    let pending = false;

    const run = async () => {
      if (!active) return;
      if (document.hidden) {
        pending = true;
        return;
      }
      if (inFlight) {
        pending = true;
        return;
      }
      inFlight = true;
      pending = false;
      try {
        await onRefreshRef.current();
      } catch {
        // View-specific refresh handles and renders its own errors.
      } finally {
        inFlight = false;
        if (active && pending && !document.hidden) {
          pending = false;
          void run();
        }
      }
    };

    const schedule = () => {
      if (!active) return;
      if (document.hidden) {
        pending = true;
        return;
      }
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(() => {
        if (active) void run();
      }, debounceMs);
    };

    const onVisibility = () => {
      if (!active || document.hidden) return;
      pending = false;
      clearTimeout(debounceTimer);
      void run();
    };

    const onOnline = () => {
      if (!active || document.hidden) return;
      clearTimeout(debounceTimer);
      void run();
    };

    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("online", onOnline);

    if (pollMs > 0) {
      pollTimer = setInterval(() => {
        if (active && !document.hidden) void run();
      }, pollMs);
    }

    Promise.resolve()
      .then(() => subscribeRef.current(schedule))
      .then((unsubscribe) => {
        if (!active) {
          unsubscribe();
          return;
        }
        stopRealtime = unsubscribe;
      })
      .catch(() => {
        // Fallback polling and visibilitychange keep the view fresh.
      });

    return () => {
      active = false;
      clearTimeout(debounceTimer);
      if (pollTimer !== undefined) clearInterval(pollTimer);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("online", onOnline);
      stopRealtime?.();
    };
  }, [enabled, subscriptionKey, debounceMs, pollMs]);
}
