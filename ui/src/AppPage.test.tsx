import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api, pb } from "./api";
import App from "./App";
import UsagePanel from "./Usage";
import { dropApi, OpError, releaseFileProblem, type App as DropApp, type Me, type Release } from "./dropApi";

const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
const user = { id: "user00000000001", collectionId: "_pb_users_auth_", collectionName: "users", email: "owner@example.test" };
const member: Me = { id: user.id, email: user.email, role: "user", hosted: true, admin: false, owner: false };
const id = "app000000000001";
const app: DropApp = {
  id, kind: "ordinary", sign_in_email_enabled: false, name: "Hello app", slug: "hello-app", owner: user.id, owner_email: user.email, nib_app_id: `d-${id}`,
  volume_id: `d-${id}-vol`, hostname: "hello-app.apps.example.test", desired_state: "on-request", idle_timeout_ms: 300000,
  vcpu: 1, memory_mib: 512, disk_mib: 1024, http_port: 8080, hook_port: 0, executable_name: "server", args: [], env: { WELCOME_TEXT: "hi" },
  health_kind: "tcp", health_path: "", deployment_seq: 1, deployment_id: `d-${id}-dep-1`, current_release: "", disk_locked: false, archived: false, archived_at: "",
  created: "2026-11-19 10:00:00.000Z", updated: "2026-11-19 10:00:00.000Z",
};

beforeEach(() => {
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "me").mockResolvedValue(member);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(dropApi, "appStatus").mockResolvedValue({
    app: id, phase: "unplaced", message: "Waiting for an admin to place the app on a node.", desired_state: "on-request",
    deployment_id: `d-${id}-dep-1`, reported_deployment_id: "", hostname: "", placed: false, restart_count: 0,
    last_exit_code: null, converged_at: "", observed_at: "", last_seen: "",
  });
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  pb.authStore.clear();
  history.replaceState(null, "", "/");
});

it("lists the apps and links each to its page", async () => {
  history.replaceState(null, "", "/#/apps");
  vi.spyOn(dropApi, "listApps").mockResolvedValue({ apps: [app], quota: { used: 1024, limit: 10240, unlimited: false }, has_more: false });
  render(<App />);
  expect(await screen.findByRole("link", { name: "Hello app" })).toHaveAttribute("href", `#/apps/${id}`);
  expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
  expect(screen.getByRole("link", {name: "Open"})).toHaveAttribute("href", "https://" + app.hostname);
  expect(screen.getByRole("button", {name: "Copy app URL"})).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Create app" })).toHaveAttribute("href", "#/catalog");
});

it("shows custom apps with their tier, product, copy action and direct app link", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  const custom = { ...app, developer_private: true, private_tiered: true, executable_name: "field-notes", current_release: "release1" };
  vi.spyOn(dropApi, "listApps").mockResolvedValue({ apps: [custom], quota: { used: 0, limit: 0, unlimited: true }, has_more: false });
  render(<App />);
  expect(await screen.findByText("Custom")).toBeVisible();
  expect(screen.getByText("2×")).toBeVisible();
  expect(screen.getByText("Field Notes")).toBeVisible();
  expect(screen.getByRole("button", { name: "Copy app URL" })).toBeVisible();
  expect(screen.getByRole("link", { name: "Open" })).toHaveAttribute("href", "https://" + custom.hostname);
});

it("offers developers one create action leading to both destinations", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  vi.spyOn(dropApi, "listApps").mockResolvedValue({ apps: [], quota: { used: 0, limit: 10240, unlimited: false }, has_more: false });
  render(<App />);
  const create = await screen.findByRole("link", { name: "Create app" });
  expect(create).toHaveAttribute("href", "#/catalog");
  expect(screen.queryByRole("link", { name: /custom app/i })).toBeNull();
  const toggle = screen.getByRole("button", { name: "More app creation options" });
  fireEvent.click(toggle);
  const customApp = screen.getByRole("link", { name: "Create custom app" });
  expect(customApp).toHaveAttribute("href", "#/custom/new");
  fireEvent.keyDown(customApp, { key: "Escape" });
  expect(toggle).toHaveFocus();
  expect(toggle).toHaveAttribute("aria-expanded", "false");
});

it("keeps creation available at the former account limit", async () => {
  vi.spyOn(dropApi, "listApps").mockResolvedValue({ apps: [app, app, app].map((a, i) => ({ ...a, id: `app00000000000${i}` })), quota: { used: 3, limit: 3, unlimited: false }, has_more: false });
  render(<App />);
  expect(await screen.findByRole("link", { name: "Create app" })).toBeInTheDocument();
});

it("saves the Crew delivery toggle", async () => {
  history.replaceState(null, "", `/#/apps/${id}/settings`);
  const crew = { ...app, kind: "managed" as const, crew_owner_email: "owner@example.test", sign_in_email_enabled: true };
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: crew, secrets: [] });
  const set = vi.spyOn(dropApi, "setApp").mockResolvedValue({ app: { ...crew, sign_in_email_enabled: false }, deployment_bumped: true });
  const label = "Deliver sign-in codes to owner@example.test";
  render(<App />);
  expect(await screen.findByLabelText(label)).toBeChecked();
  fireEvent.click(screen.getByLabelText(label));
  fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
  await vi.waitFor(() => expect(set).toHaveBeenCalledWith(id, { sign_in_email_enabled: false }));
});

it("shows the runtime phase on the Overview", async () => {
  history.replaceState(null, "", `/#/apps/${id}`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, current_release: "rel000000000001" }, secrets: [] });
  const status = vi.spyOn(dropApi, "appStatus").mockResolvedValue({
    app: id, phase: "running", message: "", desired_state: "on-request", deployment_id: `d-${id}-dep-1`,
    reported_deployment_id: `d-${id}-dep-1`, hostname: app.hostname, placed: true, restart_count: 2,
    last_exit_code: 1, converged_at: "", observed_at: "", last_seen: "",
  });
  render(<App />);
  expect(await screen.findByText("Running")).toBeInTheDocument();
  expect(screen.getByRole("link", {name: "https://" + app.hostname})).toHaveAttribute("href", "https://" + app.hostname);
  expect(screen.getByText(/2 restarts, last exit code 1/)).toBeInTheDocument();
  expect(status).toHaveBeenCalledWith(id);
});

it("saves only the changed settings and reports a new deployment", async () => {
  history.replaceState(null, "", `/#/apps/${id}/settings`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app, secrets: [] });
  const set = vi.spyOn(dropApi, "setApp").mockResolvedValue({ app: { ...app, memory_mib: 1024, http_port: 80, deployment_id: `d-${id}-dep-2` }, deployment_bumped: true });
  render(<App />);
  fireEvent.change(await screen.findByLabelText("Memory (MiB)"), { target: { value: "1024" } });
  fireEvent.change(screen.getByLabelText("HTTP port"), { target: { value: "80" } });
  fireEvent.change(screen.getByRole("spinbutton", {name:/Hooks port/}),{target:{value:"8000"}});
  fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
  expect(await screen.findByText(`Saved. New deployment d-${id}-dep-2.`)).toBeInTheDocument();
  expect(set).toHaveBeenCalledWith(id, { memory_mib: 1024, http_port: 80, hook_port: 8000 });
});

it("sets a secret write-only and never keeps its value", async () => {
  history.replaceState(null, "", `/#/apps/${id}/env`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app,
    secrets: [{ name: "FROM_MCP", version: 2, length: 8, set_via: "mcp", updated_by: user.id, updated: "2026-11-19 10:00:00.000Z" }],
  });
  const setSecret = vi.spyOn(dropApi, "setSecret").mockResolvedValue({
    secret: { name: "API_TOKEN", version: 1, length: 9, set_via: "ui", updated_by: user.id, updated: "2026-11-19 10:00:00.000Z" },
    deployment_id: `d-${id}-dep-2`,
  });
  render(<App />);
  expect(await screen.findByText("Set through MCP")).toBeInTheDocument();
  expect(screen.getByText("WELCOME_TEXT")).toBeInTheDocument();
  const value = screen.getByLabelText("Secret value");
  expect(value).toHaveAttribute("type", "password");
  expect(value).toHaveAttribute("autocomplete", "off");
  fireEvent.change(screen.getByLabelText("Secret name"), { target: { value: "API_TOKEN" } });
  fireEvent.change(value, { target: { value: "synthetic" } });
  fireEvent.click(screen.getByRole("button", { name: "Save secret" }));
  expect(await screen.findByText(/API_TOKEN saved \(version 1\)/)).toBeInTheDocument();
  expect(setSecret).toHaveBeenCalledWith(id, "API_TOKEN", "synthetic");
  expect(screen.getByLabelText("Secret value")).toHaveValue("");
  // A reserved name is refused before sending.
  fireEvent.change(screen.getByLabelText("Secret name"), { target: { value: "HOME" } });
  fireEvent.change(screen.getByLabelText("Secret value"), { target: { value: "x" } });
  fireEvent.click(screen.getByRole("button", { name: "Save secret" }));
  expect(await screen.findByText("HOME is reserved.")).toBeInTheDocument();
  expect(setSecret).toHaveBeenCalledTimes(1);
});

it("shows Not found for an app that is not the account's", async () => {
  history.replaceState(null, "", `/#/apps/${id}`);
  vi.spyOn(dropApi, "getApp").mockRejectedValue(new OpError(404, "not_found", "App not found."));
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
});

/** A synthetic release: a linux/amd64 ELF header and filler; machine changes the architecture. */
function elf(size = 256, machine = 0x3e): File {
  const bytes = new Uint8Array(size);
  bytes.set([0x7f, 0x45, 0x4c, 0x46, 2, 1, 1]);
  bytes[16] = 2;
  bytes[18] = machine;
  return new File([bytes], "server", { type: "application/octet-stream" });
}

const release: Release = {
  id: "rel000000000001", app: id, sha256: "a".repeat(64), size_bytes: 256, s3_key: `releases/${"a".repeat(64)}`, note: "v1",
  created_by: user.id, created: "2026-11-19 10:00:00.000Z", current: true,
};
const older: Release = { ...release, id: "rel000000000002", sha256: "b".repeat(64), s3_key: `releases/${"b".repeat(64)}`, note: "", current: false };

it("checks a release file locally like the server", async () => {
  expect(await releaseFileProblem(elf())).toBe("");
  expect(await releaseFileProblem(elf(256, 0xb7))).toMatch(/built for arm64/);
  expect(await releaseFileProblem(new File(["#!/bin/sh\n"], "script.sh"))).toMatch(/not an ELF executable/);
  expect(await releaseFileProblem(new File([], "empty"))).toBe("The app file is empty.");
  expect(await releaseFileProblem(elf(), 100)).toMatch(/limit is 0 MiB/);
});

it("uploads a release through a one-time link with progress and deploys another", async () => {
  const apiModule = await import("./dropApi");
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  history.replaceState(null, "", `/#/apps/${id}/releases`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, current_release: release.id }, secrets: [] });
  vi.spyOn(dropApi, "listReleases").mockResolvedValue({ releases: [release, older], current_release: release.id, has_more: false });
  const uploadPath = "/api/drop/upload/" + "T".repeat(32);
  const call = vi.spyOn(apiModule, "op").mockImplementation(async (name) => {
    if (name === "builder.upload_link") {
      return {
        url: "https://drop.example.test" + uploadPath, path: uploadPath, method: "PUT",
        max_bytes: 90 * 1024 * 1024, expires_at: "2026-11-19T10:15:00Z", activate: false, example: "curl -fT FILE URL",
      };
    }
    if (name === "builder.deploy") {
      return { app, release: older, deployment_bumped: true, deployment_id: `d-${id}-dep-3` };
    }
    throw new Error("unexpected operation " + name);
  });
  const put = vi.spyOn(dropApi, "uploadRelease").mockImplementation(async (_path, file, onProgress) => {
    onProgress(file.size, file.size);
    return { release: { ...release, sha256: "c".repeat(64) }, created: true, deployed: false, deployment_id: "" };
  });
  render(<App />);
  expect(await screen.findByText("Current")).toBeInTheDocument();
  const upload = screen.getByRole("button", { name: "Upload app file" });
  expect(upload).toBeDisabled();
  // A file for another architecture is refused before anything is sent.
  fireEvent.change(screen.getByLabelText("App file"), { target: { files: [elf(256, 0xb7)] } });
  expect(await screen.findByText(/built for arm64/)).toBeInTheDocument();
  expect(upload).toBeDisabled();
  fireEvent.change(screen.getByLabelText("App file"), { target: { files: [elf()] } });
  await vi.waitFor(() => expect(upload).toBeEnabled());
  fireEvent.change(screen.getByLabelText("Note (optional)"), { target: { value: " v2 " } });
  fireEvent.click(upload);
  expect(await screen.findByText("Uploaded cccccccccccc.")).toBeInTheDocument();
  expect(call).toHaveBeenCalledWith("builder.upload_link", { app: id, note: "v2" });
  expect(put).toHaveBeenCalledWith(uploadPath, expect.any(File), expect.any(Function));
  expect(screen.getByLabelText("App file upload progress")).toHaveAttribute("value", "256");
  fireEvent.click(screen.getByRole("button", { name: "Deploy" }));
  expect(await screen.findByText(`Deployed bbbbbbbbbbbb: new deployment d-${id}-dep-3.`)).toBeInTheDocument();
  expect(call).toHaveBeenCalledWith("builder.deploy", { app: id, release: older.id });
});

const counts = { class_a: 1200, class_b: 30000, deletes: 40, bytes_in: 1048576, bytes_out: 3 * 2 ** 30, status_4xx: 2, status_5xx: 0, denied: 1 };
const usage = {
  app: id, month: "2026-11", metered: true,
  hourly: [{ hour: "2026-11-25T14:00:00Z", ...counts }],
  month_to_date: counts,
  stored: { day: "2026-11-25", current_bytes: 2 ** 20, noncurrent_bytes: 0, objects: 3, versions: 3 },
  limits: [
    { metric: "requests_a" as const, label: "Class A and DELETE requests", value: 1240, soft: 100000, hard: 1000000, level: "ok" as const },
    { metric: "requests_b" as const, label: "Class B requests", value: 30000, soft: 1000000, hard: 10000000, level: "ok" as const },
    { metric: "bytes_out" as const, label: "Bytes sent", value: 3 * 2 ** 30, soft: 2 * 2 ** 30, hard: 20 * 2 ** 30, level: "soft" as const },
    { metric: "stored_bytes" as const, label: "Stored bytes", value: 2 ** 20, soft: 2 ** 30, hard: 10 * 2 ** 30, level: "ok" as const },
  ],
  limits_override: {},
  credit_estimate: { class_a: 750_000, class_b: 1_500_000, egress: 33_750_000, storage: 0, total: 36_000_000 },
  estimate_note: "Estimated S3 cost in credits. An estimate, not a bill.",
  exceeded: [{ metric: "bytes_out", level: "soft", stopped: false, message: "Bytes sent reached 3.00 GB in 2026-11, past the soft limit of 2.00 GB.", created: "2026-11-25 14:30:00.000Z" }],
};

it("shows an app's usage against its limits, with an estimate, and no limit form for users", async () => {
  history.replaceState(null, "", `/#/apps/${id}/usage`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app, secrets: [] });
  const get = vi.spyOn(dropApi, "getUsage").mockResolvedValue(usage);
  render(<App />);
  expect(await screen.findByRole("meter", { name: "Bytes sent" })).toBeInTheDocument();
  expect(get).toHaveBeenCalledWith(id);
  expect(screen.getByText("Past the soft limit")).toBeInTheDocument();
  expect(screen.getByText(/past the soft limit of 2.00 GB/)).toBeInTheDocument();
  expect(screen.getByText("36 credits")).toBeInTheDocument();
  expect(screen.getByText("An estimate, not a bill.", { exact: false })).toBeInTheDocument();
  expect(screen.getByRole("table")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Save limits" })).not.toBeInTheDocument();
});

it("lets an administrator override an app's soft limits", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true });
  vi.spyOn(dropApi, "getUsage").mockResolvedValue(usage);
  const set = vi.spyOn(dropApi, "setUsageLimits").mockResolvedValue({});
  render(<UsagePanel app={app} />);
  fireEvent.change(await screen.findByLabelText("Bytes sent (GB)"), { target: { value: "5" } });
  fireEvent.click(screen.getByRole("button", { name: "Save limits" }));
  expect(await screen.findByText("Limits saved.")).toBeInTheDocument();
  expect(set).toHaveBeenCalledWith(id, { requests_a: 100000, requests_b: 1000000, bytes_out: 5 * 2 ** 30, stored_bytes: 2 ** 30 });
});

it("requires an exact slug in the permanent deletion dialog and returns to the app list", async () => {
  // jsdom does not implement the dialog element's top-layer methods.
  const modal = HTMLDialogElement.prototype;
  Object.defineProperties(modal, {
    showModal: { configurable: true, value(this: HTMLDialogElement) { this.open = true; } },
    close: { configurable: true, value(this: HTMLDialogElement) {
      this.open = false;
      this.dispatchEvent(new Event("close"));
    } },
  });
  history.replaceState(null, "", `/#/apps/${id}`);
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app, secrets: [], deletion_inventory: { release_count: 1, replica_mode: "local" },
  });
  const remove = vi.spyOn(dropApi, "deleteApp").mockResolvedValue({ accepted: true });
  vi.spyOn(dropApi, "listApps").mockResolvedValue({ apps: [], quota: { used: 0, limit: 10240, unlimited: false }, has_more: false });
  render(<App />);
  const open = await screen.findByRole("button", {name: "Delete app permanently"});
  await vi.waitFor(() => expect(open).toBeEnabled());
  fireEvent.click(open);
  fireEvent.click(await screen.findByRole("button", { name: "Keep the app" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(remove).not.toHaveBeenCalled();
  fireEvent.click(open);
  expect(await screen.findByText(/uses local storage/)).toBeInTheDocument();
  const field = screen.getByLabelText("Type hello-app to confirm");
  const submit = screen.getByRole("button", { name: "Delete Hello app" });
  fireEvent.change(field, {target: {value: "Hello-app"}});
  expect(submit).toBeDisabled();
  fireEvent.change(field, {target: {value: app.slug}});
  fireEvent.click(submit);
  expect(remove).toHaveBeenCalledWith(id, app.slug);
  expect(await screen.findByRole("heading", {name: "Your apps"})).toBeInTheDocument();
  expect(screen.queryByText(app.slug)).toBeNull();
});

it("can reopen a completed receipt after the original app is gone", async () => {
  history.replaceState(null, "", `/#/apps/${id}/deletion`);
  const readApp = vi.spyOn(dropApi, "getApp");
  vi.spyOn(dropApi, "listDeletions").mockResolvedValue({
    deletions: [{ app: id, slug: app.slug, completed: true, waiting_nodes: 0 }], has_more: false,
  });
  render(<App />);
  expect(await screen.findByRole("heading", {name: "Cleanup complete"})).toBeInTheDocument();
  expect(readApp).not.toHaveBeenCalled();
  expect(screen.getByText(app.slug)).toBeInTheDocument();
});

it.each(["#/custom/new", "#/private/new"])("creates a custom app from the hosted developer route %s", async route => {
  const apiModule = await import("./dropApi");
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  const digest = "c".repeat(64);
  const call = vi.spyOn(apiModule, "op").mockImplementation(async name => {
    if (name === "builder.build_import") return { product: "new-tool", version: "1.2", sha256: digest, minimum_multiplier: 5 };
    return { app };
  });
  history.replaceState(null, "", "/" + route);
  render(<App />);
  fireEvent.change(await screen.findByLabelText("App name"), { target: { value: "My experiment" } });
  fireEvent.change(screen.getByLabelText("Source"), { target: { value: "url" } });
  expect(screen.getByRole("button", { name: "Create app" })).toBeDisabled();
  fireEvent.change(screen.getByLabelText("Executable URL"), { target: { value: "https://example.test/tool" } });
  fireEvent.click(screen.getByRole("button", { name: "Check build" }));
  expect(await screen.findByText("New Tool · 1.2")).toBeVisible();
  expect(call).toHaveBeenCalledWith("builder.build_import", {url: "https://example.test/tool"});
  expect(screen.getByRole("radio", { name: /^5×/ })).toBeChecked();
  expect(screen.getAllByRole("radio")).toHaveLength(8);
  fireEvent.click(screen.getByRole("radio", { name: /^1×/ }));
  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await vi.waitFor(() => expect(call).toHaveBeenCalledWith("builder.build_create", { name: "My experiment", sha256: digest, multiplier: 1 }, expect.any(String)));
  expect(location.hash).toBe(`#/apps/${id}`);
});

it("shows the workspace overview and resizes a custom app without opening its runtime", async () => {
  const apiModule = await import("./dropApi");
  const call = vi.spyOn(apiModule, "op").mockResolvedValue({});
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, developer_private: true,
    private_tiered: true, current_release: release.id, installed_version: "1.3", executable_name: "field-notes",
    disk_resize_supported: true }, secrets: [] });
  vi.spyOn(dropApi, "listReleases").mockResolvedValue({ releases: [release], current_release: release.id, has_more: false });
  history.replaceState(null, "", `/#/apps/${id}`);
  render(<App />);
  expect(await screen.findByRole("heading", { name: "App settings" })).toBeVisible();
  expect(screen.getByText(/Installed · Field Notes 1.3/)).toBeVisible();
  expect(screen.getByRole("link", {name: "Open app"})).toHaveAttribute("href", "https://" + app.hostname);
  expect(screen.getByText("Custom")).toBeVisible();
  expect(screen.getByRole("heading", { name: "Builder tools" })).toBeVisible();
  expect(screen.getByRole("button", { name: "Stop app" })).toBeVisible();
  expect(screen.getByRole("link", { name: "Releases" })).toHaveAttribute("aria-current", "page");
  expect(screen.getByRole("button", {name: "Copy app URL"})).toBeVisible();
  expect(screen.getByRole("link", {name: "https://" + app.hostname})).toHaveAttribute("href", "https://" + app.hostname);
  expect(screen.queryByText("Testers")).toBeNull();
  await screen.findByText("Pending");
  const size = screen.getByLabelText("Resources");
  expect(size.querySelectorAll("option")).toHaveLength(8);
  fireEvent.change(size, {target: {value: "1"}});
  await vi.waitFor(() => expect(size).toHaveValue("1"));
  fireEvent.click(screen.getByRole("button", {name: "Save resources"}));
  await vi.waitFor(() => expect(call).toHaveBeenCalledWith("app.resize", {app: id, multiplier: 1}));
  expect(call).toHaveBeenCalledTimes(1);
});

it("uploads a private executable and deploys a selected release separately", async () => {
  const apiModule = await import("./dropApi");
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, developer_private: true }, secrets: [] });
  vi.spyOn(dropApi, "listReleases").mockResolvedValue({ releases: [older], current_release: "", has_more: false });
  const path = "/api/drop/upload/" + "T".repeat(32);
  const call = vi.spyOn(apiModule, "op").mockImplementation(async name => {
    if (name === "builder.upload_link") return { path, max_bytes: 90000000 };
    if (name === "builder.deploy") return { deployment_bumped: true, deployment_id: "new-private-deployment" };
    throw new Error("unexpected operation " + name);
  });
  const put = vi.spyOn(dropApi, "uploadRelease").mockResolvedValue({ release, created: true, deployed: false, deployment_id: "" });
  history.replaceState(null, "", `/#/apps/${id}/releases`);
  render(<App />);
  const file = await screen.findByLabelText("App file");
  expect(screen.queryByLabelText("Deploy it when the upload completes")).not.toBeInTheDocument();
  fireEvent.change(file, { target: { files: [elf()] } });
  const upload = screen.getByRole("button", { name: "Upload app file" });
  await vi.waitFor(() => expect(upload).toBeEnabled());
  fireEvent.click(upload);
  expect(await screen.findByText("Uploaded aaaaaaaaaaaa.")).toBeInTheDocument();
  expect(call).toHaveBeenCalledWith("builder.upload_link", { app: id, note: "" });
  expect(put).toHaveBeenCalledWith(path, expect.any(File), expect.any(Function));
  fireEvent.click(screen.getByRole("button", { name: "Deploy" }));
  expect(await screen.findByText(/Deployed bbbbbbbbbbbb/)).toBeInTheDocument();
  expect(call).toHaveBeenCalledWith("builder.deploy", { app: id, release: older.id });
});

it("generates a one-time CLI upload URL with copy actions, optional immediate deploy, refresh, and hide without persisting the token", async () => {
  const apiModule = await import("./dropApi");
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, developer_private: true, current_release: release.id }, secrets: [] });
  const uploadedRelease: Release = {
    ...release,
    id: "rel000000000003",
    sha256: "d".repeat(64),
    note: "v2.1",
    current: true,
  };
  const listReleases = vi
    .spyOn(dropApi, "listReleases")
    .mockResolvedValueOnce({ releases: [release], current_release: release.id, has_more: false })
    .mockResolvedValueOnce({ releases: [uploadedRelease, { ...release, current: false }], current_release: uploadedRelease.id, has_more: false });
  const tokenStr = "Z".repeat(32);
  const uploadPath = `/api/drop/upload/${tokenStr}`;
  const fullUrl = `${window.location.origin}${uploadPath}`;
  const expectedCurl = `curl -fsS -T ./path/to/binary "${fullUrl}"`;
  const call = vi.spyOn(apiModule, "op").mockImplementation(async (name) => {
    if (name === "builder.upload_link") {
      return {
        url: fullUrl,
        path: uploadPath,
        method: "PUT",
        max_bytes: 90 * 1024 * 1024,
        expires_at: "2026-12-23T16:15:00Z",
        activate: true,
        example: `curl -fT FILE '${fullUrl}'`,
      };
    }
    throw new Error("unexpected operation " + name);
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  history.replaceState(null, "", `/#/apps/${id}/releases`);
  render(<App />);

  expect(await screen.findByText("Upload from CLI / remote host")).toBeVisible();
  fireEvent.change(screen.getByLabelText("Note (optional)"), { target: { value: " v2.1 " } });
  fireEvent.click(screen.getByLabelText("Deploy immediately on upload"));
  fireEvent.click(screen.getByRole("button", { name: "Generate one-time upload URL" }));

  expect(await screen.findByLabelText("One-time upload URL")).toHaveTextContent(fullUrl);
  expect(call).toHaveBeenCalledWith("builder.upload_link", { app: id, note: "v2.1", activate: true });
  expect(screen.getByLabelText("Upload curl command")).toHaveTextContent(expectedCurl);
  const cliRegion = screen.getByRole("region", { name: "One-time upload URL details" });
  expect(cliRegion).toHaveTextContent(/One-time link/i);
  expect(cliRegion).toHaveTextContent(/90\.0 MiB/i);
  expect(cliRegion).toHaveTextContent(/Deploys immediately on upload/i);

  // Copy URL and Copy curl command copy exact values.
  fireEvent.click(screen.getByRole("button", { name: "Copy URL" }));
  await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith(fullUrl));
  fireEvent.click(screen.getByRole("button", { name: "Copy curl command" }));
  await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith(expectedCurl));

  // Capability token is never stored in web storage or navigation URL.
  expect(JSON.stringify(localStorage)).not.toContain(tokenStr);
  expect(JSON.stringify(sessionStorage)).not.toContain(tokenStr);
  expect(location.href).not.toContain(tokenStr);

  // Refresh releases picks up the newly uploaded release.
  fireEvent.click(screen.getByRole("button", { name: "Refresh releases" }));
  expect(await screen.findByText("dddddddddddd")).toBeVisible();
  expect(listReleases).toHaveBeenCalledTimes(2);

  // Hide URL removes the capability URL from the DOM.
  fireEvent.click(screen.getByRole("button", { name: "Hide URL" }));
  expect(screen.queryByLabelText("One-time upload URL")).not.toBeInTheDocument();
});

it("switches to Direct S3 mode for > 90 MiB binaries and finishes via builder.upload_complete", async () => {
  const apiModule = await import("./dropApi");
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...app, developer_private: true, current_release: release.id }, secrets: [] });
  const bigRelease: Release = { ...release, id: "rel000000000009", sha256: "f".repeat(64), size_bytes: 140 * 1024 * 1024, note: "big", current: true };
  vi.spyOn(dropApi, "listReleases")
    .mockResolvedValueOnce({ releases: [release], current_release: release.id, has_more: false })
    .mockResolvedValueOnce({ releases: [bigRelease], current_release: bigRelease.id, has_more: false });
  const uploadPath = `/api/drop/upload/${"S".repeat(32)}`;
  const s3Url = "https://s3.eu-north-1.amazonaws.com/bucket/releases/staging/up1234567890123?X-Amz-Signature=deadbeef";
  const call = vi.spyOn(apiModule, "op").mockImplementation(async (name) => {
    if (name === "builder.upload_link") {
      return {
        url: window.location.origin + uploadPath,
        path: uploadPath,
        method: "PUT",
        max_bytes: 512 * 1024 * 1024,
        single_max_bytes: 90 * 1024 * 1024,
        chunk_bytes: 16 * 1024 * 1024,
        upload_id: "up1234567890123",
        direct_upload: {
          url: s3Url,
          method: "PUT",
          headers: {
            "Content-Type": "application/octet-stream",
            "If-None-Match": "*",
          },
        },
        expires_at: "2026-12-23T16:15:00Z",
        activate: true,
        example: "",
      };
    }
    if (name === "builder.upload_complete") {
      return { release: bigRelease, created: true, deployed: true, deployment_id: `d-${id}-dep-9` };
    }
    throw new Error("unexpected operation " + name);
  });
  history.replaceState(null, "", `/#/apps/${id}/releases`);
  render(<App />);

  fireEvent.click(await screen.findByRole("button", { name: "Generate one-time upload URL" }));
  fireEvent.click(await screen.findByRole("button", { name: /Direct S3/i }));
  expect(screen.getByLabelText("One-time upload URL")).toHaveTextContent(s3Url);
  expect(screen.getByLabelText("Upload curl command")).toHaveTextContent(
    `curl -fsS -H 'Content-Type: application/octet-stream' -H 'If-None-Match: *' -T ./path/to/binary "${s3Url}"`,
  );

  fireEvent.click(screen.getByRole("button", { name: "Finish & verify upload" }));
  expect(await screen.findByText(`Uploaded ffffffffffff. Deployed: new deployment d-${id}-dep-9.`)).toBeVisible();
  expect(call).toHaveBeenCalledWith("builder.upload_complete", { upload_id: "up1234567890123" });
  expect(screen.queryByLabelText("One-time upload URL")).not.toBeInTheDocument();
});

it("accepts a commit without a deployed app",async()=>{
  const apiModule=await import("./dropApi");
  vi.spyOn(dropApi,"me").mockResolvedValue({...member,role:"builder"});
  vi.spyOn(dropApi,"listApps").mockResolvedValue({apps:[],quota:{used:0,limit:10240,unlimited:false},has_more:false});
  const submit=vi.spyOn(apiModule,"op").mockResolvedValue({});
  history.replaceState(null,"","/#/apps");
  render(<App/>);
  const url="https://github.com/example/app/commit/"+"a".repeat(40);
  fireEvent.change(await screen.findByLabelText("GitHub commit URL"),{target:{value:url}});
  fireEvent.click(screen.getByRole("button",{name:"Submit for catalog review"}));
  await vi.waitFor(()=>expect(submit).toHaveBeenCalledWith("builder.submit",{commit_url:url}));
});

it("opens a registered official workspace through Drop sign-in and keeps the direct address", async () => {
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app: {
      ...app,
      product: "crew",
      env: { POCKETCONTEXT_IDENTITY_LOGIN: JSON.stringify({ issuer: location.origin }) },
    },
    secrets: [],
  });
  history.replaceState(null, "", `/#/apps/${id}`);
  render(<App />);
  expect(await screen.findByRole("link", { name: "Open app" }))
    .toHaveAttribute("href", "https://" + app.hostname + "/api/drop/sign-in");
  expect(screen.getByRole("link", { name: "https://" + app.hostname }))
    .toHaveAttribute("href", "https://" + app.hostname);
});

it("keeps Open app consistent for Sites and explains custom domain requirement before activation", async () => {
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app: {
      ...app,
      product: "sites",
      hostname: "sites-demo.drop.test",
      custom_domain_notice:
        "Private PocketContext Sites app & MCP only — custom domain required to go live: connect your custom domain below.",
      custom_domain_placeholder: "www.yourdomain.com",
      env: { POCKETCONTEXT_IDENTITY_LOGIN: JSON.stringify({ issuer: location.origin }) },
    },
    secrets: [],
  });
  history.replaceState(null, "", `/#/apps/${id}`);
  render(<App />);
  expect(await screen.findByRole("link", { name: "Open app" }))
    .toHaveAttribute("href", "https://sites-demo.drop.test/api/drop/sign-in");
  expect(
    screen.getByText(/Private PocketContext Sites app & MCP only — custom domain required to go live/i),
  ).toBeVisible();
});

it("lets users rename an official app inline and supports cancel and Escape", async () => {
  let current = { ...app, product: "crew", name: "My Crew" };
  vi.spyOn(dropApi, "getApp").mockImplementation(async () => ({ app: current, secrets: [] }));
  const rename = vi.spyOn(dropApi, "renameApp").mockImplementation(async (_appId, nextName) => {
    current = { ...current, name: nextName };
    return current;
  });
  history.replaceState(null, "", `/#/apps/${id}`);
  render(<App />);

  expect(await screen.findByRole("heading", { level: 1, name: "My Crew" })).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Rename app" }));
  const input = screen.getByLabelText("App name");
  expect(input).toHaveValue("My Crew");

  // Escape cancels without calling API.
  fireEvent.change(input, { target: { value: "Temporary" } });
  fireEvent.keyDown(input, { key: "Escape" });
  expect(screen.getByRole("heading", { level: 1, name: "My Crew" })).toBeVisible();
  expect(rename).not.toHaveBeenCalled();

  // Save trims and calls app.rename, then updates heading.
  fireEvent.click(screen.getByRole("button", { name: "Rename app" }));
  fireEvent.change(screen.getByLabelText("App name"), { target: { value: "  Production Crew  " } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await vi.waitFor(() => expect(rename).toHaveBeenCalledWith(id, "Production Crew"));
  expect(await screen.findByRole("heading", { level: 1, name: "Production Crew" })).toBeVisible();
});

it("hides rename trigger for archived apps and lets developers rename custom apps", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  const custom = { ...app, developer_private: true, private_tiered: true, name: "Custom Tool" };
  const getApp = vi.spyOn(dropApi, "getApp").mockResolvedValue({ app: { ...custom, archived: true }, secrets: [] });
  history.replaceState(null, "", `/#/apps/${id}`);
  const { unmount } = render(<App />);

  expect(await screen.findByRole("heading", { level: 1, name: "Custom Tool" })).toBeVisible();
  expect(screen.queryByRole("button", { name: "Rename app" })).not.toBeInTheDocument();

  unmount();
  getApp.mockResolvedValue({ app: custom, secrets: [] });
  const rename = vi.spyOn(dropApi, "renameApp").mockRejectedValue(new OpError(400, "invalid_input", "The name must be 1-80 characters of text."));
  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "Rename app" }));
  fireEvent.change(screen.getByLabelText("App name"), { target: { value: "Updated Tool" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The name must be 1-80 characters of text.");
  expect(rename).toHaveBeenCalledWith(id, "Updated Tool");
});

it("shows real memory telemetry and data-driven rightsizing to developers, and hides it from standard users", async () => {
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "builder" });
  const custom = { ...app, developer_private: true, private_tiered: true, memory_mib: 256, disk_mib: 2048, name: "Mem Tool" };
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app: custom,
    secrets: [],
    memory: {
      window_days: 7,
      current_mib: 195,
      peak_mib: 208,
      limit_mib: 213,
      peak_percent: 98,
      oom_kills: 1,
      thrash_kills: 0,
      major_faults: 400,
      active_sample_seconds: 600,
      observed_hours: 2,
      recommendation: {
        status: "upsize",
        current_tier: 1,
        recommended_tier: 2,
        reason: "Observed 1 out-of-memory kill on 1× (peak 208 MiB / 213 MiB ceiling). Increase to 2× (512 MiB RAM) for headroom.",
        manifest_tier_hint: 2,
        manifest_note: "Observed evidence supports 2× (512 MiB RAM) as minimum_multiplier for catalog submission.",
      },
    },
  });
  history.replaceState(null, "", `/#/apps/${id}`);
  const { unmount } = render(<App />);

  expect(await screen.findByText(/Consider resizing to 2×/i)).toBeVisible();
  expect(screen.getByText(/208 MiB \/ 213 MiB \(98%\)/i)).toBeVisible();
  expect(screen.getByText(/Observed evidence supports 2×/i)).toBeVisible();
  const select = screen.getByLabelText("Resources") as HTMLSelectElement;
  expect(select.options[1].textContent).toContain("recommended");
  expect(select.options[3].textContent).not.toContain("recommended");

  fireEvent.click(screen.getByRole("button", { name: /Select 2× in Resources/i }));
  expect(select.value).toBe("2");
  unmount();

  // Standard user never sees memory telemetry or recommendations.
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "user" });
  vi.spyOn(dropApi, "getApp").mockResolvedValue({
    app: { ...app, product: "crew", name: "User Crew" },
    secrets: [],
  });
  render(<App />);
  expect(await screen.findByRole("heading", { level: 1, name: "User Crew" })).toBeVisible();
  expect(screen.queryByText(/Memory \(7d peak\)/i)).not.toBeInTheDocument();
  expect(screen.queryByText(/Consider resizing/i)).not.toBeInTheDocument();
});
