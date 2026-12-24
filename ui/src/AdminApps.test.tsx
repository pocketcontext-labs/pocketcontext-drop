import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import * as api from "./dropApi";
import AdminApps from "./AdminApps";

const baseSummary: api.AppDirectorySummary = {
  total: 2450,
  catalog: 1920,
  custom: 530,
  suspended: 3,
  degraded: 2,
  with_incidents: 4,
  archived: 18,
  products: ["atlas", "crew", "forms"],
  nodes: ["drop-ax41", "drop-ex44"],
};

const sampleRows: api.AppDirectoryRow[] = [
  {
    id: "appcustom000001",
    name: "Lead Triage Flow",
    slug: "dev-zw3xiwgs6zbwjr6",
    owner: "dev111111111111",
    owner_email: "dev@example.test",
    developer_private: true,
    desired_state: "on-request",
    phase: "running",
    node: "node11111111111",
    node_name: "drop-ax41",
    vcpu: 1,
    memory_mib: 256,
    disk_mib: 2048,
    archived: false,
    open_incidents: 2,
    created: "2026-12-18 09:10:00.000Z",
  },
  {
    id: "appcat000000002",
    name: "My Atlas",
    slug: "atlas-3atz8mjevkursm3",
    owner: "usr222222222222",
    owner_email: "user@example.test",
    developer_private: false,
    product: "atlas",
    installed_version: "0.29.1",
    desired_state: "on-request",
    phase: "sleeping",
    node: "node22222222222",
    node_name: "drop-ex44",
    vcpu: 1,
    memory_mib: 512,
    disk_mib: 4096,
    archived: false,
    open_incidents: 0,
    created: "2026-12-09 16:45:00.000Z",
  },
];

const sampleCustomApp: api.App = {
  id: "appcustom000001",
  name: "Lead Triage Flow",
  slug: "dev-zw3xiwgs6zbwjr6",
  owner: "dev111111111111",
  owner_email: "dev@example.test",
  nib_app_id: "d-appcustom000001",
  volume_id: "vol1",
  hostname: "dev-zw3xiwgs6zbwjr6.drop.test",
  kind: "ordinary",
  sign_in_email_enabled: false,
  desired_state: "on-request",
  idle_timeout_ms: 300000,
  vcpu: 1,
  memory_mib: 256,
  disk_mib: 2048,
  http_port: 8080,
  hook_port: 0,
  executable_name: "lead-triage",
  args: [],
  env: {},
  health_kind: "tcp",
  health_path: "/",
  deployment_seq: 3,
  deployment_id: "d-appcustom000001-dep-3",
  current_release: "rel1",
  disk_locked: true,
  archived: false,
  archived_at: "",
  developer_private: true,
  created: "2026-12-18 09:10:00.000Z",
  updated: "2026-12-18 09:10:00.000Z",
};

describe("AdminApps high-cardinality directory", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    location.hash = "#/admin/apps";
  });
  afterEach(() => {
    cleanup();
  });

  it("renders fleet summary, server-side pagination for thousands of apps, and inspect/kill-switch panel", async () => {
    const dirSpy = vi.spyOn(api.dropApi, "appDirectory").mockResolvedValue({
      apps: sampleRows,
      total: 2450,
      summary: baseSummary,
    });
    vi.spyOn(api.dropApi, "getApp").mockResolvedValue({
      app: sampleCustomApp,
      secrets: [
        {
          name: "API_KEY",
          length: 32,
          version: 1,
          set_via: "ui",
          updated: "2026-12-18 09:10:00.000Z",
          updated_by: "dev111111111111",
        },
      ],
    });
    vi.spyOn(api.dropApi, "appStatus").mockResolvedValue({
      app: "appcustom000001",
      desired_state: "on-request",
      phase: "running",
      message: "",
      deployment_id: "d-appcustom000001-dep-3",
      reported_deployment_id: "d-appcustom000001-dep-3",
      hostname: "dev-zw3xiwgs6zbwjr6.drop.test",
      restart_count: 0,
      last_exit_code: null,
      converged_at: "2026-12-18 09:10:00.000Z",
      observed_at: "2026-12-18 09:10:00.000Z",
      last_seen: "2026-12-18 09:10:00.000Z",
      placed: true,
      moving: false,
      node: "drop-ax41",
    });
    const suspendSpy = vi.spyOn(api.dropApi, "suspendApp").mockResolvedValue({
      app: {
        ...sampleCustomApp,
        desired_state: "stopped",
        admin_suspended: true,
        admin_suspended_reason: "quota review",
      },
    });

    render(<AdminApps />);

    expect(await screen.findByText(/Page 1 of 98/i)).toBeVisible();
    expect(screen.getByText("2,450")).toBeVisible();
    expect(screen.getByText("1,920")).toBeVisible();
    expect(screen.getByText("530")).toBeVisible();
    expect(screen.getByLabelText("Go to page")).toBeVisible();

    // Jump to page 10 sends offset=225 to app.directory.
    fireEvent.change(screen.getByLabelText("Go to page"), { target: { value: "10" } });
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => {
      expect(dirSpy).toHaveBeenCalledWith(expect.objectContaining({ offset: 225, limit: 25 }));
    });

    // Click app to inspect metadata (secrets by name only) and suspend it.
    fireEvent.click(screen.getByRole("button", { name: "Lead Triage Flow" }));
    expect(await screen.findByText(/API_KEY \(32B/i)).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: /Suspend app/i }));
    fireEvent.change(screen.getByLabelText("Suspension reason"), { target: { value: "quota review" } });
    fireEvent.click(screen.getByRole("button", { name: "Confirm suspend" }));
    await waitFor(() => {
      expect(suspendSpy).toHaveBeenCalledWith("appcustom000001", true, "quota review");
    });
  });

  it("pre-filters by owner query parameter from hash", async () => {
    location.hash = "#/admin/apps?owner=dev111111111111";
    const dirSpy = vi.spyOn(api.dropApi, "appDirectory").mockResolvedValue({
      apps: [sampleRows[0]],
      total: 1,
      summary: baseSummary,
    });
    render(<AdminApps />);
    await waitFor(() => {
      expect(dirSpy).toHaveBeenCalledWith(expect.objectContaining({ owner: "dev111111111111" }));
    });
    expect(await screen.findByText(/Filtered to owner:/i)).toBeVisible();
  });

  it("labels the owner billing link as View usage in metered mode", async () => {
    vi.spyOn(api.dropApi, "appDirectory").mockResolvedValue({
      apps: [sampleRows[0]],
      total: 1,
      summary: baseSummary,
    });
    vi.spyOn(api.dropApi, "getApp").mockResolvedValue({
      app: sampleCustomApp,
      secrets: [],
    });
    vi.spyOn(api.dropApi, "appStatus").mockResolvedValue({
      app: "appcustom000001",
      desired_state: "on-request",
      phase: "running",
      message: "",
      deployment_id: "d-appcustom000001-dep-3",
      reported_deployment_id: "d-appcustom000001-dep-3",
      hostname: "dev-zw3xiwgs6zbwjr6.drop.test",
      restart_count: 0,
      last_exit_code: null,
      converged_at: "2026-12-18 09:10:00.000Z",
      observed_at: "2026-12-18 09:10:00.000Z",
      last_seen: "2026-12-18 09:10:00.000Z",
      placed: true,
      moving: false,
      node: "drop-ax41",
    });

    render(<AdminApps billingMode="metered" />);
    fireEvent.click(await screen.findByRole("button", { name: "Lead Triage Flow" }));
    const link = await screen.findByRole("link", { name: "View usage →" });
    expect(link).toHaveAttribute("href", "#/credits?account=dev111111111111");
    expect(screen.queryByRole("link", { name: /View credits/i })).not.toBeInTheDocument();
  });

  it("refreshes automatically on SSE directory events without a manual Refresh button", async () => {
    let pushUpdate: (() => void) | undefined;
    const { api: apiMod } = await import("./api");
    vi.spyOn(apiMod, "watchAdminDirectory").mockImplementation(async (cb) => {
      pushUpdate = cb;
      return () => {};
    });
    const dirSpy = vi
      .spyOn(api.dropApi, "appDirectory")
      .mockResolvedValueOnce({
        apps: [sampleRows[0]],
        total: 1,
        summary: baseSummary,
      })
      .mockResolvedValueOnce({
        apps: sampleRows,
        total: 2,
        summary: { ...baseSummary, total: 1001 },
      });

    render(<AdminApps />);
    expect(await screen.findByText("Lead Triage Flow")).toBeVisible();
    expect(screen.queryByRole("button", { name: /^Refresh$/i })).toBeNull();
    expect(pushUpdate).toBeDefined();

    pushUpdate?.();
    await waitFor(
      () => {
        expect(dirSpy.mock.calls.length).toBeGreaterThanOrEqual(2);
      },
      { timeout: 2500 },
    );
    expect(await screen.findByText("My Atlas")).toBeVisible();
  });
});
