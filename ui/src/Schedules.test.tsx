import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import Schedules, { AppSchedulesPanel } from "./Schedules";
import * as operations from "./dropApi";

const app = { id: "app000000000001", name: "Cron App", slug: "cron-app" };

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
});

it("creates, edits, triggers, pauses and deletes a cron schedule from the top-level Schedules page", async () => {
  const state = {
    eligible_apps: [app],
    schedules: [] as Array<{
      id: string;
      app: string;
      name: string;
      kind: string;
      cron_expr: string;
      timezone: string;
      job: string;
      params?: Record<string, unknown>;
      timeout_sec: number;
      enabled: boolean;
      next_at: number;
    }>,
    runs: [] as Array<{
      id: string;
      schedule: string;
      app: string;
      trigger: string;
      job: string;
      scheduled_at: number;
      state: string;
      status_code?: number;
      duration_ms?: number;
      created: number;
    }>,
  };
  const op = vi.spyOn(operations, "op").mockImplementation(async (name, input) => {
    if (name === "schedule.create") {
      const inp = input as Record<string, unknown>;
      state.schedules.push({
        id: "sched0000000001",
        app: app.id,
        name: String(inp.name),
        kind: "cron",
        cron_expr: String(inp.cron_expr),
        timezone: String(inp.timezone),
        job: String(inp.job),
        params: inp.params as Record<string, unknown>,
        timeout_sec: Number(inp.timeout_sec),
        enabled: true,
        next_at: 1795852800,
      });
      return { id: "sched0000000001" };
    }
    if (name === "schedule.run") {
      state.runs.push({
        id: "run000000000001",
        schedule: "sched0000000001",
        app: app.id,
        trigger: "manual",
        job: "nightly-digest",
        scheduled_at: 1795852800,
        state: "complete",
        status_code: 200,
        duration_ms: 118,
        created: 1795852800,
      });
      return { job: "run000000000001" };
    }
    if (name === "schedule.update") {
      const inp = input as Record<string, unknown>;
      if (typeof inp.enabled === "boolean") state.schedules[0].enabled = inp.enabled;
      if (typeof inp.cron_expr === "string") state.schedules[0].cron_expr = inp.cron_expr;
      return { id: "sched0000000001" };
    }
    if (name === "schedule.delete") {
      state.schedules = [];
      return { deleted: "sched0000000001" };
    }
    return structuredClone(state);
  });

  render(<Schedules />);
  fireEvent.click(await screen.findByRole("button", { name: "+ New schedule" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByLabelText("Task name"), {
    target: { value: "nightly-digest" },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Custom" }));
  fireEvent.change(dialog.getByLabelText("Cron expression"), {
    target: { value: "0 3 * * *" },
  });
  fireEvent.change(dialog.getByLabelText("Timezone"), {
    target: { value: "Europe/Rome" },
  });
  fireEvent.change(dialog.getByLabelText("Settings (JSON)"), {
    target: { value: '{"window":"24h"}' },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Create schedule" }));

  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("schedule.create", {
      app: app.id,
      name: "nightly-digest",
      job: "nightly-digest",
      cron_expr: "0 3 * * *",
      timezone: "Europe/Rome",
      params: { window: "24h" },
      timeout_sec: 60,
    }),
  );
  expect(
    await screen.findByText("nightly-digest", { selector: "strong" }),
  ).toBeVisible();

  fireEvent.click(screen.getByRole("button", { name: "Run now" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "schedule.run",
      { schedule: "sched0000000001" },
      expect.any(String),
    ),
  );
  expect(await screen.findByText("Succeeded")).toBeVisible();

  fireEvent.click(screen.getByRole("button", { name: "Pause" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("schedule.update", {
      schedule: "sched0000000001",
      enabled: false,
    }),
  );

  fireEvent.click(screen.getByRole("button", { name: "Delete" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("schedule.delete", {
      schedule: "sched0000000001",
    }),
  );
});

it("shows a calm plain-English empty state on the Schedules page when no apps support schedules", async () => {
  vi.spyOn(operations, "op").mockResolvedValue({
    eligible_apps: [],
    schedules: [],
    runs: [],
  });
  render(<Schedules />);
  expect(await screen.findByText("No scheduled tasks yet")).toBeVisible();
  expect(screen.queryByRole("button", { name: "+ New schedule" })).toBeNull();
});

it("hides the App Settings schedules summary when the app does not declare cron_webhook_v1", async () => {
  vi.spyOn(operations, "op").mockResolvedValue({
    eligible_apps: [],
    schedules: [],
    runs: [],
  });
  const { container } = render(<AppSchedulesPanel app={app.id} />);
  await waitFor(() =>
    expect(operations.op).toHaveBeenCalledWith("schedule.list", { app: app.id }),
  );
  expect(container).toBeEmptyDOMElement();
});
