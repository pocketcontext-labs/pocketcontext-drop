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
  allocatable: { vcpuCount: 6, memoryMib: 12288, cacheBytes: 200 * 1024 ** 3 }, versions: {}, tunnel_id: "", pool: "", apps: 1, created: "2026-11-19 10:00:00.000Z",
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
  expect(screen.getByText("1 app · 12,288 / 16,384 MiB RAM free · 200 GiB / 256 GiB disk free · 8 host vCPUs")).toBeInTheDocument();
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

it("updates a node's placement pool to shared", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  vi.spyOn(dropApi, "listNodes").mockResolvedValue([node]);
  const setPool = vi.spyOn(dropApi, "setNodePool").mockResolvedValue({ ...node, pool: "shared" });
  render(<App />);
  const pool = await screen.findByLabelText("Pool");
  expect(screen.getByRole("option", { name: "Shared" })).toHaveValue("shared");
  fireEvent.change(pool, { target: { value: "shared" } });
  expect(setPool).toHaveBeenCalledWith(node.id, "shared");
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
