import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api, pb } from "./api";
import App from "./App";
import { dropApi, type DropNode, type Me } from "./dropApi";

const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
const user = { id: "user00000000001", collectionId: "_pb_users_auth_", collectionName: "users", email: "owner@example.test" };
const member: Me = { id: user.id, email: user.email, role: "user", admin: false, owner: false };
const node: DropNode = {
  id: "node00000000001", name: "walter-aws", host_id: "host-0001", ec2_instance_id: "", private_ip: "", state: "active",
  desired_seq: 3, online: true, last_heartbeat: "2026-11-20T10:00:00Z", last_report_at: "", host_state: "ready",
  agent_version: "0.1.0", accepted_revision: "drop-3-000000000000", capacity: { vcpuCount: 8, memoryMib: 16384, cacheBytes: 256 * 1024 ** 3 },
  allocatable: { vcpuCount: 6, memoryMib: 12288, cacheBytes: 200 * 1024 ** 3 }, versions: {}, tunnel_id: "", apps: 1, created: "2026-11-19 10:00:00.000Z",
};

beforeEach(() => {
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  history.replaceState(null, "", "/#/admin/nodes");
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  pb.authStore.clear();
  history.replaceState(null, "", "/");
});

it("shows everyone but admins Not found at #/admin/nodes", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue(member);
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  expect(screen.queryByRole("link", { name: "Nodes" })).not.toBeInTheDocument();
});

it("lists nodes, adds one showing its password once, and places an app", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node]);
  const create = vi.spyOn(dropApi, "createNode").mockResolvedValue({
    node: { ...node, id: "node00000000002", name: "second", apps: 0 }, password: "p".repeat(40), identity: "second", collection: "nodes",
  });
  const place = vi.spyOn(dropApi, "placeApp").mockResolvedValue({ moved: false });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Nodes", level: 2 })).toBeInTheDocument();
  expect(await screen.findByText("Online")).toBeInTheDocument();
  expect(screen.getByText("12,288 / 16,384 MiB free")).toBeInTheDocument();
  expect(screen.getByText("200 GiB / 256 GiB free")).toBeInTheDocument();
  expect(screen.getByText("8 host vCPUs")).toBeInTheDocument();
  expect(screen.queryByLabelText("Pool")).not.toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "second" } });
  fireEvent.change(screen.getByLabelText("Host id"), { target: { value: "host-0002" } });
  fireEvent.click(screen.getByRole("button", { name: "Add node" }));
  expect(await screen.findByText("p".repeat(40))).toBeInTheDocument();
  expect(create).toHaveBeenCalledWith({ name: "second", host_id: "host-0002" });
  fireEvent.change(screen.getByLabelText("App (id or slug)"), { target: { value: "hello-app" } });
  fireEvent.change(screen.getByLabelText("Node"), { target: { value: "walter-aws" } });
  fireEvent.click(screen.getByRole("button", { name: "Place" }));
  expect(await screen.findByText("hello-app is placed on walter-aws.")).toBeInTheDocument();
  expect(place).toHaveBeenCalledWith("hello-app", "walter-aws");
});


it("shows the concurrent VM count from the hour of highest measured memory", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([{ ...node, memory_history_end: 1795788000, memory_history: [
    { at: 1795784400, used_mib: 700, running_vms: 3 },
    { at: 1795788000, used_mib: 950, running_vms: 2 },
  ] }]);
  render(<App />);
  fireEvent.click(await screen.findByText("24-hour memory peak · 950 MiB · 2 VMs at peak"));
  expect(screen.getAllByRole("button", { name: /No samples/ })).toHaveLength(22);
  fireEvent.click(screen.getByText("View data"));
  expect(screen.getByRole("cell", { name: "700 MiB" })).toBeVisible();
  expect(screen.getByRole("cell", { name: "950 MiB" })).toBeVisible();
});

it("updates a node's state to draining", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node]);
  const setState = vi.spyOn(dropApi, "setNodeState").mockResolvedValue({ ...node, state: "draining" });
  render(<App />);
  const state = await screen.findByLabelText("State");
  fireEvent.change(state, { target: { value: "draining" } });
  expect(setState).toHaveBeenCalledWith(node.id, "draining");
});

it("offers Delete node only for disabled offline empty nodes and confirms before calling node.delete", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  const retired: DropNode = { ...node, id: "node00000000009", name: "drop-legacy", state: "disabled", online: false, apps: 0 };
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node, retired]);
  const del = vi.spyOn(dropApi, "deleteNode").mockResolvedValue({ deleted: true, node: retired.id, name: retired.name });
  const confirm = vi.spyOn(window, "confirm").mockReturnValue(true);
  render(<App />);
  const buttons = await screen.findAllByRole("button", { name: "Delete node" });
  expect(buttons).toHaveLength(1);
  fireEvent.click(buttons[0]);
  expect(confirm).toHaveBeenCalled();
  expect(del).toHaveBeenCalledWith(retired.id, retired.name);
});

it("displays node kernel boot_id and last reboot timestamp when present", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([{
    ...node,
    boot_id: "4e028821-b2e4-4d05-9fff-347444492644",
    last_boot_changed_at: "2026-12-24T07:52:45Z",
  }]);
  render(<App />);
  const bootEl = await screen.findByText("boot 4e028821");
  expect(bootEl).toHaveAttribute("title", "Kernel boot ID: 4e028821-b2e4-4d05-9fff-347444492644");
  expect(screen.getByText(/rebooted /i)).toBeInTheDocument();
});

it("previews dry-run and executes Maintenance Evacuate on an online node with apps", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  const target: DropNode = { ...node, id: "node00000000002", name: "drop-target", apps: 0 };
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node, target]);
  const evacuate = vi
    .spyOn(dropApi, "evacuateNode")
    .mockResolvedValueOnce({
      node: node.id,
      node_name: node.name,
      node_state: "active",
      mode: "maintenance",
      dry_run: true,
      summary: { total: 1, moving: 1, moved: 0, reassigned: 0, cleared_archived: 0, skipped: 0 },
      items: [{ app: "app000000000001", slug: "crew-alpha", action: "would_move", target_node: target.id, target_node_name: target.name }],
    })
    .mockResolvedValueOnce({
      node: node.id,
      node_name: node.name,
      node_state: "draining",
      mode: "maintenance",
      dry_run: false,
      drained: true,
      summary: { total: 1, moving: 1, moved: 0, reassigned: 0, cleared_archived: 0, skipped: 0 },
      items: [{ app: "app000000000001", slug: "crew-alpha", action: "moving", target_node: target.id, target_node_name: target.name, move_seq: 1 }],
    });

  render(<App />);
  const buttons = await screen.findAllByRole("button", { name: "Evacuate" });
  expect(buttons).toHaveLength(1);
  fireEvent.click(buttons[0]);

  expect(await screen.findByText("crew-alpha")).toBeInTheDocument();
  expect(evacuate).toHaveBeenCalledWith({ node: node.id, dry_run: true });

  fireEvent.click(screen.getByRole("button", { name: "Maintenance Evacuate" }));
  expect(await screen.findByText(/Maintenance evacuation started: 1 moving/i)).toBeInTheDocument();
  expect(evacuate).toHaveBeenLastCalledWith({ node: node.id });
});

it("requires fencing attestation and exact node name for Emergency Evacuate on a disabled offline node", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  const deadNode: DropNode = { ...node, id: "node00000000003", name: "drop-dead", state: "disabled", online: false, apps: 2 };
  const target: DropNode = { ...node, id: "node00000000002", name: "drop-target", apps: 0 };
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([deadNode, target]);
  const evacuate = vi
    .spyOn(dropApi, "evacuateNode")
    .mockResolvedValueOnce({
      node: deadNode.id,
      node_name: deadNode.name,
      node_state: "disabled",
      mode: "emergency",
      dry_run: true,
      summary: { total: 2, moving: 0, moved: 0, reassigned: 1, cleared_archived: 1, skipped: 0 },
      items: [
        { app: "app000000000001", slug: "crew-live", action: "would_reassign", target_node: target.id, target_node_name: target.name },
        { app: "app000000000002", slug: "crew-old", action: "would_clear_archived" },
      ],
    })
    .mockResolvedValueOnce({
      node: deadNode.id,
      node_name: deadNode.name,
      node_state: "disabled",
      mode: "emergency",
      dry_run: false,
      summary: { total: 2, moving: 0, moved: 0, reassigned: 1, cleared_archived: 1, skipped: 0 },
      items: [
        { app: "app000000000001", slug: "crew-live", action: "reassigned", target_node: target.id, target_node_name: target.name },
        { app: "app000000000002", slug: "crew-old", action: "cleared_archived" },
      ],
    });

  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "Evacuate" }));
  expect(await screen.findByText("crew-live")).toBeInTheDocument();

  const submitBtn = screen.getByRole("button", { name: "Emergency Evacuate (Dead Node)" });
  expect(submitBtn).toBeDisabled();

  fireEvent.click(screen.getByLabelText(/I confirm this host is powered off or fenced from S3/i));
  expect(submitBtn).toBeDisabled();

  fireEvent.change(screen.getByPlaceholderText("drop-dead"), { target: { value: "drop-dead" } });
  expect(submitBtn).toBeEnabled();

  fireEvent.click(submitBtn);
  expect(await screen.findByText(/Emergency evacuation complete: 1 reassigned, 1 archived cleared/i)).toBeInTheDocument();
  expect(evacuate).toHaveBeenLastCalledWith({
    node: deadNode.id,
    emergency: true,
    confirm_node: "drop-dead",
    confirm_fenced: true,
  });
});

it("shows inline guidance when attempting to evacuate an active offline node", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  const offlineNode: DropNode = { ...node, id: "node00000000004", name: "drop-down", state: "active", online: false, apps: 1 };
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([offlineNode]);
  const evacuate = vi.spyOn(dropApi, "evacuateNode");

  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "Evacuate" }));
  expect(await screen.findByText(/disable this node after confirming it is powered off, then wait for it to go offline to run Emergency Evacuate/i)).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Maintenance Evacuate|Emergency Evacuate/i })).not.toBeInTheDocument();
  expect(evacuate).not.toHaveBeenCalled();
});

it("refreshes automatically via PocketBase SSE push without a manual Refresh button", async () => {
  let push: (() => void) | undefined;
  vi.spyOn(api, "watchAdminNodes").mockImplementation(async (notify) => {
    push = notify;
    return () => {};
  });
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  const listNodes = vi
    .spyOn(dropApi, "listNodes")
    .mockResolvedValueOnce([node])
    .mockResolvedValueOnce([{ ...node, apps: 4 }]);

  render(<App />);
  expect(await screen.findByText("1 app")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Refresh/i })).not.toBeInTheDocument();
  expect(push).toBeTypeOf("function");

  push?.();
  expect(await screen.findByText("4 apps")).toBeInTheDocument();
  expect(listNodes).toHaveBeenCalledTimes(2);
});

it("renders control-plane observability card above the nodes fleet", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node]);
  vi.spyOn(dropApi, "controlPlaneStatus").mockResolvedValue({
    status: "healthy",
    version: "v0.51.1",
    edition: "standard",
    domain: "drop.example.test",
    boot_id: "99aabbcc-1122-3344-5566-77889900aabb",
    started_at: "2026-12-25T08:00:00Z",
    uptime_seconds: 5400,
    go_version: "go1.26.0",
    num_cpu: 4,
    goroutines: 38,
    process_rss_bytes: 64 * 1024 ** 2,
    heap_alloc_bytes: 20 * 1024 ** 2,
    load_avg_1: 0.14,
    host_memory: { total_bytes: 16 * 1024 ** 3, available_bytes: 12 * 1024 ** 3 },
    disk: { total_bytes: 100 * 1024 ** 3, available_bytes: 70 * 1024 ** 3 },
    database: { main_bytes: 12 * 1024 ** 2, wal_bytes: 2 * 1024 ** 2, shm_bytes: 32768 },
    replica: { enabled: true, last_sync_at: "2026-12-25T09:29:00Z", last_sync_ms: 24, sync_count: 14, error_count: 0 },
    realtime: { sse_clients: 3, wake_subscribers: 1 },
    subsystems: {
      web_push_subscriptions: 2,
      open_platform_incidents: 0,
      pending_cleanup_jobs: 0,
      smtp_configured: true,
      dns_configured: true,
      polar_configured: false,
      usage_configured: true,
    },
  });

  render(<App />);
  expect(await screen.findByText("Control plane")).toBeInTheDocument();
  expect(screen.getByText("Healthy")).toBeInTheDocument();
  expect(screen.getByText("Litestream barrier")).toBeInTheDocument();
  expect(screen.getByText("12.0 MiB DB · 2.0 MiB WAL")).toBeInTheDocument();
  expect(screen.getByText("3 SSE · 1 wake · 2 push")).toBeInTheDocument();
  expect(screen.getByText("up 1h 30m")).toBeInTheDocument();
});

it("displays node capacity pressure indicators (RAM peak, disk reserved, slots, and wake refusals)", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([{
    ...node,
    apps: 24,
    pressure: {
      memory_peak_mib: 3680,
      memory_capacity_mib: 63052,
      memory_peak_percent: 6,
      memory_available_mib: 58368,
      disk_used_mib: 13312,
      disk_capacity_mib: 446464,
      disk_used_percent: 3,
      disk_reserved_mib: 82944,
      slots_used: 24,
      slots_total: 500,
      slots_percent: 5,
      wake_refusals_24h: 2,
      start_refusals_24h: 1,
    },
  }]);

  render(<App />);
  expect(await screen.findByText("24 / 500 slots")).toBeInTheDocument();
  expect(screen.getByText("3 wake refusals (24h)")).toBeInTheDocument();
  expect(screen.getByText(/24h peak 6%/i)).toBeInTheDocument();
  expect(screen.getByText(/thin allocated 81\.0 GiB nominal/i)).toBeInTheDocument();
});
