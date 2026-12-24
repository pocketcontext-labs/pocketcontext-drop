import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { api } from "./api";
import Apps from "./Apps";
import RuntimeState, { clearDeploymentStarted, markDeploymentStarted } from "./RuntimeState";
import { WorkspaceDetail } from "./WorkspaceDetail";
import { dropApi, type App, type AppStatus } from "./dropApi";

const sampleApp: App = {
  id: "app000000000099",
  kind: "managed",
  sign_in_email_enabled: true,
  owner_email: "alice@example.test",
  name: "My Crew",
  slug: "crew-9bodr9xdkxbtxvu",
  owner: "user00000000001",
  nib_app_id: "d-app000000000099",
  volume_id: "d-app000000000099-vol",
  hostname: "crew-9bodr9xdkxbtxvu.bigconfig.online",
  desired_state: "on-request",
  idle_timeout_ms: 300000,
  vcpu: 1,
  memory_mib: 512,
  disk_mib: 4096,
  http_port: 8080,
  hook_port: 9090,
  executable_name: "crew",
  args: [],
  env: {},
  health_kind: "tcp",
  health_path: "",
  deployment_seq: 1,
  deployment_id: "d-app000000000099-dep-1",
  current_release: "rel000000000001",
  disk_locked: false,
  archived: false,
  archived_at: "",
  created: "2026-12-03 08:43:41.000Z",
  updated: "2026-12-03 08:43:41.000Z",
  product: "crew",
};

afterEach(() => {
  cleanup();
  clearDeploymentStarted(sampleApp.id);
  vi.restoreAllMocks();
});

it.each([
  ["sleeping", "suspend", "Suspended"],
  ["sleeping", "terminate", "Terminated"],
  ["running", "terminate", "Running"],
  ["unknown", "terminate", "Status unavailable"],
])("shows %s with last hook %s as %s without probing the guest", async (phase, event, text) => {
  const read = vi.spyOn(dropApi, "appStatus").mockResolvedValue({ phase, last_hook: { event } } as AppStatus);
  render(<RuntimeState id="crew" />);
  expect(await screen.findByText(text)).toBeVisible();
  expect(read).toHaveBeenCalledWith("crew");
});

it("refreshes a deployment quickly and returns to normal polling once running", async () => {
  vi.useFakeTimers();
  try {
    const read = vi.spyOn(dropApi, "appStatus")
      .mockResolvedValueOnce({ phase: "deploying" } as AppStatus)
      .mockResolvedValue({ phase: "running" } as AppStatus);
    await act(async () => { render(<RuntimeState id="crew" />); });
    expect(screen.getByText("Deploying")).toBeVisible();
    await act(() => vi.advanceTimersByTimeAsync(3000));
    expect(screen.getByText("Running")).toBeVisible();
    await act(() => vi.advanceTimersByTimeAsync(29999));
    expect(read).toHaveBeenCalledTimes(2);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(read).toHaveBeenCalledTimes(3);
  } finally {
    vi.useRealTimers();
  }
});

it("keeps Open app non-clickable while deploying and unlocks in real time on SSE update", async () => {
  let pushUpdate: ((source: "report" | "event" | "app") => void) | undefined;
  vi.spyOn(api, "watchAppRuntime").mockImplementation(async (_id, cb) => {
    pushUpdate = cb;
    return () => {};
  });
  vi.spyOn(dropApi, "listEvents").mockResolvedValue({
    events: [
      {
        id: "ev1",
        action: "catalog.install",
        actor: "user00000000001",
        actor_email: "alice@example.test",
        app: sampleApp.id,
        subject_user: "",
        detail: {},
        created: "2026-12-03 08:43:41.000Z",
      },
    ],
    has_more: false,
  });
  let currentPhase: AppStatus = {
    app: sampleApp.id,
    phase: "deploying",
    message: "Rolling out deployment d-app000000000099-dep-1.",
    desired_state: "on-request",
    deployment_id: sampleApp.deployment_id,
    reported_deployment_id: "",
    hostname: sampleApp.hostname,
    placed: true,
    restart_count: 0,
    last_exit_code: null,
    converged_at: "",
    observed_at: "",
    last_seen: "",
  };
  vi.spyOn(dropApi, "appStatus").mockImplementation(async () => currentPhase);
  const reload = vi.fn();
  markDeploymentStarted(sampleApp.id, { startedAt: Date.now() });

  render(<WorkspaceDetail app={sampleApp} reload={reload} showSettings={false} />);

  // Open app must be a disabled button, never a clickable link while deploying
  const lockedBtn = await screen.findByRole("button", { name: /Open app/ });
  expect(lockedBtn).toBeDisabled();
  expect(screen.queryByRole("link", { name: /Open app/ })).toBeNull();
  expect(screen.getByRole("progressbar", { name: "Deployment progress" })).toBeVisible();
  expect(await screen.findByText(/Created app record/)).toBeVisible();

  // Clicking a step filters the startup stream interactively
  fireEvent.click(screen.getByRole("button", { name: /app crew-9bodr9xdkxbtxvu/ }));
  expect(screen.getByRole("button", { name: "Rollout" })).toHaveClass("is-active");

  // Push real-time SSE transition to running without waiting for the 3s fallback timer
  currentPhase = {
    ...currentPhase,
    phase: "running",
    message: "",
    reported_deployment_id: sampleApp.deployment_id,
  };
  await act(async () => {
    pushUpdate?.("report");
  });

  const openLink = await screen.findByRole("link", { name: /Open app/ });
  expect(openLink).toHaveAttribute("href", `https://${sampleApp.hostname}`);
  expect(screen.getByText("Serving")).toBeVisible();
  await waitFor(() => expect(reload).toHaveBeenCalled());
});

it("keeps Open app disabled on failed deployment and displays the failure alert", async () => {
  vi.spyOn(api, "watchAppRuntime").mockResolvedValue(() => {});
  vi.spyOn(dropApi, "listEvents").mockResolvedValue({ events: [], has_more: false });
  vi.spyOn(dropApi, "appStatus").mockResolvedValue({
    app: sampleApp.id,
    phase: "failed",
    message: "Process exited during startup.",
    desired_state: "on-request",
    deployment_id: sampleApp.deployment_id,
    reported_deployment_id: sampleApp.deployment_id,
    hostname: sampleApp.hostname,
    placed: true,
    restart_count: 2,
    last_exit_code: 1,
    converged_at: "",
    observed_at: "",
    last_seen: "",
  });

  render(<WorkspaceDetail app={sampleApp} reload={vi.fn()} showSettings={false} />);

  expect(await screen.findByText("Needs attention")).toBeVisible();
  expect(screen.getByRole("button", { name: /Open app/ })).toBeDisabled();
  expect(screen.queryByRole("link", { name: /Open app/ })).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent(/Process exited during startup/);
  expect(screen.queryByRole("button", { name: /^Refresh$/i })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Check again$/i })).toBeNull();
});

it("locks Open in the Apps list while an app is deploying and unlocks once running", async () => {
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  let pushUpdate: ((source: "report" | "event" | "app") => void) | undefined;
  vi.spyOn(api, "watchAppRuntime").mockImplementation(async (_id, cb) => {
    pushUpdate = cb;
    return () => {};
  });
  vi.spyOn(dropApi, "listApps").mockResolvedValue({
    apps: [sampleApp],
    quota: { used: 4096, limit: 10240, unlimited: false },
    has_more: false,
  });
  let phase = "deploying";
  vi.spyOn(dropApi, "appStatus").mockImplementation(async () => ({
    app: sampleApp.id,
    phase,
    message: "",
    desired_state: "on-request",
    deployment_id: sampleApp.deployment_id,
    reported_deployment_id: phase === "running" ? sampleApp.deployment_id : "",
    hostname: sampleApp.hostname,
    placed: true,
    restart_count: 0,
    last_exit_code: null,
    converged_at: "",
    observed_at: "",
    last_seen: "",
  }));

  render(<Apps />);

  const lockedOpen = await screen.findByRole("button", { name: "Open" });
  expect(lockedOpen).toBeDisabled();
  expect(screen.queryByRole("link", { name: "Open" })).toBeNull();

  phase = "running";
  await act(async () => {
    pushUpdate?.("report");
  });

  const openLink = await screen.findByRole("link", { name: "Open" });
  expect(openLink).toHaveAttribute("href", `https://${sampleApp.hostname}`);
});

it("locks Open app while a backup restore is in progress even when phase is running", async () => {
  vi.spyOn(api, "watchAppRuntime").mockResolvedValue(() => {});
  vi.spyOn(dropApi, "listEvents").mockResolvedValue({ events: [], has_more: false });
  vi.spyOn(dropApi, "appStatus").mockResolvedValue({
    app: sampleApp.id,
    phase: "running",
    restoring: true,
    message: "Restoring backup.",
    desired_state: "on-request",
    deployment_id: sampleApp.deployment_id,
    reported_deployment_id: sampleApp.deployment_id,
    hostname: sampleApp.hostname,
    placed: true,
    restart_count: 0,
    last_exit_code: null,
    converged_at: "",
    observed_at: "",
    last_seen: "",
  });

  render(
    <WorkspaceDetail
      app={{ ...sampleApp, target_sha256: "a".repeat(64), restoring: true }}
      latest={{
        product: "crew",
        version: "0.45.4-drop.17",
        sha256: "b".repeat(64),
        size_bytes: 1024,
        published: 1796400000,
        archived: false,
        minimum_multiplier: 1,
        commit_url: "https://github.com/example/crew/commit/bbbb",
      }}
      reload={vi.fn()}
      showSettings={false}
    />,
  );

  const lockedBtn = await screen.findByRole("button", { name: /Open app/ });
  expect(lockedBtn).toBeDisabled();
  expect(screen.queryByRole("link", { name: /Open app/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Upgrade$/ })).toBeNull();
  expect(screen.getByText("Deletion is available after the backup restore finishes.")).toBeInTheDocument();
  expect(screen.getAllByText("Restoring").length).toBeGreaterThan(0);
  expect(screen.getAllByText("Restoring backup…").length).toBeGreaterThan(0);
  expect(screen.queryByText(/ready to open/i)).toBeNull();
});
