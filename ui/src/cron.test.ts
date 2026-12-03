import { describe, expect, it } from "vitest";
import { buildCron, describeCron, detectCadence, previewCron, timezoneOptions } from "./cron";

describe("cron helpers", () => {
  it("recognizes jittered daily schedules as Daily instead of Custom cron", () => {
    expect(detectCadence("36 14 * * *", false)).toEqual({
      mode: "daily",
      minute: 36,
      hour: 14,
      weekday: 0,
    });
    expect(describeCron("36 14 * * *")).toBe("Daily at 14:36");
  });

  it("round-trips cadence modes into 5-field cron expressions", () => {
    expect(buildCron({ mode: "hourly", minute: 15, hour: 0, weekday: 0 }, "")).toBe("15 * * * *");
    expect(buildCron({ mode: "every6h", minute: 0, hour: 0, weekday: 0 }, "")).toBe("0 */6 * * *");
    expect(buildCron({ mode: "daily", minute: 30, hour: 3, weekday: 0 }, "")).toBe("30 3 * * *");
    expect(buildCron({ mode: "weekly", minute: 0, hour: 4, weekday: 0 }, "")).toBe("0 4 * * 0");
    expect(detectCadence("0 4 * * 7", true).mode).toBe("weekly");
    expect(detectCadence("30 8 * * 1-5", true).mode).toBe("custom");
    expect(describeCron("30 8 * * 1-5")).toBe("Weekdays at 08:30");
  });

  it("computes the next 3 upcoming runs in an IANA timezone and rejects invalid cron", () => {
    const base = new Date("2026-12-03T12:00:00Z");
    const ok = previewCron("30 8 * * 1-5", "Europe/Rome", 3, base);
    expect(ok.valid).toBe(true);
    expect(ok.runs).toHaveLength(3);
    // Dec 4 (Fri), Dec 7 (Mon), Dec 8 (Tue) at 08:30 CET = 07:30Z
    expect(ok.runs.map((d) => d.toISOString())).toEqual([
      "2026-12-04T07:30:00.000Z",
      "2026-12-07T07:30:00.000Z",
      "2026-12-08T07:30:00.000Z",
    ]);

    const bad = previewCron("99 * * * *", "UTC", 3, base);
    expect(bad.valid).toBe(false);
    expect(bad.error).toBeTruthy();
  });

  it("includes UTC and any current timezone in timezoneOptions", () => {
    const opts = timezoneOptions("Asia/Jakarta");
    expect(opts.some((o) => o.value === "UTC")).toBe(true);
    expect(opts.some((o) => o.value === "Asia/Jakarta")).toBe(true);
  });
});
