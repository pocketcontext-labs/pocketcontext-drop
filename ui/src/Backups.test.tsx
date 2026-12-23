import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import Backups, { AppBackupSetting } from "./Backups";
import * as operations from "./dropApi";
import { pb } from "./api";

const workspace = {
  id: "workspace000001",
  name: "My Crew",
  slug: "crew-source",
};
const ready = {
  id: "backup000000001",
  app: workspace.id,
  name: workspace.name,
  state: "ready",
  created: 1795773600,
  bytes: 256 * 1024,
  microcredits_per_gib_month: 0,
};
const snapshot = () => ({
  eligible_apps: [workspace],
  backups: [ready],
  policies: [] as {
    app: string;
    next_at: number;
    cron_expr?: string;
    timezone?: string;
  }[],
  jobs: [] as {
    id: string;
    backup: string;
    app: string;
    kind: string;
    state: string;
  }[],
  pricing: {
    microcredits_per_gib_month: 1_500_000,
    available_microcredits: 4_000_000,
  },
});
beforeEach(() => {
  HTMLDialogElement.prototype.showModal = function () {
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close = function () {
    this.removeAttribute("open");
    this.dispatchEvent(new Event("close"));
  };
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  pb.authStore.clear();
});

it("queues a manual capture even when automatic backups are off, and toggles the schedule independently", async () => {
  const data = snapshot();
  const other = {
    id: "workspace000002",
    name: "Experiment",
    slug: "crew-other",
  };
  data.eligible_apps.push(other);
  const op = vi
    .spyOn(operations, "op")
    .mockImplementation(async (name, input) => {
      if (name === "backup.configure")
        data.policies = [{ app: other.id, next_at: 1795852800 }];
      if (name === "backup.create") expect(input).toEqual({ app: other.id });
      return name === "backup.list" ? structuredClone(data) : {};
    });
  render(<Backups initialApp={other.id} />);
  expect(await screen.findByLabelText("App")).toHaveValue(other.id);
  expect(
    screen.getByText(/Estimated storage through expiry · 0 credits/),
  ).toBeVisible();
  expect(screen.getByRole("button", { name: "Back up now" })).toBeEnabled();
  expect(screen.getByText(/1.5 credits per GiB-month/)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Back up now" }));
  expect(await screen.findByText("Backup queued.")).toBeVisible();
  expect(op).toHaveBeenCalledWith(
    "backup.create",
    { app: other.id },
    expect.any(String),
  );
  fireEvent.click(screen.getByRole("switch", { name: /Automatic backups/ }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("backup.configure", {
      app: other.id,
      enabled: true,
    }),
  );
});

it("requires sliding all the way right before replacing the original app", async () => {
  const op = vi.spyOn(operations, "op").mockResolvedValue(snapshot());
  render(<Backups />);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByLabelText("Destination"), {
    target: { value: "same" },
  });
  expect(
    dialog.queryByRole("button", { name: "Replace original app" }),
  ).toBeNull();
  const slider = dialog.getByRole("slider", {
    name: "Slide to replace original app",
  });
  fireEvent.click(slider);
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  expect(op).not.toHaveBeenCalledWith(
    "backup.restore",
    expect.anything(),
    expect.anything(),
  );
  for (let i = 1; i < 10; i++) fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.restore",
      { backup: ready.id, same_app: workspace.slug },
      expect.any(String),
    ),
  );
});

it("restores a retained backup into a new app when the original was deleted", async () => {
  const data = snapshot();
  data.eligible_apps = [];
  const op = vi.spyOn(operations, "op").mockResolvedValue(data);
  render(<Backups />);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  expect(screen.queryByRole("option", { name: "Original app" })).toBeNull();
  fireEvent.change(screen.getByLabelText("New app name"), {
    target: { value: "Recovered Crew" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Restore into new app" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.restore",
      { backup: ready.id, new_name: "Recovered Crew" },
      expect.any(String),
    ),
  );
});

it("keeps download available with exhausted credits and uses the current owner token", async () => {
  const data = snapshot();
  data.pricing.available_microcredits = 0;
  vi.spyOn(operations, "op").mockResolvedValue(data);
  pb.authStore.save("fixture-token", {
    id: "owner001",
    collectionId: "_pb_users_auth_",
    collectionName: "users",
  });
  const fetcher = vi
    .fn()
    .mockResolvedValue(new Response(new Uint8Array([80, 75])));
  vi.stubGlobal("fetch", fetcher);
  vi.stubGlobal(
    "URL",
    class extends URL {
      static createObjectURL = vi.fn(() => "blob:fixture");
      static revokeObjectURL = vi.fn();
    },
  );
  const click = vi
    .spyOn(HTMLAnchorElement.prototype, "click")
    .mockImplementation(() => {});
  render(<Backups />);
  expect(await screen.findByRole("switch", { name: /Automatic backups/ })).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Download ZIP" }));
  await waitFor(() => expect(click).toHaveBeenCalledOnce());
  expect(fetcher).toHaveBeenCalledWith(
    `/api/drop/backups/${ready.id}/download`,
    expect.objectContaining({
      headers: {
        Authorization: "Bearer fixture-token",
        Accept: "application/json, application/zip",
      },
    }),
  );
});

it("downloads directly via presigned JSON URL without buffering a blob", async () => {
  const data = snapshot();
  vi.spyOn(operations, "op").mockResolvedValue(data);
  pb.authStore.save("fixture-token", {
    id: "owner001",
    collectionId: "_pb_users_auth_",
    collectionName: "users",
  });
  const fetcher = vi.fn().mockResolvedValue(
    new Response(
      JSON.stringify({
        url: "https://s3.example.test/backups/owner001/backup000000001?X-Amz-Signature=abc",
        filename: "backup-backup000000001.zip",
      }),
      { status: 200, headers: { "Content-Type": "application/json" } },
    ),
  );
  vi.stubGlobal("fetch", fetcher);
  const clicked: string[] = [];
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    clicked.push(this.href);
  });
  render(<Backups />);
  fireEvent.click(await screen.findByRole("button", { name: "Download ZIP" }));
  await waitFor(() => expect(clicked).toHaveLength(1));
  expect(clicked[0]).toContain("https://s3.example.test/backups/owner001/");
});

it("saves custom backup cron expression and timezone and recognizes jittered daily schedules", async () => {
  const data = snapshot();
  data.policies = [
    {
      app: workspace.id,
      next_at: 1795852800,
      cron_expr: "36 14 * * *",
      timezone: "UTC",
    },
  ];
  const op = vi.spyOn(operations, "op").mockImplementation(async (name) => {
    return name === "backup.list" ? structuredClone(data) : {};
  });
  render(<Backups />);
  // Jittered daily default opens in Daily mode rather than Custom cron.
  expect(
    await screen.findByRole("button", { name: "Daily", pressed: true }),
  ).toBeVisible();
  expect(screen.getByLabelText("Time")).toHaveValue("14:36");
  expect(screen.getByText("Next runs")).toBeVisible();
  expect(screen.getByRole("button", { name: "Save schedule" })).toBeDisabled();

  fireEvent.click(screen.getByRole("button", { name: "Custom" }));
  fireEvent.change(screen.getByLabelText("Cron expression"), {
    target: { value: "0 */6 * * *" },
  });
  fireEvent.change(screen.getByLabelText("Timezone"), {
    target: { value: "Europe/Rome" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save schedule" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("backup.configure", {
      app: workspace.id,
      enabled: true,
      cron_expr: "0 */6 * * *",
      timezone: "Europe/Rome",
    }),
  );
  expect(await screen.findByText("Backup schedule saved.")).toBeVisible();
});

it("links from settings to the selected app and hides the toggle for unsupported releases", async () => {
  vi.spyOn(operations, "op").mockResolvedValue(snapshot());
  const { rerender } = render(<AppBackupSetting app={workspace.id} />);
  expect(
    await screen.findByRole("switch", { name: /Automatic backups/ }),
  ).toBeVisible();
  expect(screen.getByRole("link", { name: "Manage backups" })).toHaveAttribute(
    "href",
    `#/backups?app=${workspace.id}`,
  );
  rerender(<AppBackupSetting app="other" />);
  expect(
    screen.queryByRole("switch", { name: /Automatic backups/ }),
  ).toBeNull();
});

it("requires sliding all the way right to delete a backup and refreshes the list", async () => {
  const data = snapshot();
  const op = vi
    .spyOn(operations, "op")
    .mockImplementation(async (name, input) => {
      if (name === "backup.delete") {
        expect(input).toEqual({ backup: ready.id });
        data.backups = [];
        return { deleted: ready.id };
      }
      return name === "backup.list" ? structuredClone(data) : {};
    });
  render(<Backups />);
  fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
  const dialog = within(screen.getByRole("dialog"));
  const slider = dialog.getByRole("slider", { name: "Slide to delete backup" });
  fireEvent.click(slider);
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  expect(op).not.toHaveBeenCalledWith(
    "backup.delete",
    expect.anything(),
    expect.anything(),
  );
  for (let i = 1; i < 10; i++) fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.delete",
      { backup: ready.id },
      expect.any(String),
    ),
  );
  expect(await screen.findByText("Backup deleted.")).toBeVisible();
  expect(await screen.findByText("No backups yet.")).toBeVisible();
});

it("disables backup deletion while a restore is pending and lets owners cancel", async () => {
  const data = snapshot();
  data.jobs.push({
    id: "job000000000001",
    backup: ready.id,
    app: workspace.id,
    kind: "restore",
    state: "pending",
  });
  data.backups.push({
    ...ready,
    id: "backup000000002",
    name: "Failed Crew",
    state: "failed",
    bytes: 0,
  });
  const op = vi.spyOn(operations, "op").mockResolvedValue(data);
  render(<Backups />);
  const buttons = await screen.findAllByRole("button", { name: "Delete" });
  expect(buttons[0]).toBeDisabled();
  expect(buttons[1]).toBeEnabled();
  fireEvent.click(buttons[1]);
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Keep backup" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(op).not.toHaveBeenCalledWith(
    "backup.delete",
    expect.anything(),
    expect.anything(),
  );
});

it("hides Resources for standard users and shows it for developers in restore and import dialogs", async () => {
  const data = {
    ...snapshot(),
    import_products: [{ product: "crew", minimum_multiplier: 2 }],
  };
  const op = vi.spyOn(operations, "op").mockResolvedValue(data);

  // Standard user: no Resources selector in Restore or Import dialogs.
  const { unmount } = render(<Backups developer={false} />);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  let dialog = within(screen.getByRole("dialog"));
  expect(dialog.queryByLabelText("Resources")).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: "Restore into new app" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.restore",
      { backup: ready.id, new_name: `${ready.name} restored` },
      expect.any(String),
    ),
  );
  fireEvent.click(await screen.findByRole("button", { name: "Import backup" }));
  dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByLabelText("Destination"), {
    target: { value: "new" },
  });
  expect(dialog.queryByLabelText("Resources")).toBeNull();
  unmount();

  // Developer: sees Resources selector in both Restore and Import dialogs and sends chosen multiplier.
  op.mockClear();
  render(<Backups developer={true} />);
  fireEvent.click(await screen.findByRole("button", { name: "Restore" }));
  dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByLabelText("Resources"), {
    target: { value: "4" },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Restore into new app" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.restore",
      { backup: ready.id, new_name: `${ready.name} restored`, multiplier: 4 },
      expect.any(String),
    ),
  );
  fireEvent.click(await screen.findByRole("button", { name: "Import backup" }));
  dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByLabelText("Destination"), {
    target: { value: "new" },
  });
  expect(dialog.getByLabelText("Resources")).toBeVisible();
});

it("uploads archives larger than chunk_bytes in sequential same-origin Content-Range chunks", async () => {
  const data = {
    ...snapshot(),
    import_products: [{ product: "crew" }],
  };
  const op = vi
    .spyOn(operations, "op")
    .mockImplementation(async (name, input) => {
      if (name === "backup.list") return structuredClone(data);
      if (name === "backup.import_begin") {
        expect(input).toEqual({ product: "crew", name: "Large Crew", bytes: 10 });
        return {
          backup: "imp000000000001",
          product: "crew",
          max_bytes: 1024,
          expires_at: "2026-12-04T12:00:00Z",
          proxy_upload: {
            path: "/api/drop/upload/chunktoken1234567890123456789012",
            method: "PUT",
            max_bytes: 1024,
            chunk_bytes: 4,
          },
        };
      }
      if (name === "backup.import_apply") {
        expect(input).toEqual({ backup: "imp000000000001", new_name: "Large Crew" });
        return { backup: "imp000000000001", job: "job1", app: "app1" };
      }
      return {};
    });
  const ranges: string[] = [];
  const fetcher = vi.fn(async (_url: string, init?: RequestInit) => {
    const h = (init?.headers ?? {}) as Record<string, string>;
    ranges.push(h["Content-Range"] || "");
    const done = ranges.length === 3;
    return new Response(
      JSON.stringify(done ? { state: "ready" } : { state: "uploading" }),
      { status: done ? 200 : 202 },
    );
  });
  vi.stubGlobal("fetch", fetcher);

  render(<Backups developer={false} />);
  fireEvent.click(await screen.findByRole("button", { name: "Import backup" }));
  const dialog = within(screen.getByRole("dialog"));
  const file = new File([new Uint8Array(10)], "crew-backup.zip", {
    type: "application/zip",
  });
  fireEvent.change(dialog.getByLabelText("Backup archive (.zip)"), {
    target: { files: [file] },
  });
  fireEvent.change(dialog.getByLabelText("Destination"), {
    target: { value: "new" },
  });
  fireEvent.change(dialog.getByLabelText("New app name"), {
    target: { value: "Large Crew" },
  });
  fireEvent.submit(
    dialog.getByRole("button", { name: "Upload & import" }).closest("form")!,
  );

  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.import_apply",
      { backup: "imp000000000001", new_name: "Large Crew" },
      expect.any(String),
    ),
  );
  expect(ranges).toEqual(["bytes 0-3/10", "bytes 4-7/10", "bytes 8-9/10"]);
  expect(await dialog.findByText("Restoring…")).toBeVisible();
  expect(dialog.getByRole("button", { name: "Continue in background" })).toBeVisible();
});

it("resumes chunked upload on 409 upload_offset_mismatch and shows Open app when restore completes", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    let jobState: "pending" | "complete" = "pending";
    const op = vi
      .spyOn(operations, "op")
      .mockImplementation(async (name) => {
        if (name === "backup.list") {
          return {
            ...snapshot(),
            import_products: [{ product: "crew" }],
            jobs: [
              {
                id: "job-resume-1",
                backup: "imp000000000002",
                app: "app-restored-1",
                kind: "restore",
                state: jobState,
              },
            ],
          };
        }
        if (name === "backup.import_begin") {
          return {
            backup: "imp000000000002",
            product: "crew",
            max_bytes: 1024,
            expires_at: "2026-12-04T12:00:00Z",
            proxy_upload: {
              path: "/api/drop/upload/resumetoken123456789012345678901",
              method: "PUT",
              max_bytes: 1024,
              chunk_bytes: 4,
            },
          };
        }
        if (name === "backup.import_apply") {
          return {
            backup: "imp000000000002",
            job: "job-resume-1",
            app: "app-restored-1",
            hostname: "restored-crew.apps.example.test",
          };
        }
        return {};
      });
    const ranges: string[] = [];
    let call = 0;
    const fetcher = vi.fn(async (_url: string, init?: RequestInit) => {
      call++;
      const h = (init?.headers ?? {}) as Record<string, string>;
      ranges.push(h["Content-Range"] || "");
      if (call === 1) {
        return new Response(
          JSON.stringify({
            code: "upload_offset_mismatch",
            data: { received_bytes: 4 },
          }),
          { status: 409 },
        );
      }
      const done = h["Content-Range"] === "bytes 8-9/10";
      return new Response(
        JSON.stringify(done ? { state: "ready" } : { state: "uploading" }),
        { status: done ? 200 : 202 },
      );
    });
    vi.stubGlobal("fetch", fetcher);

    render(<Backups developer={false} />);
    fireEvent.click(await screen.findByRole("button", { name: "Import backup" }));
    const dialog = within(screen.getByRole("dialog"));
    const file = new File([new Uint8Array(10)], "crew-backup.zip", {
      type: "application/zip",
    });
    fireEvent.change(dialog.getByLabelText("Backup archive (.zip)"), {
      target: { files: [file] },
    });
    fireEvent.change(dialog.getByLabelText("Destination"), {
      target: { value: "new" },
    });
    fireEvent.change(dialog.getByLabelText("New app name"), {
      target: { value: "Resumed Crew" },
    });
    fireEvent.submit(
      dialog.getByRole("button", { name: "Upload & import" }).closest("form")!,
    );

    await waitFor(() => expect(op).toHaveBeenCalledWith("backup.import_apply", expect.any(Object), expect.any(String)));
    expect(ranges).toEqual(["bytes 0-3/10", "bytes 4-7/10", "bytes 8-9/10"]);
    expect(await dialog.findByText("Restoring…")).toBeVisible();

    jobState = "complete";
    await vi.advanceTimersByTimeAsync(2200);
    const openLink = await dialog.findByRole("link", { name: "Open app →" });
    expect(openLink).toHaveAttribute("href", "https://restored-crew.apps.example.test");
  } finally {
    vi.useRealTimers();
  }
});

it("requires sliding all the way right to replace an existing app during backup import", async () => {
  const op = vi
    .spyOn(operations, "op")
    .mockImplementation(async (name, input) => {
      if (name === "backup.list") return snapshot();
      if (name === "backup.import_begin") {
        expect(input).toEqual({ target_app: workspace.id, bytes: 4 });
        return {
          backup: "imp000000000003",
          product: "crew",
          max_bytes: 1024,
          expires_at: "2026-12-04T12:00:00Z",
          proxy_upload: {
            path: "/api/drop/upload/replacetoken12345678901234567890",
            method: "PUT",
            max_bytes: 1024,
            chunk_bytes: 1024,
          },
        };
      }
      if (name === "backup.import_apply") {
        expect(input).toEqual({
          backup: "imp000000000003",
          target_app: workspace.id,
          same_app: workspace.slug,
        });
        return { backup: "imp000000000003", job: "job-imp-1", app: workspace.id };
      }
      return {};
    });
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify({ state: "ready" }), { status: 200 })),
  );

  render(<Backups developer={false} />);
  fireEvent.click(await screen.findByRole("button", { name: "Import backup" }));
  const dialog = within(screen.getByRole("dialog"));
  const slider = dialog.getByRole("slider", {
    name: "Slide to replace app with backup",
  });
  expect(slider).toHaveAttribute("aria-disabled", "true");

  const file = new File([new Uint8Array(4)], "backup.zip", {
    type: "application/zip",
  });
  fireEvent.change(dialog.getByLabelText("Backup archive (.zip)"), {
    target: { files: [file] },
  });
  expect(slider).toHaveAttribute("aria-disabled", "false");

  for (let i = 0; i < 10; i++) fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });

  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "backup.import_apply",
      {
        backup: "imp000000000003",
        target_app: workspace.id,
        same_app: workspace.slug,
      },
      expect.any(String),
    ),
  );
});

it("enables backups without prepaid credits in metered mode", async () => {
  vi.spyOn(operations, "op").mockResolvedValue({
    ...snapshot(),
    pricing: {
      microcredits_per_gib_month: 2_875_000,
      available_microcredits: 0,
      metered: true,
    },
  });

  render(<Backups developer={false} billingMode="metered" />);
  const backupBtn = await screen.findByRole("button", { name: "Back up now" });
  expect(backupBtn).toBeEnabled();
  expect(screen.getByRole("switch")).toBeEnabled();
  expect(screen.queryByText(/Add credits/i)).not.toBeInTheDocument();
});
