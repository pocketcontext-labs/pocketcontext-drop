import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import Credits from "./Credits";
import { computeRunway, formatApproxCredits, formatCredits, formatSignedCredits } from "./creditRunway";
import { createBillingCheckout, op } from "./dropApi";
import { browserNavigation } from "./routes";

vi.mock("./dropApi", () => ({ op: vi.fn(), createBillingCheckout: vi.fn() }));
afterEach(cleanup);

it("searches, filters, pages, and drills into customer credit accounts for admins", async () => {
  vi.mocked(op).mockImplementation(async (name, input) => {
    const req = (input as { search?: string; offset?: number; status?: string; sort?: string; account?: string } | undefined) ?? {};
    if (name === "billing.accounts") return {
      accounts: [{
        id: "u1",
        email: `${req.search || "user"}-${req.offset || 0}@example.test`,
        balance: req.status === "blocked" ? -500_000_000 : 500_000_000,
        blocked: req.status === "blocked",
        purchases: 1_000_000_000,
      }],
      total: 1420,
      has_more: (req.offset || 0) === 0,
      summary: { total_accounts: 1420, blocked_accounts: 7, overdraft_accounts: 19, disputed_accounts: 2 },
    };
    return {
      account: req.account || "u1",
      state: { balance: 500_000_000, available: 1_000_000_000, overdraft_limit: 500 },
      settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
      entries: [],
      apps: [],
      orders: [],
      has_more: false,
    };
  });
  render(<Credits admin />);
  expect(await screen.findByText("user-0@example.test")).toBeVisible();
  expect(screen.getByText(/Page 1 of 57 · 1–1 of 1,420/i)).toBeVisible();
  expect(op).toHaveBeenCalledWith("billing.accounts", { offset: 0, limit: 25, search: "" });
  expect(vi.mocked(op).mock.calls.filter(([name]) => name === "billing.accounts")).toHaveLength(1);

  // Page forward.
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.accounts", { offset: 25, limit: 25, search: "" }));

  // Search by email / order ID and filter by status + sort.
  fireEvent.change(screen.getByLabelText("Find an account"), { target: { value: "sample@" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.accounts", { offset: 0, limit: 25, search: "sample@" }));
  fireEvent.change(screen.getByLabelText("Status"), { target: { value: "blocked" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.accounts", { offset: 0, limit: 25, search: "sample@", status: "blocked" }));
  fireEvent.change(screen.getByLabelText("Sort by"), { target: { value: "balance_asc" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.accounts", { offset: 0, limit: 25, search: "sample@", status: "blocked", sort: "balance_asc" }));

  // Drill into customer detail and return to list.
  fireEvent.click(screen.getByRole("button", { name: "Inspect" }));
  expect(await screen.findByRole("button", { name: "← All accounts" })).toBeVisible();
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.get", { account: "u1", before: 0, limit: 25, search: "", kind: "" }));
  fireEvent.click(screen.getByRole("button", { name: "← All accounts" }));
  expect(await screen.findByLabelText("Find an account")).toBeVisible();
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
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.get", { account: "", before: 9, limit: 25, search: "", kind: "" }));
  fireEvent.change(screen.getByLabelText("Entry type"), { target: { value: "compute" } });
  fireEvent.change(screen.getByLabelText("Find transactions"), { target: { value: "Atlas" } });
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.get", { account: "", before: 0, limit: 25, search: "Atlas", kind: "compute" }));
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
  expect(await screen.findByText(/−100 credits/)).toBeVisible();
  expect(screen.getByText("400 credits")).toBeVisible();
  expect(screen.getByText(/Down to −500 credits/)).toBeVisible();
  expect(screen.getByText("~10 days left")).toBeVisible();
  expect(screen.getByText(/Not free credit:/i)).toBeVisible();
  expect(screen.getByText(/deducted from your next top-up/i)).toBeVisible();
});

it("formats credits to 2 decimals and computes days left across states", () => {
  expect(formatCredits(499_925_123)).toBe("499.93");
  expect(formatCredits(-33_334)).toBe("−0.03");
  expect(formatCredits(-556)).toBe("−< 0.01");
  expect(formatSignedCredits(500_000_000)).toBe("+500");
  expect(formatApproxCredits(1_500_000)).toBe("~1.5");
  expect(formatApproxCredits(500)).toBe("< 0.01");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500, active_rate: 2 }).label).toBe("~10 days left");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500, daily_cost: 100_000_000 }).label).toBe("~5.0 days left");
  expect(computeRunway({ balance: -500_000_000, available: 0, overdraft_limit: 500, blocked: true }).label).toBe("0 days left");
  expect(computeRunway({ balance: 0, available: 500_000_000, overdraft_limit: 500 }).label).toBe("");
});

it("avoids redundant tilde before sub-0.01 daily cost and live S3 estimates", async () => {
  vi.mocked(op).mockImplementation(async () => ({
    account: "self",
    state: {
      balance: -6_000,
      available: 49_994_000,
      overdraft_limit: 50,
      daily_cost: 500,
      awake_rate: 2,
      active_rate: 2,
      live_s3_today: 400,
      apps_count: 2,
      app_limit: 3,
      unfunded_app_limit: 3,
      funded_app_limit: 10,
    },
    apps: [{ id: "a1", name: "Crew", awake: true, rate: 2, tier_rate: 2, compute: 0, s3: 6_000, live_s3: 400, backup_storage: 0 }],
    settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 50 },
    has_more: false,
    entries: [],
  }));
  render(<Credits admin={false} />);
  expect(await screen.findByText(/At < 0\.01 credits\/day/)).toBeVisible();
  expect(screen.queryByText(/~</)).toBeNull();
  expect(screen.getByText(/Today’s live S3 estimate: < 0\.01 credits/i)).toBeVisible();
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

it("starts Polar checkout, opens Invoices portal, and completes 2-step § 356a BGB withdrawal", async () => {
  const assignSpy = vi.spyOn(browserNavigation, "assign").mockImplementation(() => {});
  vi.mocked(op).mockImplementation(async (name) => {
    if (name === "billing.portal") {
      return { portal_url: "https://sandbox.polar.sh/org/portal?token=polar_cst_ui" };
    }
    if (name === "billing.withdraw") {
      return {
        order_id: "ord_ui_withdraw_1",
        refund_id: "ref_ui_1",
        refunded_cents: 500,
        withdrawn_at: 1_796_456_000,
        confirmation_email_sent: true,
      };
    }
    return {
      account: "self",
      state: {
        balance: 500_000_000,
        available: 1_000_000_000,
        overdraft_limit: 500,
        next_expiry_at: 1_893_456_000,
        next_expiry_microcredits: 500_000_000,
      },
      apps: [],
      settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
      billing: {
        provider: "polar",
        environment: "sandbox",
        packs: [
          { pack: "5eur", amount_cents: 500, credits: 500 },
          { pack: "15eur", amount_cents: 1500, credits: 1500 },
        ],
      },
      orders: [
        {
          order_id: "ord_ui_withdraw_1",
          amount_cents: 500,
          net_amount_cents: 420,
          tax_amount_cents: 80,
          total_amount_cents: 500,
          refunded_cents: 0,
          remaining_microcredits: 500_000_000,
          refundable_cents: 500,
          withdrawable: true,
          withdrawal_deadline: 1_797_664_000,
          expires_at: 1_893_456_000,
          created: 1_796_455_000,
        },
      ],
      has_more: false,
      entries: [
        { id: 12, kind: "refund", delta: -500_000_000, app: "", created: 1_796_455_772 },
        { id: 11, kind: "expiry", delta: -100_000_000, app: "", created: 1_796_455_000 },
      ],
    };
  });
  vi.mocked(createBillingCheckout).mockResolvedValue({
    checkout_id: "chk_ui_1",
    checkout_url: "https://sandbox.polar.sh/checkout/chk_ui_1",
    pack: "15eur",
    amount_cents: 1500,
    currency: "eur",
    environment: "sandbox",
  });

  render(<Credits admin={false} />);
  expect(await screen.findByText(/Polar Sandbox checkout/i)).toBeVisible();
  expect(screen.getByText(/500 credits valid through/i)).toBeVisible();
  expect(screen.getByRole("option", { name: "Refund" })).toBeInTheDocument();
  expect(screen.getByRole("option", { name: "Expired credits" })).toBeInTheDocument();

  // Step 1 -> Step 2 statutory withdrawal flow (§ 356a BGB).
  fireEvent.click(screen.getByRole("button", { name: "Withdraw from contract" }));
  expect(await screen.findByText(/Confirm contract withdrawal \(§ 356a BGB\)/i)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Confirm withdrawal" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.withdraw", { order_id: "ord_ui_withdraw_1", confirm: true }));
  expect(await screen.findByText(/Withdrawal confirmed \(§ 356a BGB\)/i)).toBeVisible();

  // Invoices & receipts opens Polar Customer Portal.
  fireEvent.click(screen.getByRole("button", { name: "Invoices & receipts" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.portal", {}));
  await waitFor(() => expect(assignSpy).toHaveBeenCalledWith("https://sandbox.polar.sh/org/portal?token=polar_cst_ui"));
  assignSpy.mockRestore();
});

it("starts Polar checkout when clicking a Buy credits pack button", async () => {
  const assignSpy = vi.spyOn(browserNavigation, "assign").mockImplementation(() => {});
  vi.mocked(op).mockImplementation(async () => ({
    account: "self",
    state: { balance: 0, available: 500_000_000, overdraft_limit: 500 },
    apps: [],
    settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 500 },
    billing: {
      provider: "polar",
      environment: "sandbox",
      packs: [
        { pack: "5eur", amount_cents: 500, credits: 500 },
        { pack: "15eur", amount_cents: 1500, credits: 1500 },
      ],
    },
    orders: [],
    has_more: false,
    entries: [],
  }));
  vi.mocked(createBillingCheckout).mockResolvedValue({
    checkout_id: "chk_ui_1",
    checkout_url: "https://sandbox.polar.sh/checkout/chk_ui_1",
    pack: "15eur",
    amount_cents: 1500,
    currency: "eur",
    environment: "sandbox",
  });

  render(<Credits admin={false} />);
  fireEvent.click(await screen.findByRole("button", { name: /Buy 1500 credits/i }));
  await waitFor(() => expect(createBillingCheckout).toHaveBeenCalledWith("15eur"));
  await waitFor(() => expect(assignSpy).toHaveBeenCalledWith("https://sandbox.polar.sh/checkout/chk_ui_1"));
  assignSpy.mockRestore();
});

it("lets an admin customize the negative credit allowance and custom domain daily price for all accounts", async () => {
  let currentOverdraft = 50;
  let currentDomainDaily = 4_000_000;
  vi.mocked(op).mockImplementation(async (name, input) => {
    if (name === "billing.accounts") {
      return {
        accounts: [],
        total: 0,
        has_more: false,
        summary: { total_accounts: 2, blocked_accounts: 0, overdraft_accounts: 0, disputed_accounts: 0 },
        settings: {
          pack: 500,
          cap: 10000,
          starting: 0,
          overdraft_limit: currentOverdraft,
          euro_micros_per_credit: 10000,
          custom_domain_daily_microcredits: currentDomainDaily,
        },
      };
    }
    if (name === "billing.configure") {
      const cfg = input as { overdraft_limit?: number; custom_domain_daily_microcredits?: number };
      if (cfg.overdraft_limit !== undefined) currentOverdraft = cfg.overdraft_limit;
      if (cfg.custom_domain_daily_microcredits !== undefined) currentDomainDaily = cfg.custom_domain_daily_microcredits;
      return {
        pack: 500,
        cap: 10000,
        starting: 0,
        overdraft_limit: currentOverdraft,
        euro_micros_per_credit: 10000,
        custom_domain_daily_microcredits: currentDomainDaily,
      };
    }
    throw new Error("unexpected op " + name);
  });

  render(<Credits admin={true} />);
  const field = await screen.findByLabelText("Overdraft limit (credits)");
  expect(field).toHaveValue(50);
  expect(screen.getByText(/currently −50 credits\)/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Save allowance" })).toBeDisabled();

  fireEvent.change(field, { target: { value: "100" } });
  fireEvent.click(screen.getByRole("button", { name: "Save allowance" }));

  await waitFor(() =>
    expect(op).toHaveBeenCalledWith(
      "billing.configure",
      expect.objectContaining({ overdraft_limit: 100, pack: 500, cap: 10000 }),
    ),
  );
  expect(await screen.findByText(/Saved: customer accounts can now use up to −100 credits\./i)).toBeVisible();

  const domainField = screen.getByLabelText("Daily price (credits/day)");
  expect(domainField).toHaveValue(4);
  fireEvent.change(domainField, { target: { value: "6" } });
  fireEvent.click(screen.getByRole("button", { name: "Save domain price" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("billing.configure", {
      custom_domain_daily_microcredits: 6_000_000,
    }),
  );
  expect(await screen.findByText(/Saved: new custom domains will cost 6 credits\/day/i)).toBeVisible();
});

it("lets an admin configure default app limits and per-account personal app limits", async () => {
  let defaultUnfunded = 2;
  let defaultFunded = 10;
  let personalUnfunded = 2;
  let personalFunded = 10;
  vi.mocked(op).mockImplementation(async (name, input) => {
    if (name === "billing.accounts") {
      return {
        accounts: [{
          id: "u1",
          email: "alice@example.test",
          balance: 0,
          purchases: 0,
          apps_count: 2,
          unfunded_app_limit: personalUnfunded,
          funded_app_limit: personalFunded,
        }],
        total: 1,
        has_more: false,
        summary: { total_accounts: 1, blocked_accounts: 0, overdraft_accounts: 0, disputed_accounts: 0 },
        settings: {
          pack: 500,
          cap: 10000,
          starting: 0,
          overdraft_limit: 50,
          euro_micros_per_credit: 10000,
          default_unfunded_app_limit: defaultUnfunded,
          default_funded_app_limit: defaultFunded,
        },
      };
    }
    if (name === "billing.configure") {
      const cfg = input as { default_unfunded_app_limit?: number; default_funded_app_limit?: number };
      if (cfg.default_unfunded_app_limit !== undefined) defaultUnfunded = cfg.default_unfunded_app_limit;
      if (cfg.default_funded_app_limit !== undefined) defaultFunded = cfg.default_funded_app_limit;
      return {
        pack: 500,
        cap: 10000,
        starting: 0,
        overdraft_limit: 50,
        euro_micros_per_credit: 10000,
        default_unfunded_app_limit: defaultUnfunded,
        default_funded_app_limit: defaultFunded,
      };
    }
    if (name === "billing.get") {
      return {
        account: "u1",
        state: {
          balance: 0,
          available: 50_000_000,
          overdraft_limit: 50,
          apps_count: 2,
          app_limit: personalUnfunded,
          unfunded_app_limit: personalUnfunded,
          funded_app_limit: personalFunded,
        },
        settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 50 },
        entries: [],
        apps: [],
        orders: [],
        has_more: false,
      };
    }
    if (name === "user.set") {
      const req = input as { unfunded_app_limit: number; funded_app_limit: number };
      personalUnfunded = req.unfunded_app_limit;
      personalFunded = req.funded_app_limit;
      return { user: { id: "u1", unfunded_app_limit: personalUnfunded, funded_app_limit: personalFunded } };
    }
    throw new Error("unexpected op " + name);
  });

  render(<Credits admin={true} />);
  const defaultUnfundedField = await screen.findByLabelText("Default max apps (no credits)");
  const defaultFundedField = screen.getByLabelText("Default max apps (with credits)");
  expect(defaultUnfundedField).toHaveValue(2);
  expect(defaultFundedField).toHaveValue(10);

  fireEvent.change(defaultUnfundedField, { target: { value: "3" } });
  fireEvent.change(defaultFundedField, { target: { value: "15" } });
  fireEvent.click(screen.getByRole("button", { name: "Save defaults" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("billing.configure", {
      default_unfunded_app_limit: 3,
      default_funded_app_limit: 15,
    }),
  );
  expect(await screen.findByText(/new accounts will start with up to 3 apps without credits and up to 15 apps with credits/i)).toBeVisible();

  // Inspect alice and raise her personal app limits.
  fireEvent.click(screen.getByRole("button", { name: "Inspect" }));
  const personalUnfundedField = await screen.findByLabelText("Max apps without credits");
  const personalFundedField = screen.getByLabelText("Max apps with credits");
  expect(personalUnfundedField).toHaveValue(2);
  expect(personalFundedField).toHaveValue(10);

  fireEvent.change(personalUnfundedField, { target: { value: "5" } });
  fireEvent.change(personalFundedField, { target: { value: "20" } });
  fireEvent.click(screen.getByRole("button", { name: "Save limits" }));
  await waitFor(() =>
    expect(op).toHaveBeenCalledWith("user.set", {
      user: "u1",
      unfunded_app_limit: 5,
      funded_app_limit: 20,
    }),
  );
  expect(await screen.findByText(/Saved personal app limits: up to 5 without credits, up to 20 with credits/i)).toBeVisible();
});

it("renders metered Usage view without balance, checkout, chargeback, or euro prices", async () => {
  vi.mocked(op).mockResolvedValue({
    account: "self",
    billing_mode: "metered",
    state: {
      balance: -120_000_000,
      available: 0,
      overdraft_limit: 0,
      daily_cost: 4_000_000,
      awake_rate: 1,
      active_rate: 1,
      usage_today: 2_500_000,
      usage_30d: 120_000_000,
      usage_total: 120_000_000,
      apps_count: 1,
      app_limit: 20,
      unfunded_app_limit: 20,
      funded_app_limit: 20,
    },
    settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 50 },
    entries: [
      { id: 10, kind: "compute", delta: -2_500_000, app: "app-1", created: 1_800_000_000 },
    ],
    apps: [
      { id: "app-1", name: "Team Crew", awake: true, rate: 1, tier_rate: 1, compute: 100_000_000, s3: 20_000_000, backup_storage: 0 },
    ],
    has_more: false,
  });

  render(
    <Credits
      admin={false}
      billingMode="metered"
      enterpriseDemo={{ enabled: true, can_switch_role: true, domains: ["zalando.de"], org_name: "Zalando" }}
    />,
  );
  expect(await screen.findByText("Credits used (last 30 days)")).toBeVisible();
  expect(screen.getByRole("heading", { name: "Usage" })).toBeVisible();
  expect(screen.getAllByText("120 credits").length).toBeGreaterThanOrEqual(1);
  expect(screen.getByText("1 credit/h awake")).toBeVisible();
  expect(screen.getByText("1 of 20")).toBeVisible();
  expect(screen.getByText("Usage by app")).toBeVisible();
  expect(screen.getByText("Metering activity")).toBeVisible();
  expect(screen.queryByText(/Current balance/i)).toBeNull();
  expect(screen.queryByText(/Negative balance/i)).toBeNull();
  expect(screen.queryByText(/chargeback/i)).toBeNull();
  expect(screen.queryByText(/Buy 500 credits/i)).toBeNull();
  expect(screen.queryByText(/€/)).toBeNull();
});

it("renders metered Fleet usage overview for admins without overdraft or adjustment controls", async () => {
  vi.mocked(op).mockResolvedValue({
    billing_mode: "metered",
    accounts: [
      {
        id: "u1",
        email: "alice@zalando.de",
        balance: -42_000_000,
        purchases: 0,
        apps_count: 2,
        unfunded_app_limit: 20,
        funded_app_limit: 20,
        usage_today: 5_000_000,
        usage_30d: 42_000_000,
        usage_total: 42_000_000,
      },
    ],
    total: 1,
    has_more: false,
    summary: {
      total_accounts: 1,
      blocked_accounts: 0,
      overdraft_accounts: 0,
      disputed_accounts: 0,
      total_apps: 2,
      usage_today: 5_000_000,
      usage_30d: 42_000_000,
      usage_total: 42_000_000,
      compute_30d: 35_000_000,
      s3_30d: 7_000_000,
      backup_30d: 0,
      custom_domain_30d: 0,
    },
    settings: { pack: 500, euro_micros_per_credit: 10000, overdraft_limit: 50 },
  });

  render(<Credits admin={true} billingMode="metered" />);
  expect(await screen.findByText("Usage (last 30 days)")).toBeVisible();
  expect(screen.getByRole("heading", { name: "Fleet usage" })).toBeVisible();
  expect(screen.getAllByText("42 credits").length).toBeGreaterThanOrEqual(1);
  expect(screen.getByText("alice@zalando.de")).toBeVisible();
  expect(screen.queryByText(/In overdraft/i)).toBeNull();
  expect(screen.queryByText(/Disputed refunds/i)).toBeNull();
  expect(screen.queryByText(/Negative credit allowance/i)).toBeNull();
});

it("lets an admin view and update the maximum credit balance cap", async () => {
  let currentCap = 10000;
  vi.mocked(op).mockImplementation(async (name, input) => {
    if (name === "billing.accounts") {
      return {
        accounts: [],
        total: 0,
        has_more: false,
        summary: { total_accounts: 1, blocked_accounts: 0, overdraft_accounts: 0, disputed_accounts: 0 },
        settings: {
          pack: 500,
          cap: currentCap,
          starting: 0,
          overdraft_limit: 50,
          euro_micros_per_credit: 10000,
        },
      };
    }
    if (name === "billing.configure") {
      const cfg = input as { cap?: number };
      if (cfg.cap !== undefined) currentCap = cfg.cap;
      return {
        pack: 500,
        cap: currentCap,
        starting: 0,
        overdraft_limit: 50,
        euro_micros_per_credit: 10000,
      };
    }
    throw new Error("unexpected op " + name);
  });

  render(<Credits admin={true} />);
  const capField = await screen.findByLabelText("Balance cap (credits)");
  expect(capField).toHaveValue(10000);
  expect(screen.getByText(/currently 10,000 credits\)/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Save cap" })).toBeDisabled();

  fireEvent.change(capField, { target: { value: "25000" } });
  fireEvent.click(screen.getByRole("button", { name: "Save cap" }));
  await waitFor(() => expect(op).toHaveBeenCalledWith("billing.configure", { cap: 25000 }));
  expect(await screen.findByText(/Saved: customer accounts can now hold up to 25,000 credits\./i)).toBeVisible();
});

it("disables packs that exceed the balance cap and shows an inline explanation", async () => {
  vi.mocked(op).mockResolvedValue({
    account: "self",
    state: { balance: 10_000_000_000, available: 10_050_000_000, overdraft_limit: 50 },
    apps: [],
    settings: { pack: 500, cap: 10000, euro_micros_per_credit: 10000, overdraft_limit: 50 },
    billing: {
      provider: "polar",
      environment: "production",
      packs: [{ pack: "5eur", amount_cents: 500, credits: 500 }],
    },
    orders: [],
    has_more: false,
    entries: [],
  });

  render(<Credits admin={false} />);
  const buyButton = await screen.findByRole("button", { name: /Buy 500 credits/i });
  expect(buyButton).toBeDisabled();
  expect(screen.getByText(/^Up to 10,000 credits$/)).toBeVisible();
  expect(screen.getByText(/Balance cap reached \(10,000 credits max\)\./i)).toBeVisible();
});

it("displays Polar checkout errors visibly inline near the Buy credits button", async () => {
  vi.mocked(op).mockResolvedValue({
    account: "self",
    state: { balance: 9_000_000_000, available: 9_050_000_000, overdraft_limit: 50 },
    apps: [],
    settings: { pack: 500, cap: 10000, euro_micros_per_credit: 10000, overdraft_limit: 50 },
    billing: {
      provider: "polar",
      environment: "production",
      packs: [{ pack: "5eur", amount_cents: 500, credits: 500 }],
    },
    orders: [],
    has_more: false,
    entries: [],
  });
  vi.mocked(createBillingCheckout).mockRejectedValue(
    new Error("This pack would exceed the balance cap of 10000 credits."),
  );

  render(<Credits admin={false} />);
  const buyButton = await screen.findByRole("button", { name: /Buy 500 credits/i });
  expect(buyButton).toBeEnabled();
  fireEvent.click(buyButton);
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("This pack would exceed the balance cap of 10000 credits.");
  expect(alert).toHaveClass("credit-note-alert");
});
