import { useCallback, useEffect, useRef, useState } from "react";
import { api, pb } from "./api";
import { dropApi, type App, type AppStatus } from "./dropApi";

export type DeploymentStartedMeta = {
  deploymentId?: string;
  startedAt: number;
  label?: string;
};

const STARTED_TTL_MS = 15 * 60 * 1000;
const startedDeployments = new Map<string, DeploymentStartedMeta>();
pb.authStore.onChange(() => {
  if (!pb.authStore.isValid) startedDeployments.clear();
});

export function markDeploymentStarted(
  appId: string,
  meta: { deploymentId?: string; startedAt?: number; label?: string } = {},
) {
  startedDeployments.set(appId, {
    deploymentId: meta.deploymentId,
    startedAt: meta.startedAt ?? Date.now(),
    label: meta.label,
  });
}

export function readDeploymentStarted(appId: string): DeploymentStartedMeta | undefined {
  const entry = startedDeployments.get(appId);
  if (!entry) return undefined;
  if (Date.now() - entry.startedAt > STARTED_TTL_MS) {
    startedDeployments.delete(appId);
    return undefined;
  }
  return entry;
}

export function clearDeploymentStarted(appId: string) {
  startedDeployments.delete(appId);
}

export function runtimeLabel(status: AppStatus) {
  if (status.restoring) return "Restoring";
  switch (status.phase) {
    case "running":
      return "Running";
    case "sleeping":
      return status.last_hook?.event === "terminate" ? "Terminated" : "Suspended";
    case "stopped":
      return status.last_hook?.event === "terminate" ? "Terminated" : "Stopped";
    case "archived":
      return "Archived";
    case "starting":
      return "Starting";
    case "pending":
    case "unplaced":
      return "Pending";
    case "deploying":
    case "staging":
      return "Deploying";
    case "failed":
    case "unhealthy":
    case "staging_failed":
    case "secret_failed":
      return "Needs attention";
    default:
      return "Status unavailable";
  }
}

export function deploymentInProgress(status: AppStatus) {
  return Boolean(status.restoring) || ["pending", "starting", "staging", "deploying"].includes(status.phase);
}

export function deploymentFailed(status: AppStatus) {
  return ["failed", "unhealthy", "staging_failed", "secret_failed"].includes(status.phase);
}

export function openAppUnavailableReason(
  status: AppStatus | null | undefined,
  app?: Pick<App, "product" | "installed_version" | "archived" | "restoring">,
  justStarted = false,
): string {
  if (status) {
    if (status.restoring) return "Available once restore finishes.";
    if (deploymentInProgress(status)) return "Available once deployment finishes.";
    if (deploymentFailed(status)) return "Deployment needs attention.";
    return "";
  }
  if (app?.restoring) {
    return "Available once restore finishes.";
  }
  if (
    status === undefined &&
    (justStarted || Boolean(app?.product && !app.installed_version && !app.archived))
  ) {
    return "Available once deployment finishes.";
  }
  return "";
}

export type StreamConnection = "connecting" | "live" | "polling";

export type RuntimeTransition = {
  key: string;
  at: number;
  phase: string;
  message: string;
  deploymentId: string;
};

export function useRuntimeStatusDetail(id: string, deployment?: string) {
  const [snapshot, setSnapshot] = useState<{
    id: string;
    deployment?: string;
    status: AppStatus | null;
  }>();
  const [stream, setStream] = useState<StreamConnection>("connecting");
  const [transitions, setTransitions] = useState<RuntimeTransition[]>([]);
  const lastSignature = useRef("");
  const triggerRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    if (!id) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let stopRealtime: (() => void) | undefined;
    let inFlight = false;
    let pendingRead = false;

    lastSignature.current = "";
    setTransitions([]);
    setStream("connecting");

    async function read() {
      if (!active) return;
      if (inFlight) {
        pendingRead = true;
        return;
      }
      inFlight = true;
      clearTimeout(timer);
      let status: AppStatus | null = null;
      try {
        status = await dropApi.appStatus(id);
      } catch {
        // Retry so a temporary read failure does not leave controls disabled.
      }
      inFlight = false;
      if (!active) return;

      setSnapshot({ id, deployment, status });
      if (status) {
        const sig = `${status.phase}|${status.reported_deployment_id || status.deployment_id}|${status.message}`;
        if (sig !== lastSignature.current) {
          lastSignature.current = sig;
          setTransitions((prev) => [
            ...prev,
            {
              key: `${Date.now()}-${prev.length}-${status.phase}`,
              at: Date.now(),
              phase: status.phase,
              message: status.message,
              deploymentId: status.reported_deployment_id || status.deployment_id,
            },
          ]);
        }
      }

      if (pendingRead) {
        pendingRead = false;
        void read();
        return;
      }
      const nextDelay =
        !status || deploymentInProgress(status)
          ? 3000
          : deploymentFailed(status)
            ? 12000
            : 30000;
      timer = setTimeout(() => {
        if (!active) return;
        if (document.hidden) {
          pendingRead = true;
          return;
        }
        void read();
      }, nextDelay);
    }

    const onVisibility = () => {
      if (!document.hidden && active) {
        pendingRead = false;
        void read();
      }
    };
    const onOnline = () => {
      if (!document.hidden && active) {
        pendingRead = false;
        void read();
      }
    };
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("online", onOnline);

    triggerRef.current = () => {
      void read();
    };
    void read();

    if (typeof api.watchAppRuntime === "function") {
      api
        .watchAppRuntime(id, () => {
          if (active) void read();
        })
        .then((unsubscribe) => {
          if (!active) {
            unsubscribe();
            return;
          }
          stopRealtime = unsubscribe;
          setStream("live");
        })
        .catch(() => {
          if (active) setStream("polling");
        });
    } else {
      setStream("polling");
    }

    return () => {
      active = false;
      triggerRef.current = null;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("online", onOnline);
      stopRealtime?.();
    };
  }, [id, deployment]);

  const refresh = useCallback(() => {
    triggerRef.current?.();
  }, []);

  const current = snapshot?.id === id && snapshot.deployment === deployment ? snapshot.status : undefined;
  return { status: current, stream, refresh, transitions };
}

export function useRuntimeStatus(id: string, deployment?: string) {
  return useRuntimeStatusDetail(id, deployment).status;
}

export function RuntimeSpinner({ className = "deploy-spinner" }: { className?: string }) {
  return (
    <svg
      className={className}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.3"
      strokeLinecap="round"
      aria-hidden="true"
    >
      <path d="M21 12a9 9 0 1 1-6.219-8.56" />
    </svg>
  );
}

export function RuntimeBadge({ status }: { status?: AppStatus | null }) {
  const state = status
    ? runtimeLabel(status)
    : status === null
      ? "Status unavailable"
      : "Checking status…";
  const deploying = status ? deploymentInProgress(status) : status === undefined;
  const failed = status ? deploymentFailed(status) : false;
  const running = state === "Running";

  return (
    <span
      className="dashboard-state"
      data-running={running || undefined}
      data-deploying={deploying || undefined}
      data-failed={failed || undefined}
    >
      {deploying && <RuntimeSpinner className="deploy-spinner badge-spinner" />}
      {running && (
        <span className="live-dot" aria-hidden="true">
          <span className="live-dot-halo" />
          <span className="live-dot-core" />
        </span>
      )}
      {state}
    </span>
  );
}

export default function RuntimeState({ id }: { id: string }) {
  return <RuntimeBadge status={useRuntimeStatus(id)} />;
}
