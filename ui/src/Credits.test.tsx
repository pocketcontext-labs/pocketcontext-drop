import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import Credits from "./Credits";
import { computeRunway, formatCredits, formatSignedCredits } from "./creditRunway";
import { op } from "./dropApi";

vi.mock("./dropApi", () => ({ op: vi.fn() }));
afterEach(cleanup);

it("searches and pages customer credit accounts for admins", async () => {
  vi.mocked(op).mockImplementation(async (name, input) => {
    const query = (input as { query?: string; offset?: number } | undefined) ?? {};
    if (name === "credits.accounts") return {
      accounts: [{ id: "u1", email: `${query.query || "user"}-${query.offset || 0}@example.test`, balance: 0, purchases: 0 }],
      has_more: (query.offset || 0) === 0,
    };
    return { account: "self", state: { balance: 0, available: 500_000_000, overdraft_limit: 500 }, settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 }, entries: [], apps: [] };
  });
  render(<Credits admin />);
  await waitFor(() => expect(screen.getByRole("option", { name: /user-0@example\.test/ })).toBeInTheDocument());
  expect(op).toHaveBeenCalledWith("credits.accounts", { offset: 0, limit: 25, query: "" });
  expect(vi.mocked(op).mock.calls.filter(([name]) => name === "credits.accounts")).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("credits.accounts", { offset: 25, limit: 25, query: "" }));
  fireEvent.change(screen.getByLabelText("Find an account"), { target: { value: "sample@" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("credits.accounts", { offset: 0, limit: 25, query: "sample@" }));
  fireEvent.change(screen.getByLabelText("Sort by"), { target: { value: "balance_asc" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("credits.accounts", { offset: 0, limit: 25, query: "sample@", sort: "balance_asc" }));
});

it("pages and filters transaction history through the server", async () => {
  vi.mocked(op).mockImplementation(async (_name, input) => {
    const { before = 0 } = (input as { before?: number } | undefined) ?? {};
    return {
      account: "self",
      state: { balance: 0, available: 500_000_000, overdraft_limit: 500 },
      apps: [],
      settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
      has_more: !before,
      entries: [{ id: before ? 8 : 9, kind: "compute", delta: -1_000_000, app: "app-1", created: 1_700_000_000 }],
    };
  });
  render(<Credits admin={false} />);
  await waitFor(() => expect(screen.getByRole("button", { name: "Older transactions" })).toBeInTheDocument());
  fireEvent.click(screen.getByRole("button", { name: "Older transactions" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("credits.get", { account: "", before: 9, limit: 25, query: "", kind: "" }));
  fireEvent.change(screen.getByLabelText("Entry type"), { target: { value: "compute" } });
  fireEvent.change(screen.getByLabelText("Find transactions"), { target: { value: "Atlas" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("credits.get", { account: "", before: 0, limit: 25, query: "Atlas", kind: "compute" }));
});

it("displays negative balance, available overdraft credits, and days left cleanly", async () => {
  vi.mocked(op).mockImplementation(async () => {
    return {
      account: "self",
      state: {
        balance: -100_000_000,
        available: 400_000_000,
        overdraft_limit: 500,
        daily_cost: 40_000_000,
        awake_rate: 2,
        active_rate: 2,
      },
      apps: [{ id: "a1", name: "Crew", awake: true, rate: 2, tier_rate: 2, compute: 100_000_000, s3: 0, backup_storage: 0 }],
      settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
      has_more: false,
      entries: [],
    };
  });
  render(<Credits admin={false} />);
  expect(await screen.findByText("400 credits")).toBeVisible();
  expect(screen.getByText(/Balance −100/)).toBeVisible();
  expect(screen.getByText("~10 days left")).toBeVisible();
  expect(screen.getByText(/Try apps, S3 files, backups, and restores/i)).toBeVisible();
});

it("formats credits to 2 decimals and computes days left across states", () => {
  expect(formatCredits(499_925_123)).toBe("499.93");
  expect(formatCredits(-33_334)).toBe("−0.03");
  expect(formatCredits(-556)).toBe("−< 0.01");
  expect(formatSignedCredits(500_000_000)).toBe("+500");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500, active_rate: 2 }).label).toBe("~10 days left");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500, daily_cost: 100_000_000 }).label).toBe("~5.0 days left");
  expect(computeRunway({ balance: -500_000_000, available: 0, overdraft_limit: 500, blocked: true }).label).toBe("0 days left");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500 }).label).toBe("");
});

it("displays S3 & egress charges, live estimate, and > €0.00 unblock message when blocked", async () => {
  vi.mocked(op).mockImplementation(async () => ({
    account: "self",
    state: {
      balance: -520_000_000,
      available: 0,
      overdraft_limit: 500,
      blocked: true,
      live_s3_today: 1_500_000,
    },
    apps: [{ id: "a1", name: "Crew", awake: false, rate: 0, tier_rate: 2, compute: 500_000_000, s3: 20_000_000, live_s3: 1_500_000, backup_storage: 0 }],
    settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
    has_more: false,
    entries: [{ id: 10, kind: "s3", delta: -20_000_000, app: "a1", created: 1_700_000_000 }],
  }));
  render(<Credits admin={false} />);
  expect(await screen.findByText(/bring your balance above/i)).toBeVisible();
  expect(screen.getByText(/Today’s live S3 estimate: ~1\.5 credits/i)).toBeVisible();
  expect(screen.getByRole("option", { name: "S3 & egress" })).toBeInTheDocument();
  expect(screen.getByText(/~1\.5 est\. today/i)).toBeVisible();
});
