import { useEffect, useState } from "react";
import { dropApi, type AppStatus } from "./dropApi";

function label(status: AppStatus) {
  switch (status.phase) {
    case "running": return "Running";
    case "sleeping": return status.last_hook?.event === "terminate" ? "Terminated" : "Suspended";
    case "stopped": return status.last_hook?.event === "terminate" ? "Terminated" : "Stopped";
    case "archived": return "Archived";
    case "starting": return "Starting";
    case "pending": case "unplaced": return "Pending";
    case "deploying": case "staging": return "Deploying";
    case "failed": case "unhealthy": case "staging_failed": case "secret_failed": return "Needs attention";
    default: return "Status unavailable";
  }
}

export function deploymentInProgress(status: AppStatus) {
  return ["pending", "starting", "staging", "deploying"].includes(status.phase);
}

export function useRuntimeStatus(id: string, deployment?: string) {
  const [snapshot, setSnapshot] = useState<{ id: string; deployment?: string; status: AppStatus | null }>();
  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function read() {
      let status: AppStatus | null = null;
      try {
        status = await dropApi.appStatus(id);
      } catch {
        // Retry so a temporary read failure does not leave controls disabled.
      }
      if (!active) return;
      setSnapshot({ id, deployment, status });
      timer = setTimeout(read, !status || deploymentInProgress(status) ? 3000 : 30000);
    }
    void read();
    return () => { active = false; clearTimeout(timer); };
  }, [id, deployment]);
  return snapshot?.id === id && snapshot.deployment === deployment ? snapshot.status : undefined;
}

export function RuntimeBadge({ status }: { status?: AppStatus | null }) {
  const state = status ? label(status) : status === null ? "Status unavailable" : "Checking status…";
  return <span className="dashboard-state" data-running={state === "Running" || undefined}>{state}</span>;
}

export default function RuntimeState({ id }: { id: string }) {
  return <RuntimeBadge status={useRuntimeStatus(id)} />;
}
