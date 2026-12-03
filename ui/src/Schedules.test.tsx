import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { AppSchedulesPanel } from "./Schedules";
import * as operations from "./dropApi";

const app = { id: "app000000000001", name: "Cron App", slug: "cron-app" };

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("creates, triggers, pauses and deletes a cron schedule", async () => {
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
        state: "pending",
        created: 1795852800,
      });
      return { id: "run000000000001" };
    }
    if (name === "schedule.update") {
      state.schedules[0].enabled = false;
      return { id: "sched0000000001" };
    }
    if (name === "schedule.delete") {
      state.schedules = [];
      return { deleted: "sched0000000001" };
    }
    return structuredClone(state);
  });

  render(<AppSchedulesPanel app={app.id} />);
  fireEvent.change(await screen.findByLabelText("Schedule name"), {
    target: { value: "nightly-digest" },
  });
  fireEvent.change(screen.getByLabelText("Cron expression"), {
    target: { value: "0 3 * * *" },
  });
  fireEvent.change(screen.getByLabelText("Timezone"), {
    target: { value: "Europe/Rome" },
  });
  fireEvent.change(screen.getByLabelText("Parameters (JSON object)"), {
    target: { value: '{"window":"24h"}' },
  });
  fireEvent.click(screen.getByRole("button", { name: "Add schedule" }));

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
  expect(await screen.findByText("nightly-digest")).toBeVisible();

  fireEvent.click(screen.getByRole("button", { name: "Run now" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "schedule.run",
      { schedule: "sched0000000001" },
      expect.any(String),
    ),
  );
  expect(await screen.findByText(/nightly-digest \(manual\)/)).toBeVisible();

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

it("hides itself when the app does not declare cron_webhook_v1", async () => {
  vi.spyOn(operations, "op").mockResolvedValue({
    eligible_apps: [],
    schedules: [],
    runs: [],
  });
  const { container } = render(<AppSchedulesPanel app={app.id} />);
  await waitFor(() => expect(operations.op).toHaveBeenCalledWith("schedule.list", { app: app.id }));
  expect(container).toBeEmptyDOMElement();
});
