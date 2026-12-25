import CopyButton from "./CopyButton";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  computeRunway,
  formatApproxCredits,
  formatCredits,
  formatCreditsExact,
  formatDaysLeft,
  formatEuro,
  formatSignedCredits,
} from "./creditRunway";
import type { PublishedLegal } from "./api";
import { createBillingCheckout, op, type BillingMode, type EnterpriseDemoInfo } from "./dropApi";
import { message } from "./errors";
import { browserNavigation, supportNewHash } from "./routes";

interface Account {
  id: string;
  email: string;
  balance: number;
  blocked?: boolean;
  overdraft?: boolean;
  disputed?: number;
  purchases: number;
  s3_30d?: number;
  usage_today?: number;
  usage_30d?: number;
  usage_total?: number;
  apps_count?: number;
  unfunded_app_limit?: number;
  funded_app_limit?: number;
}
interface FleetSummary {
  total_accounts: number;
  blocked_accounts: number;
  overdraft_accounts: number;
  disputed_accounts: number;
  total_apps?: number;
  usage_today?: number;
  usage_30d?: number;
  usage_total?: number;
  compute_30d?: number;
  s3_30d?: number;
  backup_30d?: number;
  custom_domain_30d?: number;
}
interface AdminCreditSettings {
  pack: number;
  cap: number;
  starting: number;
  overdraft_limit: number;
  euro_micros_per_credit: number;
  default_unfunded_app_limit?: number;
  default_funded_app_limit?: number;
  compute_microcredits_per_unit_hour?: number;
  s3_class_a_microcredits_per_1k?: number;
  s3_class_b_microcredits_per_1k?: number;
  s3_egress_microcredits_per_gib?: number;
  s3_storage_microcredits_per_gib_month?: number;
  backup_microcredits_per_gib_month?: number;
  custom_domain_daily_microcredits?: number;
}
interface AccountsPage {
  accounts: Account[];
  total?: number;
  has_more: boolean;
  summary?: FleetSummary;
  settings?: AdminCreditSettings;
  billing_mode?: BillingMode;
  offset: number;
  query: string;
  sort: string;
  status: string;
}
interface BillingPack { pack: string; amount_cents: number; credits: number }
interface BillingOrder {
  order_id: string;
  amount_cents: number;
  net_amount_cents: number;
  tax_amount_cents: number;
  total_amount_cents: number;
  refunded_cents: number;
  remaining_microcredits: number;
  refundable_cents: number;
  withdrawable: boolean;
  withdrawal_deadline: number;
  withdrawal_status?: string;
  withdrawal_requested_at?: number;
  expires_at: number;
  created: number;
}
interface WithdrawalReceipt {
  order_id: string;
  refund_id: string;
  refunded_cents: number;
  withdrawn_at: number;
  confirmation_email_sent: boolean;
}
interface Ledger {
  account: string;
  billing_mode?: BillingMode;
  state: {
    balance: number;
    available?: number;
    overdraft_limit?: number;
    daily_cost?: number;
    awake_rate?: number;
    active_rate?: number;
    usage_today?: number;
    usage_30d?: number;
    usage_total?: number;
    live_s3_today?: number;
    live_s3_updated?: number;
    next_expiry_at?: number;
    next_expiry_microcredits?: number;
    blocked?: boolean;
    paid?: boolean;
    apps_count?: number;
    app_limit?: number;
    unfunded_app_limit?: number;
    funded_app_limit?: number;
  };
  settings: {
    pack: number;
    cap?: number;
    euro_micros_per_credit: number;
    overdraft_limit?: number;
    custom_domain_daily_microcredits?: number;
  };
  billing?: { provider: string; environment: string; packs: BillingPack[] };
  orders?: BillingOrder[];
  orders_total?: number;
  orders_has_more?: boolean;
  has_more: boolean;
  entries: { id: number; kind: string; delta: number; app: string; created: number }[];
  apps: { id: string; name: string; developer_private?: boolean; admin_suspended?: boolean; awake?: boolean; rate: number; tier_rate?: number; compute: number; s3: number; live_s3?: number; backup_storage?: number; custom_domain?: number }[];
}
const entryLabel = (kind: string) => ({
  compute: "App runtime",
  s3: "S3 & egress",
  backup_storage: "Backup storage",
  custom_domain: "Custom domain",
  purchase: "Purchase",
  refund: "Refund",
  expiry: "Expired credits",
  adjustment: "Adjustment",
}[kind] ?? kind);

const formatEntryTime = (unix: number) =>
  new Date(unix * 1000).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });

const formatValidThroughDate = (expiresUnix: number) =>
  new Date(Math.max(0, expiresUnix - 1) * 1000).toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    timeZone: "UTC",
  });

const euroCentsFormat = new Intl.NumberFormat(undefined, { style: "currency", currency: "EUR" });
const formatCents = (cents: number) => euroCentsFormat.format(cents / 100);

function orderStatusLabel(o: BillingOrder): string {
  switch (o.withdrawal_status) {
    case "refunded": return "Refunded";
    case "partially_refunded": return "Partially refunded";
    case "requested": return "Withdrawal submitted";
    default:
      if (o.remaining_microcredits <= 0) return "Fully used";
      return "Paid";
  }
}

function hashParam(hash: string, name: string): string {
  const idx = hash.indexOf("?");
  if (idx < 0) return "";
  return (new URLSearchParams(hash.slice(idx + 1)).get(name) || "").trim();
}

function accountStatusBadge(a: Account): { label: string; cls: string } {
  if (a.blocked) return { label: "Blocked", cls: "blocked" };
  if ((a.disputed ?? 0) > 0) return { label: `Disputed (${a.disputed})`, cls: "warn" };
  if (a.overdraft || a.balance < 0) return { label: "Overdraft", cls: "warn" };
  return { label: "Active", cls: "active" };
}

export default function Credits({
  admin,
  onPurchase,
  legal,
  enterpriseDemo,
  billingMode,
}: {
  admin: boolean;
  onPurchase?: () => void;
  legal?: PublishedLegal;
  enterpriseDemo?: EnterpriseDemoInfo;
  billingMode?: BillingMode;
}) {
  const demoMode = Boolean(enterpriseDemo?.enabled);
  const demoAdmin = Boolean(enterpriseDemo?.demo_admin);
  const [page, setPage] = useState<AccountsPage | null>(null);
  const [selected, setSelected] = useState<Account | null>(() => {
    if (!admin) return null;
    const preselected = hashParam(window.location.hash, "account");
    return preselected ? { id: preselected, email: preselected, balance: 0, purchases: 0 } : null;
  });
  const account = selected?.id ?? "";
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [sort, setSort] = useState(() => (billingMode === "metered" ? "usage_30d_desc" : "email"));
  const [offset, setOffset] = useState(0);
  const currentPage =
    page?.offset === offset && page.query === query && page.sort === sort && page.status === statusFilter
      ? page
      : null;
  const accounts = currentPage?.accounts ?? [];
  const fleet = page?.summary;
  const adminSettings = page?.settings;
  const [overdraftInput, setOverdraftInput] = useState("");
  const [overdraftBusy, setOverdraftBusy] = useState(false);
  const [overdraftNotice, setOverdraftNotice] = useState("");
  const overdraftLoaded = useRef(false);
  const [capInput, setCapInput] = useState("");
  const [capBusy, setCapBusy] = useState(false);
  const [capNotice, setCapNotice] = useState("");
  const capLoaded = useRef(false);
  const [domainDailyInput, setDomainDailyInput] = useState("");
  const [domainDailyBusy, setDomainDailyBusy] = useState(false);
  const [domainDailyNotice, setDomainDailyNotice] = useState("");
  const domainDailyLoaded = useRef(false);
  const [defaultUnfundedInput, setDefaultUnfundedInput] = useState("");
  const [defaultFundedInput, setDefaultFundedInput] = useState("");
  const [defaultsBusy, setDefaultsBusy] = useState(false);
  const [defaultsNotice, setDefaultsNotice] = useState("");
  const defaultsLoaded = useRef(false);
  const [accountUnfundedInput, setAccountUnfundedInput] = useState("");
  const [accountFundedInput, setAccountFundedInput] = useState("");
  const [accountLimitsBusy, setAccountLimitsBusy] = useState(false);
  const [accountLimitsNotice, setAccountLimitsNotice] = useState("");
  const accountLimitsLoadedFor = useRef("");
  const [data, setData] = useState<Ledger | null>(null);
  const [cursors, setCursors] = useState<number[]>([0]);
  const [ordersOffset, setOrdersOffset] = useState(0);
  const before = cursors[cursors.length - 1];
  const [historyQuery, setHistoryQuery] = useState("");
  const [kind, setKind] = useState("");
  const [historyLoading, setHistoryLoading] = useState(true);
  const [error, setError] = useState("");
  const [checkoutError, setCheckoutError] = useState("");
  const [checkoutNotice, setCheckoutNotice] = useState("");
  const [withdrawalOrder, setWithdrawalOrder] = useState<BillingOrder | null>(null);
  const [withdrawalReceipt, setWithdrawalReceipt] = useState<WithdrawalReceipt | null>(null);
  const [portalBusy, setPortalBusy] = useState(false);
  const [delta, setDelta] = useState("");
  const [busy, setBusy] = useState(false);
  const [reconcileBusy, setReconcileBusy] = useState(false);
  const [reconcileNotice, setReconcileNotice] = useState("");
  const [buyingPack, setBuyingPack] = useState("");
  const [version, setVersion] = useState(0);
  const pending = useRef<{ intent: string; key: string } | null>(null);
  const refresh = useCallback(() => setVersion(v => v + 1), []);
  const pageSize = 25;
  const ordersPageSize = 10;
  useEffect(() => {
    if (admin) return;
    const checkoutId = hashParam(window.location.hash, "checkout_id");
    if (!checkoutId) return;
    setCheckoutNotice("Payment received — updating your credit balance…");
    const t1 = window.setTimeout(() => {
      window.dispatchEvent(new Event("drop-credits-changed"));
      refresh();
      onPurchase?.();
    }, 1500);
    const t2 = window.setTimeout(() => {
      window.dispatchEvent(new Event("drop-credits-changed"));
      refresh();
      onPurchase?.();
      setCheckoutNotice("");
    }, 5000);
    return () => { window.clearTimeout(t1); window.clearTimeout(t2); };
  }, [admin, onPurchase, refresh]);
  useEffect(() => {
    if (!admin) return;
    let active = true;
    const timer = window.setTimeout(() => {
      const req: Record<string, unknown> = { search: query, offset, limit: pageSize };
      if (sort !== "email") req.sort = sort;
      if (statusFilter) req.status = statusFilter;
      void op<{ accounts: Account[]; total?: number; has_more: boolean; summary?: FleetSummary; settings?: AdminCreditSettings }>("billing.accounts", req)
        .then(result => {
          if (active) {
            setPage({ ...result, query, sort, status: statusFilter, offset });
            if (result.settings && !overdraftLoaded.current) {
              overdraftLoaded.current = true;
              setOverdraftInput(String(result.settings.overdraft_limit));
            }
            if (result.settings && !capLoaded.current && result.settings.cap !== undefined) {
              capLoaded.current = true;
              setCapInput(String(result.settings.cap));
            }
            if (
              result.settings &&
              !domainDailyLoaded.current &&
              result.settings.custom_domain_daily_microcredits !== undefined
            ) {
              domainDailyLoaded.current = true;
              setDomainDailyInput(String(result.settings.custom_domain_daily_microcredits / 1_000_000));
            }
            if (
              result.settings &&
              !defaultsLoaded.current &&
              result.settings.default_unfunded_app_limit !== undefined &&
              result.settings.default_funded_app_limit !== undefined
            ) {
              defaultsLoaded.current = true;
              setDefaultUnfundedInput(String(result.settings.default_unfunded_app_limit));
              setDefaultFundedInput(String(result.settings.default_funded_app_limit));
            }
            setSelected(prev => {
              if (!prev) return null;
              const match = result.accounts.find(a => a.id === prev.id);
              return match ? match : prev;
            });
          }
        })
        .catch(e => {
          if (active) {
            setPage({ accounts: [], total: 0, has_more: false, query, sort, status: statusFilter, offset });
            setError(message(e));
          }
        });
    }, 180);
    return () => { active = false; window.clearTimeout(timer); };
  }, [admin, query, sort, statusFilter, offset, version]);
  useEffect(() => {
    let active = true;
    if (admin && !account) return;
    async function load() {
      const ordersReq = ordersOffset > 0 ? { orders_limit: ordersPageSize, orders_offset: ordersOffset } : {};
      const result = await op<Ledger>("billing.get", { account, before, limit: pageSize, search: historyQuery, kind, ...ordersReq });
      if (active) {
        setData(result);
        setHistoryLoading(false);
        if (
          admin &&
          result.account &&
          accountLimitsLoadedFor.current !== result.account &&
          result.state.unfunded_app_limit !== undefined &&
          result.state.funded_app_limit !== undefined
        ) {
          accountLimitsLoadedFor.current = result.account;
          setAccountUnfundedInput(String(result.state.unfunded_app_limit));
          setAccountFundedInput(String(result.state.funded_app_limit));
          setAccountLimitsNotice("");
        }
      }
    }
    const loadTimer = window.setTimeout(() => void load().catch(e => { if (active) { setHistoryLoading(false); setError(message(e)); } }), 150);
    const timer = window.setInterval(() => { if (!document.hidden) refresh(); }, 30_000);
    return () => { active = false; window.clearTimeout(loadTimer); window.clearInterval(timer); };
  }, [admin, account, before, historyQuery, kind, ordersOffset, refresh, version]);

  async function submit() {
    if (!data || busy) return;
    const amount = Math.round(Number(delta) * 1_000_000);
    const intent = admin ? `adjust:${data.account}:${amount}` : "buy";
    if (pending.current?.intent !== intent) pending.current = { intent, key: crypto.randomUUID() };
    setBusy(true);
    setError("");
    if (!admin) setCheckoutError("");
    try {
      if (admin) await op("billing.adjust", { account: data.account, microcredits: amount }, pending.current.key);
      else await op("billing.buy", {}, pending.current.key);
      window.dispatchEvent(new Event("drop-credits-changed"));
      pending.current = null; setDelta(""); setCursors([0]); refresh();
      if (!admin) onPurchase?.();
    } catch (e) {
      const msg = message(e);
      if (admin) setError(msg);
      else setCheckoutError(msg);
    }
    finally { setBusy(false); }
  }

  async function startPolarCheckout(pack: string) {
    if (!data || busy) return;
    setBusy(true);
    setBuyingPack(pack);
    setError("");
    setCheckoutError("");
    try {
      const checkout = await createBillingCheckout(pack);
      browserNavigation.assign(checkout.checkout_url);
    } catch (e) {
      setCheckoutError(message(e));
      setBusy(false);
      setBuyingPack("");
    }
  }

  async function openBillingPortal() {
    if (portalBusy || busy) return;
    setPortalBusy(true);
    setError("");
    try {
      const res = await op<{ portal_url: string }>("billing.portal", {});
      browserNavigation.assign(res.portal_url);
    } catch (e) {
      setError(message(e));
      setPortalBusy(false);
    }
  }

  async function confirmWithdrawal() {
    if (!withdrawalOrder || busy) return;
    setBusy(true);
    setError("");
    try {
      const receipt = await op<WithdrawalReceipt>("billing.withdraw", {
        order_id: withdrawalOrder.order_id,
        confirm: true,
      });
      setWithdrawalReceipt(receipt);
      setWithdrawalOrder(null);
      window.dispatchEvent(new Event("drop-credits-changed"));
      refresh();
      window.setTimeout(() => {
        window.dispatchEvent(new Event("drop-credits-changed"));
        refresh();
      }, 2000);
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  }

  const euroMicros = data?.settings.euro_micros_per_credit ?? 0;
  const euro = (micro: number) => formatEuro(micro, euroMicros);
  const overdraftLimit = data?.state.overdraft_limit ?? data?.settings.overdraft_limit ?? 0;
  const awakeRate = data?.state.awake_rate ?? data?.apps.reduce((total, a) => total + a.rate, 0) ?? 0;
  const activeRate = data?.state.active_rate ?? data?.apps.reduce((total, a) => total + (a.tier_rate ?? a.rate), 0) ?? 0;
  const runway = data ? computeRunway({
    ...data.state,
    overdraft_limit: overdraftLimit,
    awake_rate: awakeRate,
    active_rate: activeRate,
    euro_micros_per_credit: euroMicros,
  }) : null;
  const liveS3Today = data?.state.live_s3_today ?? 0;
  const continuousAwakeDays = runway && awakeRate > 0 && runway.availableMicrocredits > 0
    ? runway.availableMicrocredits / (awakeRate * 24 * 1_000_000)
    : null;
  const appNames = new Map((data?.apps ?? []).map(a => [a.id, a.name]));

  function inspectAccount(a: Account) {
    setData(null);
    accountLimitsLoadedFor.current = "";
    setAccountLimitsNotice("");
    setCursors([0]);
    setOrdersOffset(0);
    setHistoryQuery("");
    setKind("");
    setHistoryLoading(true);
    setDelta("");
    setError("");
    setCheckoutError("");
    setSelected(a);
  }

  function applyStatusFilter(next: string) {
    setStatusFilter(prev => (prev === next ? "" : next));
    setOffset(0);
  }

  async function syncPolarOrders() {
    if (!admin || reconcileBusy) return;
    setReconcileBusy(true);
    setError("");
    setReconcileNotice("");
    try {
      const res = await op<{
        environment: string;
        scanned: number;
        credited: number;
        refunded: number;
        duplicates: number;
        skipped: number;
        errors: number;
      }>("billing.reconcile_polar", { limit: 50 });
      if (res.credited > 0 || res.refunded > 0) {
        const parts: string[] = [];
        if (res.credited > 0) parts.push(`${res.credited} paid ${res.credited === 1 ? "order" : "orders"}`);
        if (res.refunded > 0) parts.push(`${res.refunded} ${res.refunded === 1 ? "refund" : "refunds"}`);
        setReconcileNotice(`Polar sync (${res.environment}): recovered ${parts.join(" and ")} (${res.scanned} scanned).`);
        refresh();
      } else {
        setReconcileNotice(`Polar sync (${res.environment}): all ${res.scanned} recent orders are already up to date.`);
      }
    } catch (err) {
      setError(message(err));
    } finally {
      setReconcileBusy(false);
    }
  }

  async function saveOverdraftAllowance(e: React.FormEvent) {
    e.preventDefault();
    if (!adminSettings || overdraftBusy) return;
    const trimmed = overdraftInput.trim();
    if (!/^\d+$/.test(trimmed)) {
      setError("Enter a whole number of credits (0 to 1,000,000).");
      return;
    }
    const nextLimit = Number(trimmed);
    if (!Number.isSafeInteger(nextLimit) || nextLimit < 0 || nextLimit > 1_000_000) {
      setError("Enter a whole number of credits (0 to 1,000,000).");
      return;
    }
    setOverdraftBusy(true);
    setError("");
    setOverdraftNotice("");
    try {
      const updated = await op<AdminCreditSettings>("billing.configure", {
        ...adminSettings,
        overdraft_limit: nextLimit,
      });
      setOverdraftInput(String(updated.overdraft_limit));
      setOverdraftNotice(
        `Saved: customer accounts can now use up to −${updated.overdraft_limit.toLocaleString()} credits.`,
      );
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setOverdraftBusy(false);
    }
  }

  async function saveCreditCap(e: React.FormEvent) {
    e.preventDefault();
    if (!adminSettings || capBusy) return;
    const minCap = Math.max(1, adminSettings.pack || 1, adminSettings.starting || 0);
    const trimmed = capInput.trim();
    if (!/^\d+$/.test(trimmed)) {
      setError(`Enter a whole number of credits (${minCap.toLocaleString()} to 1,000,000).`);
      return;
    }
    const nextCap = Number(trimmed);
    if (!Number.isSafeInteger(nextCap) || nextCap < minCap || nextCap > 1_000_000) {
      setError(`Enter a balance cap between ${minCap.toLocaleString()} and 1,000,000 credits.`);
      return;
    }
    setCapBusy(true);
    setError("");
    setCapNotice("");
    try {
      const updated = await op<AdminCreditSettings>("billing.configure", {
        cap: nextCap,
      });
      setCapInput(String(updated.cap));
      setCapNotice(
        `Saved: customer accounts can now hold up to ${updated.cap.toLocaleString()} credits.`,
      );
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setCapBusy(false);
    }
  }

  async function saveCustomDomainDailyPrice(e: React.FormEvent) {
    e.preventDefault();
    if (!adminSettings || domainDailyBusy) return;
    const raw = domainDailyInput.trim();
    const parsed = raw !== "" ? Number(raw) : NaN;
    if (!Number.isFinite(parsed) || parsed < 0 || parsed > 10_000) {
      setError("Enter a daily custom domain price between 0 and 10,000 credits.");
      return;
    }
    const nextMicros = Math.round(parsed * 1_000_000);
    setDomainDailyBusy(true);
    setError("");
    setDomainDailyNotice("");
    try {
      const updated = await op<AdminCreditSettings>("billing.configure", {
        custom_domain_daily_microcredits: nextMicros,
      });
      const savedMicros = updated.custom_domain_daily_microcredits ?? nextMicros;
      setDomainDailyInput(String(savedMicros / 1_000_000));
      setDomainDailyNotice(
        `Saved: new custom domains will cost ${formatCredits(savedMicros)} credits/day (prepaid daily).`,
      );
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setDomainDailyBusy(false);
    }
  }

  async function saveDefaultAppLimits(e: React.FormEvent) {
    e.preventDefault();
    if (!adminSettings || defaultsBusy) return;
    const unfundedRaw = defaultUnfundedInput.trim();
    const fundedRaw = defaultFundedInput.trim();
    if (!/^\d+$/.test(unfundedRaw) || !/^\d+$/.test(fundedRaw)) {
      setError("Enter whole numbers for default app limits.");
      return;
    }
    const nextUnfunded = Number(unfundedRaw);
    const nextFunded = Number(fundedRaw);
    if (nextUnfunded < 0 || nextUnfunded > 10_000 || nextFunded < 1 || nextFunded > 10_000) {
      setError("Choose limits between 0–10,000 (without credits) and 1–10,000 (with credits).");
      return;
    }
    if (nextUnfunded > nextFunded) {
      setError("The default limit without credits cannot exceed the default limit with credits.");
      return;
    }
    setDefaultsBusy(true);
    setError("");
    setDefaultsNotice("");
    try {
      const updated = await op<AdminCreditSettings>("billing.configure", {
        default_unfunded_app_limit: nextUnfunded,
        default_funded_app_limit: nextFunded,
      });
      setDefaultUnfundedInput(String(updated.default_unfunded_app_limit ?? nextUnfunded));
      setDefaultFundedInput(String(updated.default_funded_app_limit ?? nextFunded));
      setDefaultsNotice(
        `Saved: new accounts will start with up to ${updated.default_unfunded_app_limit ?? nextUnfunded} apps without credits and up to ${updated.default_funded_app_limit ?? nextFunded} apps with credits.`,
      );
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setDefaultsBusy(false);
    }
  }

  async function saveAccountAppLimits(e: React.FormEvent) {
    e.preventDefault();
    if (!data || accountLimitsBusy) return;
    const unfundedRaw = accountUnfundedInput.trim();
    const fundedRaw = accountFundedInput.trim();
    if (!/^\d+$/.test(unfundedRaw) || !/^\d+$/.test(fundedRaw)) {
      setError("Enter whole numbers for personal app limits.");
      return;
    }
    const nextUnfunded = Number(unfundedRaw);
    const nextFunded = Number(fundedRaw);
    if (nextUnfunded < 0 || nextUnfunded > 10_000 || nextFunded < 1 || nextFunded > 10_000) {
      setError("Choose limits between 0–10,000 (without credits) and 1–10,000 (with credits).");
      return;
    }
    if (nextUnfunded > nextFunded) {
      setError("The limit without credits cannot exceed the limit with credits.");
      return;
    }
    setAccountLimitsBusy(true);
    setError("");
    setAccountLimitsNotice("");
    try {
      await op("user.set", {
        user: data.account,
        unfunded_app_limit: nextUnfunded,
        funded_app_limit: nextFunded,
      });
      setAccountUnfundedInput(String(nextUnfunded));
      setAccountFundedInput(String(nextFunded));
      setAccountLimitsNotice(
        `Saved personal app limits: up to ${nextUnfunded} without credits, up to ${nextFunded} with credits.`,
      );
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setAccountLimitsBusy(false);
    }
  }

  const totalAccounts = currentPage?.total ?? accounts.length;
  const pageCount = Math.max(1, Math.ceil(totalAccounts / pageSize));
  const currentPageNum = Math.floor(offset / pageSize) + 1;
  const metered =
    billingMode === "metered" ||
    data?.billing_mode === "metered" ||
    page?.billing_mode === "metered";
  const defaultSort = metered ? "usage_30d_desc" : "email";
  const hasFilters = Boolean(query || (!metered && statusFilter) || sort !== defaultSort);

  async function saveMeteredAccountLimit(e: React.FormEvent) {
    e.preventDefault();
    if (!data || accountLimitsBusy) return;
    const raw = accountFundedInput.trim();
    if (!/^\d+$/.test(raw)) {
      setError("Enter a whole number for the app quota (1 to 10,000).");
      return;
    }
    const nextLimit = Number(raw);
    if (nextLimit < 1 || nextLimit > 10_000) {
      setError("Choose an app quota between 1 and 10,000.");
      return;
    }
    setAccountLimitsBusy(true);
    setError("");
    setAccountLimitsNotice("");
    try {
      await op("user.set", {
        user: data.account,
        unfunded_app_limit: nextLimit,
        funded_app_limit: nextLimit,
      });
      setAccountUnfundedInput(String(nextLimit));
      setAccountFundedInput(String(nextLimit));
      setAccountLimitsNotice(`Saved app quota: up to ${nextLimit} ${nextLimit === 1 ? "app" : "apps"}.`);
      refresh();
    } catch (err) {
      setError(message(err));
    } finally {
      setAccountLimitsBusy(false);
    }
  }

  return <section className="panel wide credits-page official-page">
    <div className="row heading">
      <div className="inline-flex items-center gap-1.5">
        <h2>{metered ? (admin && !selected ? "Fleet usage" : "Usage") : "Credits"}</h2>
        <Help topic={metered ? "usage" : "credits"} />
      </div>
      {admin && !selected && !demoMode && !metered && (
        <button
          type="button"
          className="secondary"
          disabled={reconcileBusy}
          onClick={() => void syncPolarOrders()}
        >
          {reconcileBusy ? "Syncing Polar…" : "Sync Polar orders"}
        </button>
      )}
      {admin && selected && (
        <button
          className="secondary"
          onClick={() => {
            setSelected(null);
            setData(null);
            setError("");
            if (window.location.hash.startsWith("#/credits?")) {
              window.history.replaceState(null, "", "#/credits");
            }
          }}
        >
          ← All accounts
        </button>
      )}
    </div>
    {error && <p className="credit-note credit-note-alert" role="alert">{error}</p>}
    {reconcileNotice && <p className="credit-note" role="status">{reconcileNotice}</p>}
    {checkoutNotice && <p className="credit-note" role="status">{checkoutNotice}</p>}
    {withdrawalReceipt && (
      <div className="credit-note" role="status">
        <strong>Withdrawal confirmed (§ 356a BGB)</strong> — Order <code>{withdrawalReceipt.order_id}</code> ({formatCents(withdrawalReceipt.refunded_cents)} refund submitted, ref <code>{withdrawalReceipt.refund_id}</code>) on {new Date(withdrawalReceipt.withdrawn_at * 1000).toLocaleString()}.
        {withdrawalReceipt.confirmation_email_sent
          ? " A confirmation email has been sent to your account address."
          : " Your credit balance will update automatically once Polar completes the refund."}
      </div>
    )}
    {admin && !selected && metered && <>
      {fleet && (
        <>
          <div className="credit-fleet-grid" role="group" aria-label="Organization credit usage overview">
            <div className="credit-fleet-card">
              <span className="credit-stat-label">Active accounts</span>
              <strong>{fleet.total_accounts.toLocaleString()}</strong>
              <span className="quiet">{(fleet.total_apps ?? 0).toLocaleString()} {fleet.total_apps === 1 ? "app" : "apps"}</span>
            </div>
            <div className="credit-fleet-card">
              <span className="credit-stat-label">Usage (last 30 days)</span>
              <strong title={`${formatCreditsExact(fleet.usage_30d ?? 0)} credits`}>
                {formatCredits(fleet.usage_30d ?? 0)} credits
              </strong>
            </div>
            <div className="credit-fleet-card">
              <span className="credit-stat-label">Usage today</span>
              <strong title={`${formatCreditsExact(fleet.usage_today ?? 0)} credits`}>
                {formatCredits(fleet.usage_today ?? 0)} credits
              </strong>
            </div>
            <div className="credit-fleet-card">
              <span className="credit-stat-label">All-time usage</span>
              <strong title={`${formatCreditsExact(fleet.usage_total ?? 0)} credits`}>
                {formatCredits(fleet.usage_total ?? 0)} credits
              </strong>
            </div>
          </div>
          {(fleet.usage_30d ?? 0) > 0 && (
            <div className="credit-note" role="note">
              <strong>30-day breakdown:</strong>{" "}
              Compute {formatCredits(fleet.compute_30d ?? 0)} credits · S3 &amp; egress {formatCredits(fleet.s3_30d ?? 0)} credits · Backups {formatCredits(fleet.backup_30d ?? 0)} credits
              {(fleet.custom_domain_30d ?? 0) > 0 ? ` · Custom domains ${formatCredits(fleet.custom_domain_30d ?? 0)} credits` : ""}
            </div>
          )}
        </>
      )}
      <div className="directory-filters">
        <label>
          Find an account
          <input
            type="search"
            value={query}
            placeholder="Email or user ID"
            onChange={e => { setQuery(e.target.value); setOffset(0); }}
          />
        </label>
        <label>
          Sort by
          <select value={sort} onChange={e => { setSort(e.target.value); setOffset(0); }}>
            <option value="usage_30d_desc">Highest 30-day usage</option>
            <option value="usage_total_desc">Highest all-time usage</option>
            <option value="apps_desc">Most apps</option>
            <option value="email">Email (A–Z)</option>
          </select>
        </label>
        {hasFilters && (
          <button className="secondary" onClick={() => { setQuery(""); setStatusFilter(""); setSort(defaultSort); setOffset(0); }}>
            Clear filters
          </button>
        )}
      </div>
      <div className="directory-scroll">
        <table>
          <caption>
            {!currentPage
              ? "Loading accounts…"
              : accounts.length
                ? currentPage.total !== undefined
                  ? `Showing ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()} of ${currentPage.total.toLocaleString()} accounts`
                  : `Showing ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()}`
                : "No matching accounts"}
          </caption>
          <thead>
            <tr>
              <th>Account</th>
              <th className="num">Apps</th>
              <th className="num">Today</th>
              <th className="num">Last 30d</th>
              <th className="num">All-time</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {accounts.map(a => (
              <tr key={a.id} className="credit-account-row" onClick={() => inspectAccount(a)}>
                <td>
                  <span className="credit-account-email">{a.email}</span>
                  <small><code>{a.id}</code></small>
                </td>
                <td className="num">
                  {a.apps_count ?? 0} / {Math.max(a.funded_app_limit ?? 0, a.unfunded_app_limit ?? 0) || "—"}
                </td>
                <td className="num" title={`${formatCreditsExact(a.usage_today ?? 0)} credits`}>
                  {(a.usage_today ?? 0) > 0 ? `${formatCredits(a.usage_today!)} cr` : "0 cr"}
                </td>
                <td className="num" title={`${formatCreditsExact(a.usage_30d ?? 0)} credits`}>
                  {(a.usage_30d ?? 0) > 0 ? `${formatCredits(a.usage_30d!)} cr` : "0 cr"}
                </td>
                <td className="num" title={`${formatCreditsExact(a.usage_total ?? 0)} credits`}>
                  {(a.usage_total ?? 0) > 0 ? `${formatCredits(a.usage_total!)} cr` : "0 cr"}
                </td>
                <td className="num">
                  <button
                    type="button"
                    className="secondary"
                    onClick={e => { e.stopPropagation(); inspectAccount(a); }}
                  >
                    Inspect
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="row credit-pager">
        <button className="secondary" disabled={offset === 0} onClick={() => setOffset(n => Math.max(0, n - pageSize))}>
          Previous
        </button>
        <button className="secondary" disabled={!currentPage?.has_more} onClick={() => setOffset(n => n + pageSize)}>
          Next
        </button>
        <span className="quiet">
          {!currentPage
            ? "Loading accounts…"
            : accounts.length
              ? currentPage.total !== undefined
                ? `Page ${currentPageNum.toLocaleString()} of ${pageCount.toLocaleString()} · ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()} of ${currentPage.total.toLocaleString()}`
                : `${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()}`
              : "No accounts found"}
        </span>
      </div>
    </>}
    {admin && !selected && !metered && <>
      {fleet && (
        <div className="credit-fleet-grid" role="group" aria-label="Account credit overview">
          <button
            type="button"
            className={`credit-fleet-card${statusFilter === "" ? " active" : ""}`}
            onClick={() => { setStatusFilter(""); setOffset(0); }}
          >
            <span className="credit-stat-label">Customer accounts</span>
            <strong>{fleet.total_accounts.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${statusFilter === "blocked" ? " active" : ""}${fleet.blocked_accounts > 0 ? " alert" : ""}`}
            onClick={() => applyStatusFilter("blocked")}
          >
            <span className="credit-stat-label">Blocked</span>
            <strong>{fleet.blocked_accounts.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${statusFilter === "overdraft" ? " active" : ""}`}
            onClick={() => applyStatusFilter("overdraft")}
          >
            <span className="credit-stat-label">In overdraft</span>
            <strong>{fleet.overdraft_accounts.toLocaleString()}</strong>
          </button>
          <button
            type="button"
            className={`credit-fleet-card${statusFilter === "disputed" ? " active" : ""}${fleet.disputed_accounts > 0 ? " alert" : ""}`}
            onClick={() => applyStatusFilter("disputed")}
          >
            <span className="credit-stat-label">Disputed refunds</span>
            <strong>{fleet.disputed_accounts.toLocaleString()}</strong>
          </button>
        </div>
      )}
      {adminSettings && !demoAdmin && (
        <div className="credit-admin-grid">
          {(() => {
            const parsed = /^\d+$/.test(overdraftInput.trim()) ? Number(overdraftInput.trim()) : NaN;
            const valid = Number.isInteger(parsed) && parsed >= 0 && parsed <= 1_000_000;
            const unchanged = valid && parsed === adminSettings.overdraft_limit;
            return (
              <form className="overdraft-config" onSubmit={e => void saveOverdraftAllowance(e)}>
                <div className="overdraft-config-copy">
                  <strong>Negative credit allowance</strong>
                  <span className="quiet">
                    Applies to all new and existing customer accounts (currently −{adminSettings.overdraft_limit.toLocaleString()} credits).
                  </span>
                </div>
                <div className="overdraft-config-controls">
                  <label>
                    Overdraft limit (credits)
                    <input
                      type="number"
                      min={0}
                      max={1000000}
                      step={1}
                      value={overdraftInput}
                      disabled={overdraftBusy}
                      onChange={e => { setOverdraftInput(e.target.value); setOverdraftNotice(""); }}
                    />
                  </label>
                  <button className="primary" type="submit" disabled={overdraftBusy || !valid || unchanged}>
                    {overdraftBusy ? "Saving…" : "Save allowance"}
                  </button>
                </div>
                {overdraftNotice && <p className="quiet overdraft-notice" role="status">{overdraftNotice}</p>}
              </form>
            );
          })()}
          {adminSettings.cap !== undefined && (() => {
            const minCap = Math.max(1, adminSettings.pack || 1, adminSettings.starting || 0);
            const parsed = /^\d+$/.test(capInput.trim()) ? Number(capInput.trim()) : NaN;
            const valid = Number.isInteger(parsed) && parsed >= minCap && parsed <= 1_000_000;
            const unchanged = valid && parsed === adminSettings.cap;
            return (
              <form className="overdraft-config" onSubmit={e => void saveCreditCap(e)}>
                <div className="overdraft-config-copy">
                  <strong>Maximum credit balance cap</strong>
                  <span className="quiet">
                    Maximum credits a customer account can hold via purchases or positive adjustments (currently {adminSettings.cap.toLocaleString()} credits).
                  </span>
                </div>
                <div className="overdraft-config-controls">
                  <label>
                    Balance cap (credits)
                    <input
                      type="number"
                      min={minCap}
                      max={1000000}
                      step={1}
                      value={capInput}
                      disabled={capBusy}
                      onChange={e => { setCapInput(e.target.value); setCapNotice(""); }}
                    />
                  </label>
                  <button className="primary" type="submit" disabled={capBusy || !valid || unchanged}>
                    {capBusy ? "Saving…" : "Save cap"}
                  </button>
                </div>
                {capNotice && <p className="quiet overdraft-notice" role="status">{capNotice}</p>}
              </form>
            );
          })()}
          {adminSettings.custom_domain_daily_microcredits !== undefined && (() => {
            const raw = domainDailyInput.trim();
            const parsed = raw !== "" ? Number(raw) : NaN;
            const valid = Number.isFinite(parsed) && parsed >= 0 && parsed <= 10_000;
            const nextMicros = valid ? Math.round(parsed * 1_000_000) : NaN;
            const unchanged = valid && nextMicros === adminSettings.custom_domain_daily_microcredits;
            return (
              <form className="overdraft-config" onSubmit={e => void saveCustomDomainDailyPrice(e)}>
                <div className="overdraft-config-copy">
                  <strong>Custom domain daily price</strong>
                  <span className="quiet">
                    Prepaid daily from positive credits for new custom domains (currently {formatCredits(adminSettings.custom_domain_daily_microcredits)} credits/day).
                  </span>
                </div>
                <div className="overdraft-config-controls">
                  <label>
                    Daily price (credits/day)
                    <input
                      type="number"
                      min={0}
                      max={10000}
                      step="0.01"
                      value={domainDailyInput}
                      disabled={domainDailyBusy}
                      onChange={e => { setDomainDailyInput(e.target.value); setDomainDailyNotice(""); }}
                    />
                  </label>
                  <button className="primary" type="submit" disabled={domainDailyBusy || !valid || unchanged}>
                    {domainDailyBusy ? "Saving…" : "Save domain price"}
                  </button>
                </div>
                {domainDailyNotice && <p className="quiet overdraft-notice" role="status">{domainDailyNotice}</p>}
              </form>
            );
          })()}
          {adminSettings.default_unfunded_app_limit !== undefined &&
            adminSettings.default_funded_app_limit !== undefined && (() => {
              const parsedUnfunded = /^\d+$/.test(defaultUnfundedInput.trim()) ? Number(defaultUnfundedInput.trim()) : NaN;
              const parsedFunded = /^\d+$/.test(defaultFundedInput.trim()) ? Number(defaultFundedInput.trim()) : NaN;
              const valid =
                Number.isInteger(parsedUnfunded) &&
                Number.isInteger(parsedFunded) &&
                parsedUnfunded >= 0 &&
                parsedUnfunded <= 10_000 &&
                parsedFunded >= 1 &&
                parsedFunded <= 10_000 &&
                parsedUnfunded <= parsedFunded;
              const unchanged =
                valid &&
                parsedUnfunded === adminSettings.default_unfunded_app_limit &&
                parsedFunded === adminSettings.default_funded_app_limit;
              return (
                <form className="overdraft-config" onSubmit={e => void saveDefaultAppLimits(e)}>
                  <div className="overdraft-config-copy">
                    <strong>Default app limits for new accounts</strong>
                    <span className="quiet">
                      Seeded on newly created accounts ({adminSettings.default_unfunded_app_limit} without credits, {adminSettings.default_funded_app_limit} with credits). Existing accounts keep their personal limits.
                    </span>
                  </div>
                  <div className="overdraft-config-controls">
                    <label>
                      Default max apps (no credits)
                      <input
                        type="number"
                        min={0}
                        max={10000}
                        step={1}
                        value={defaultUnfundedInput}
                        disabled={defaultsBusy}
                        onChange={e => { setDefaultUnfundedInput(e.target.value); setDefaultsNotice(""); }}
                      />
                    </label>
                    <label>
                      Default max apps (with credits)
                      <input
                        type="number"
                        min={1}
                        max={10000}
                        step={1}
                        value={defaultFundedInput}
                        disabled={defaultsBusy}
                        onChange={e => { setDefaultFundedInput(e.target.value); setDefaultsNotice(""); }}
                      />
                    </label>
                    <button className="primary" type="submit" disabled={defaultsBusy || !valid || unchanged}>
                      {defaultsBusy ? "Saving…" : "Save defaults"}
                    </button>
                  </div>
                  {defaultsNotice && <p className="quiet overdraft-notice" role="status">{defaultsNotice}</p>}
                </form>
              );
            })()}
        </div>
      )}
      <div className="directory-filters">
        <label>
          Find an account
          <input
            type="search"
            value={query}
            placeholder="Email, user ID, or Polar order ID"
            onChange={e => { setQuery(e.target.value); setOffset(0); }}
          />
        </label>
        <label>
          Status
          <select value={statusFilter} onChange={e => { setStatusFilter(e.target.value); setOffset(0); }}>
            <option value="">All accounts</option>
            <option value="blocked">Blocked</option>
            <option value="overdraft">In overdraft</option>
            <option value="positive">Positive balance</option>
            <option value="paid">Paid customers</option>
            <option value="disputed">Disputed refunds</option>
          </select>
        </label>
        <label>
          Sort by
          <select value={sort} onChange={e => { setSort(e.target.value); setOffset(0); }}>
            <option value="email">Email (A–Z)</option>
            <option value="balance_asc">Lowest balance first</option>
            <option value="blocked">Blocked accounts first</option>
            <option value="s3_30d">Highest 30-day S3 spend</option>
            <option value="purchases_desc">Most purchased</option>
          </select>
        </label>
        {hasFilters && (
          <button className="secondary" onClick={() => { setQuery(""); setStatusFilter(""); setSort("email"); setOffset(0); }}>
            Clear filters
          </button>
        )}
      </div>
      <div className="directory-scroll">
        <table>
          <caption>
            {!currentPage
              ? "Loading accounts…"
              : accounts.length
                ? currentPage.total !== undefined
                  ? `Showing ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()} of ${currentPage.total.toLocaleString()} accounts`
                  : `Showing ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()}`
                : "No matching accounts"}
          </caption>
          <thead>
            <tr>
              <th>Account</th>
              <th>Status</th>
              <th className="num">Balance</th>
              <th className="num">Purchased</th>
              <th className="num">S3 (30d)</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {accounts.map(a => {
              const badge = accountStatusBadge(a);
              return (
                <tr key={a.id} className="credit-account-row" onClick={() => inspectAccount(a)}>
                  <td>
                    <span className="credit-account-email">{a.email}</span>
                    <small><code>{a.id}</code></small>
                  </td>
                  <td>
                    <span className={`directory-state ${badge.cls}`}>{badge.label}</span>
                  </td>
                  <td className={`num${a.balance < 0 ? " credit-neg" : ""}`} title={`${formatCreditsExact(a.balance)} credits`}>
                    {formatCredits(a.balance)}
                  </td>
                  <td className="num" title={`${formatCreditsExact(a.purchases)} credits`}>
                    {formatCredits(a.purchases)}
                  </td>
                  <td className="num">
                    {(a.s3_30d ?? 0) > 0 ? formatCredits(a.s3_30d!) : "—"}
                  </td>
                  <td className="num">
                    <button
                      type="button"
                      className="secondary"
                      onClick={e => { e.stopPropagation(); inspectAccount(a); }}
                    >
                      Inspect
                    </button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <div className="row credit-pager">
        <button className="secondary" disabled={offset === 0} onClick={() => setOffset(n => Math.max(0, n - pageSize))}>
          Previous
        </button>
        <button className="secondary" disabled={!currentPage?.has_more} onClick={() => setOffset(n => n + pageSize)}>
          Next
        </button>
        <span className="quiet">
          {!currentPage
            ? "Loading accounts…"
            : accounts.length
              ? currentPage.total !== undefined
                ? `Page ${currentPageNum.toLocaleString()} of ${pageCount.toLocaleString()} · ${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()} of ${currentPage.total.toLocaleString()}`
                : `${(offset + 1).toLocaleString()}–${(offset + accounts.length).toLocaleString()}`
              : "No accounts found"}
        </span>
      </div>
    </>}
    {admin && selected && (
      <div className="credit-selected-header">
        <div>
          <h3>{selected.email}</h3>
          <span className="quiet">
            Account ID <code>{selected.id}</code>
          </span>
        </div>
        <div className="row">
          <CopyButton text={selected.id} label="Copy ID" />
          {!metered && (
            <span className={`directory-state ${accountStatusBadge(selected).cls}`}>{accountStatusBadge(selected).label}</span>
          )}
        </div>
      </div>
    )}
    {admin && selected && !data && <p role="status">{metered ? "Loading account usage…" : "Loading account balance…"}</p>}
    {!admin && (
      <div className="mb-4">
        <PageExplainer
          id={helpIds.page(metered ? "usage" : "credits")}
          topic={metered ? "usage" : "credits"}
        />
      </div>
    )}
    {data && runway && metered && <>
      <div className="credit-summary-grid">
        <div className="credit-stat">
          <span className="credit-stat-label inline-flex items-center">
            Credits used (last 30 days)
          </span>
          <strong title={`${formatCreditsExact(data.state.usage_30d ?? 0)} credits`}>
            {formatCredits(data.state.usage_30d ?? 0)} credits
          </strong>
          <dl className="credit-breakdown">
            <div className="credit-breakdown-row">
              <dt>Today</dt>
              <dd title={`${formatCreditsExact(data.state.usage_today ?? 0)} credits`}>
                <strong>{formatCredits(data.state.usage_today ?? 0)} credits</strong>
                {liveS3Today > 0 && (
                  <>{" "}<span className="credit-breakdown-hint">(+{formatApproxCredits(liveS3Today)} live S3 est.)</span></>
                )}
              </dd>
            </div>
            <div className="credit-breakdown-row">
              <dt>All-time</dt>
              <dd title={`${formatCreditsExact(data.state.usage_total ?? 0)} credits`}>
                <strong>{formatCredits(data.state.usage_total ?? 0)} credits</strong>
              </dd>
            </div>
            {data.state.app_limit !== undefined && data.state.apps_count !== undefined && (
              <div className="credit-breakdown-row">
                <dt className="inline-flex items-center">
                  App quota <Help topic="app-limit" />
                </dt>
                <dd>
                  <strong>{data.state.apps_count} of {data.state.app_limit}</strong>
                  {!admin && (
                    <>
                      {" · "}
                      <a
                        href={supportNewHash({
                          kind: "billing",
                          subject: "Request app limit increase",
                          source: "usage",
                        })}
                        className="font-medium underline underline-offset-2 whitespace-nowrap"
                      >
                        Request increase
                      </a>
                    </>
                  )}
                </dd>
              </div>
            )}
          </dl>
        </div>
        <div className="credit-stat">
          <span className="credit-stat-label inline-flex items-center">
            Current usage rate <Help topic="usage-rate" />
          </span>
          <strong>
            {awakeRate > 0
              ? `${awakeRate} ${awakeRate === 1 ? "credit" : "credits"}/h awake`
              : activeRate > 0
                ? "0 credits/h · sleeping"
                : "No active usage yet"}
          </strong>
          <span className="quiet">
            {awakeRate > 0
              ? (data.state.daily_cost ?? 0) > 0
                ? `Observed ~${formatApproxCredits(data.state.daily_cost!)} credits/day · sleeping apps use zero compute.`
                : "Apps consume compute credits only while awake; sleeping apps use zero compute."
              : activeRate > 0
                ? `All apps are sleeping (up to ${activeRate} ${activeRate === 1 ? "credit" : "credits"}/h while awake).`
                : "Deploy an app from the Catalog to start measuring credit consumption."}
          </span>
          <span className="quiet">
            Metered under your organization’s Drop Enterprise agreement — no balance, checkout, or credit pauses apply.
          </span>
        </div>
      </div>

      {admin && data.state.funded_app_limit !== undefined && (() => {
        const parsedLimit = /^\d+$/.test(accountFundedInput.trim()) ? Number(accountFundedInput.trim()) : NaN;
        const valid = Number.isInteger(parsedLimit) && parsedLimit >= 1 && parsedLimit <= 10_000;
        const currentLimit = Math.max(data.state.funded_app_limit ?? 0, data.state.unfunded_app_limit ?? 0);
        const unchanged = valid && parsedLimit === currentLimit;
        return (
          <div className="credit-admin-grid">
            <form className="overdraft-config" onSubmit={e => void saveMeteredAccountLimit(e)}>
              <div className="overdraft-config-copy">
                <strong>Personal app quota</strong>
                <span className="quiet">
                  Using {data.state.apps_count ?? 0} of {currentLimit} allowed apps.
                </span>
              </div>
              <div className="overdraft-config-controls">
                <label>
                  Max apps
                  <input
                    type="number"
                    min={1}
                    max={10000}
                    step={1}
                    value={accountFundedInput}
                    disabled={accountLimitsBusy}
                    onChange={e => { setAccountFundedInput(e.target.value); setAccountLimitsNotice(""); }}
                  />
                </label>
                <button className="primary" type="submit" disabled={accountLimitsBusy || !valid || unchanged}>
                  {accountLimitsBusy ? "Saving…" : "Save quota"}
                </button>
              </div>
              {accountLimitsNotice && <p className="quiet overdraft-notice" role="status">{accountLimitsNotice}</p>}
            </form>
          </div>
        );
      })()}

      {data.apps.length > 0 && (() => {
        const hasDomainSpend = data.apps.some(a => (a.custom_domain ?? 0) > 0);
        return <>
          <div className="flex items-center gap-1">
            <h3>Usage by app</h3>
            <Help topic="app-usage" />
          </div>
          <div className="credit-table credit-usage"><table><thead><tr>
            <th>App</th>
            <th>Rate</th>
            <th>App runtime</th>
            <th>S3 &amp; egress</th>
            <th>Backups</th>
            {hasDomainSpend && <th>Custom domain</th>}
            <th>Total</th>
          </tr></thead><tbody>
            {data.apps.map(a => {
              const hourly = a.tier_rate ?? a.rate;
              const appTotal = (a.compute ?? 0) + (a.s3 ?? 0) + (a.backup_storage ?? 0) + (a.custom_domain ?? 0);
              return <tr key={a.id}>
                <td>
                  <span className="inline-flex items-center gap-1.5 flex-wrap">
                    <span>{a.name}</span>
                    {a.developer_private && <span className="dashboard-tier">Custom</span>}
                    {a.admin_suspended && (
                      <span className="pc-chip pc-chip--danger">Suspended</span>
                    )}
                  </span>
                </td>
                <td data-label="Rate">
                  <span className="credit-cell-val">
                    {a.rate > 0
                      ? <>{a.rate} credits/h <small>· awake</small></>
                      : hourly > 0
                        ? <>0/h <small>({hourly} credits/h when awake)</small></>
                        : <>0/h</>}
                  </span>
                </td>
                <td data-label="App runtime">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.compute)} credits`}>
                    {formatCredits(a.compute)} credits
                  </span>
                </td>
                <td data-label="S3 &amp; egress">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.s3)} credits settled${(a.live_s3 ?? 0) > 0 ? ` · ~${formatCreditsExact(a.live_s3!)} estimated today` : ""}`}>
                    {formatCredits(a.s3)} credits
                    {(a.live_s3 ?? 0) > 0 && <small> · {formatApproxCredits(a.live_s3!)} est. today</small>}
                  </span>
                </td>
                <td data-label="Backups">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.backup_storage ?? 0)} credits`}>
                    {formatCredits(a.backup_storage ?? 0)} credits
                  </span>
                </td>
                {hasDomainSpend && (
                  <td data-label="Custom domain">
                    <span className="credit-cell-val" title={`${formatCreditsExact(a.custom_domain ?? 0)} credits`}>
                      {formatCredits(a.custom_domain ?? 0)} credits
                    </span>
                  </td>
                )}
                <td data-label="Total">
                  <span className="credit-cell-val" title={`${formatCreditsExact(appTotal)} credits`}>
                    <strong>{formatCredits(appTotal)} credits</strong>
                  </span>
                </td>
              </tr>;
            })}
          </tbody></table></div>
        </>;
      })()}
      <details className="credit-history"><summary>Metering activity</summary>
      <div className="row">
        <label>Find activity <input type="search" placeholder="App name or resource type" value={historyQuery} onChange={e => {
          setHistoryLoading(true); setHistoryQuery(e.target.value); setCursors([0]);
        }} /></label>
        <label>Resource type <select value={kind} onChange={e => {
          setHistoryLoading(true); setKind(e.target.value); setCursors([0]);
        }}><option value="">All types</option><option value="compute">App runtime</option><option value="s3">S3 &amp; egress</option><option value="backup_storage">Backup storage</option><option value="custom_domain">Custom domain</option></select></label>
      </div>
      {historyLoading ? <p role="status">Loading activity…</p> : data.entries.length ? <div className="credit-table credit-history-table"><table><thead><tr><th>Time</th><th>App</th><th>Resource</th><th>Credits used</th></tr></thead><tbody>{data.entries.map(e => {
        const appLabel = e.app ? (appNames.get(e.app) || "Deleted app") : "Account";
        const consumed = Math.abs(e.delta);
        return <tr key={e.id}>
          <td className="credit-hist-time" title={new Date(e.created * 1000).toLocaleString()}>{formatEntryTime(e.created)}</td>
          <td className="credit-hist-app" title={e.app || undefined}>{appLabel}</td>
          <td className="credit-hist-kind">{entryLabel(e.kind)}</td>
          <td className="credit-hist-amount" title={`${formatCreditsExact(consumed)} credits`}>
            {formatCredits(consumed)} credits
          </td>
        </tr>;
      })}</tbody></table></div> : <p>No metered activity yet.</p>}
      {data.has_more && <button className="secondary" disabled={historyLoading} onClick={() => {
        setHistoryLoading(true); setCursors([...cursors, data.entries[data.entries.length - 1].id]);
      }}>Older activity</button>}
      {before > 0 && <button className="secondary" disabled={historyLoading} onClick={() => {
        setHistoryLoading(true); setCursors(cursors.slice(0, -1));
      }}>Newer activity</button>}
      </details>
    </>}
    {data && runway && !metered && <>
      <div className="credit-summary-grid">
        <div className="credit-stat">
          <span className="credit-stat-label inline-flex items-center">
            Current balance <Help topic="credits-balance" />
          </span>
          <strong className={data.state.balance < 0 ? "credit-neg" : undefined} title={`${formatCreditsExact(data.state.balance)} credits`}>
            {formatCredits(data.state.balance)} credits
          </strong>
          <dl className="credit-breakdown">
            {overdraftLimit > 0 && (
              <div className="credit-breakdown-row">
                <dt className="inline-flex items-center">
                  Negative balance limit <Help topic="negative-balance" />
                </dt>
                <dd>Down to −{overdraftLimit.toLocaleString()} credits</dd>
              </div>
            )}
            {(data.settings.cap ?? 0) > 0 && (
              <div className="credit-breakdown-row">
                <dt>Maximum balance</dt>
                <dd>Up to {data.settings.cap!.toLocaleString()} credits</dd>
              </div>
            )}
            <div className="credit-breakdown-row">
              <dt>Usable before pause</dt>
              <dd title={`${formatCreditsExact(runway.availableMicrocredits)} credits`}>
                <strong>{formatCredits(runway.availableMicrocredits)} credits</strong>
              </dd>
            </div>
            {data.state.app_limit !== undefined && data.state.apps_count !== undefined && (
              <div className="credit-breakdown-row">
                <dt className="inline-flex items-center">
                  App limit <Help topic="app-limit" />
                </dt>
                <dd>
                  <strong>{data.state.apps_count} of {data.state.app_limit}</strong>
                  {data.state.balance <= 0 &&
                    (data.state.funded_app_limit ?? 0) > (data.state.unfunded_app_limit ?? 0) && (
                      <>{" "}<span className="credit-breakdown-hint">(up to {data.state.funded_app_limit} with credits)</span></>
                    )}
                  {!admin && (
                    <>
                      {" · "}
                      <a
                        href={supportNewHash({
                          kind: "billing",
                          subject: "Request app limit increase",
                          source: "credits",
                        })}
                        className="font-medium underline underline-offset-2 whitespace-nowrap"
                      >
                        Request increase
                      </a>
                    </>
                  )}
                </dd>
              </div>
            )}
          </dl>
          {!admin && data.state.balance <= 0 && !data.state.blocked && overdraftLimit > 0 && (
            <span className="quiet">
              {data.state.balance === 0
                ? `Usable credits come from your −${overdraftLimit.toLocaleString()} credits negative balance allowance (not free credit).`
                : `You are using your negative balance allowance — any amount used is deducted from your next top-up.`}
            </span>
          )}
          {(data.state.next_expiry_at ?? 0) > 0 && (data.state.next_expiry_microcredits ?? 0) > 0 && (
            <span className="quiet" title={`Valid through ${formatValidThroughDate(data.state.next_expiry_at!)} UTC (§ 195, § 199 BGB)`}>
              {formatCredits(data.state.next_expiry_microcredits!)} credits valid through {formatValidThroughDate(data.state.next_expiry_at!)}
            </span>
          )}
        </div>
        <div className="credit-stat">
          <span className="credit-stat-label inline-flex items-center">
            Estimated time left <Help topic="estimated-time" />
          </span>
          <strong>{runway.label || "No running costs yet"}</strong>
          <span className="quiet">
            {runway.basis === "limit" && `Credit limit reached (−${overdraftLimit.toLocaleString()} credits). Bring balance above 0 credits to resume.`}
            {runway.basis === "observed" && `At ${formatApproxCredits(runway.dailyMicrocredits)} credits/day`}
            {runway.basis === "observed" && continuousAwakeDays !== null && ` · ${formatDaysLeft(continuousAwakeDays)} if awake 24/7 (${awakeRate}/h)`}
            {runway.basis === "awake" && `If awake apps run 24/7 (${awakeRate} credits/h). Lasts longer when apps sleep.`}
            {runway.basis === "active" && `If active apps run 24/7 (${activeRate} credits/h). Sleeping apps use zero compute.`}
            {runway.basis === "idle" && "Deploy an app to start seeing running costs."}
          </span>
          {liveS3Today > 0 && (
            <span className="quiet" title={`${formatCreditsExact(liveS3Today)} credits (estimated from live proxy counters and latest S3 inventory)`}>
              Today’s live S3 estimate: {formatApproxCredits(liveS3Today)} credits · settled daily
            </span>
          )}
        </div>
      </div>

      {data.state.blocked && (
        <p className="credit-note credit-note-alert" role="alert">
          Your account is paused after reaching the −{overdraftLimit.toLocaleString()} credits limit. Running apps are stopped while S3 storage continues to accrue daily. Add credits to bring your balance above 0 credits to resume.
        </p>
      )}

      {admin ? (
        <div className="credit-admin-grid">
          <form className="overdraft-config" onSubmit={e => { e.preventDefault(); void submit(); }}>
            <div className="overdraft-config-copy">
              <strong>Credit adjustment</strong>
              <span className="quiet">
                Add or subtract credits from this account’s balance
                {(data.settings.cap ?? 0) > 0 ? ` (up to ${data.settings.cap!.toLocaleString()} credits max)` : ""}.
              </span>
            </div>
            <div className="overdraft-config-controls">
              <label className="credit-adjustment">
                Adjustment in credits
                <input
                  type="number"
                  step="0.000001"
                  placeholder="e.g. 500 or -10"
                  value={delta}
                  disabled={busy}
                  onChange={e => setDelta(e.target.value)}
                />
              </label>
              <button className="primary" type="submit" disabled={busy || !Number(delta)}>
                Apply adjustment
              </button>
            </div>
          </form>
          {data.state.unfunded_app_limit !== undefined && data.state.funded_app_limit !== undefined && (() => {
            const parsedUnfunded = /^\d+$/.test(accountUnfundedInput.trim()) ? Number(accountUnfundedInput.trim()) : NaN;
            const parsedFunded = /^\d+$/.test(accountFundedInput.trim()) ? Number(accountFundedInput.trim()) : NaN;
            const valid =
              Number.isInteger(parsedUnfunded) &&
              Number.isInteger(parsedFunded) &&
              parsedUnfunded >= 0 &&
              parsedUnfunded <= 10_000 &&
              parsedFunded >= 1 &&
              parsedFunded <= 10_000 &&
              parsedUnfunded <= parsedFunded;
            const unchanged =
              valid &&
              parsedUnfunded === data.state.unfunded_app_limit &&
              parsedFunded === data.state.funded_app_limit;
            return (
              <form className="overdraft-config" onSubmit={e => void saveAccountAppLimits(e)}>
                <div className="overdraft-config-copy">
                  <strong>Personal app limits</strong>
                  <span className="quiet">
                    Using {data.state.apps_count ?? 0} of {data.state.app_limit ?? data.state.unfunded_app_limit} allowed apps. Existing apps stay running if balance drops below 0 credits.
                  </span>
                </div>
                <div className="overdraft-config-controls">
                  <label>
                    Max apps without credits
                    <input
                      type="number"
                      min={0}
                      max={10000}
                      step={1}
                      value={accountUnfundedInput}
                      disabled={accountLimitsBusy}
                      onChange={e => { setAccountUnfundedInput(e.target.value); setAccountLimitsNotice(""); }}
                    />
                  </label>
                  <label>
                    Max apps with credits
                    <input
                      type="number"
                      min={1}
                      max={10000}
                      step={1}
                      value={accountFundedInput}
                      disabled={accountLimitsBusy}
                      onChange={e => { setAccountFundedInput(e.target.value); setAccountLimitsNotice(""); }}
                    />
                  </label>
                  <button className="primary" type="submit" disabled={accountLimitsBusy || !valid || unchanged}>
                    {accountLimitsBusy ? "Saving…" : "Save limits"}
                  </button>
                </div>
                {accountLimitsNotice && <p className="quiet overdraft-notice" role="status">{accountLimitsNotice}</p>}
              </form>
            );
          })()}
        </div>
      ) : demoMode ? (
        <div className="credit-note demo-credits-note" role="note">
          <strong>Enterprise Demo · Internal Cost Allocation &amp; Chargeback</strong>
          <p className="quiet m-0 mt-1">
            Real checkout and Polar billing are disabled in this sandbox. Demo credits track per-app compute, S3 storage, and backup usage to illustrate internal team chargeback and budget visibility.
          </p>
        </div>
      ) : data.billing?.provider === "polar" && data.billing.packs.length > 0 ? (() => {
        const creditCap = data.settings.cap ?? 0;
        const capMicros = creditCap > 0 ? creditCap * 1_000_000 : 0;
        const packExceedsCap = (credits: number) => capMicros > 0 && data.state.balance + credits * 1_000_000 > capMicros;
        const allExceedCap = capMicros > 0 && data.billing!.packs.every(p => packExceedsCap(p.credits));
        const someExceedCap = capMicros > 0 && data.billing!.packs.some(p => packExceedsCap(p.credits));
        const minPackCredits = Math.min(...data.billing!.packs.map(p => p.credits));
        return (
          <div className="credit-buy-section">
            <div className="credit-buy-bar">
              {data.billing!.packs.map((p, index) => {
                const blockedByCap = packExceedsCap(p.credits);
                return (
                  <button
                    key={p.pack}
                    className={index === 0 ? "primary" : "secondary"}
                    disabled={busy || portalBusy || blockedByCap}
                    title={blockedByCap ? `Buying ${p.credits.toLocaleString()} credits would exceed the ${creditCap.toLocaleString()}-credit balance cap.` : undefined}
                    onClick={() => void startPolarCheckout(p.pack)}
                  >
                    {buyingPack === p.pack
                      ? "Redirecting…"
                      : `Buy ${p.credits} credits (${formatCents(p.amount_cents)})`}
                  </button>
                );
              })}
              {(data.orders?.length ?? 0) > 0 && (
                <button
                  className="secondary"
                  disabled={busy || portalBusy}
                  onClick={() => void openBillingPortal()}
                >
                  {portalBusy ? "Opening portal…" : "Invoices & receipts"}
                </button>
              )}
            </div>
            {checkoutError && (
              <p className="credit-note credit-note-alert" role="alert">{checkoutError}</p>
            )}
            {allExceedCap ? (
              <p className="credit-note" role="status">
                <strong>Balance cap reached ({creditCap.toLocaleString()} credits max).</strong>{" "}
                Your current balance of {formatCredits(data.state.balance)} credits cannot fit another {minPackCredits.toLocaleString()}-credit pack — purchases reopen once your balance is at or below {(creditCap - minPackCredits).toLocaleString()} credits.
              </p>
            ) : someExceedCap ? (
              <p className="quiet credit-legal-note" role="status">
                Maximum balance is {creditCap.toLocaleString()} credits. Packs that would exceed the cap are temporarily unavailable.
              </p>
            ) : null}
            <p className="quiet credit-legal-note">
              {data.billing!.environment === "sandbox" ? "Polar Sandbox checkout (Merchant of Record)." : "Checkout via Polar (Merchant of Record)."}{" "}
              Purchased credits remain valid through Dec 31 of the 3rd calendar year after purchase (§ 195 BGB). Consumers have a 14-day statutory right of withdrawal for unused credits (§ 355 BGB).{" "}
              <a href={legal?.termsURL || "#/legal/2026-12-05/terms"} target="_blank" rel="noreferrer">Terms &amp; withdrawal policy</a>
              {" · "}
              <a href={legal?.privacyURL || "#/legal/2026-12-05/privacy"} target="_blank" rel="noreferrer">Privacy Policy</a>
            </p>
          </div>
        );
      })() : (() => {
        const creditCap = data.settings.cap ?? 0;
        const capMicros = creditCap > 0 ? creditCap * 1_000_000 : 0;
        const blockedByCap = capMicros > 0 && data.state.balance + data.settings.pack * 1_000_000 > capMicros;
        return (
          <div className="credit-buy-section">
            <div className="credit-buy-bar">
              <button
                className="primary"
                disabled={busy || blockedByCap}
                title={blockedByCap ? `Buying ${data.settings.pack.toLocaleString()} credits would exceed the ${creditCap.toLocaleString()}-credit balance cap.` : undefined}
                onClick={() => void submit()}
              >
                Buy {data.settings.pack} credits ({euro(data.settings.pack * 1_000_000)})
              </button>
              <span className="quiet">Simulated purchase · no payment collected.</span>
            </div>
            {checkoutError && (
              <p className="credit-note credit-note-alert" role="alert">{checkoutError}</p>
            )}
            {blockedByCap && (
              <p className="credit-note" role="status">
                <strong>Balance cap reached ({creditCap.toLocaleString()} credits max).</strong>{" "}
                Your current balance of {formatCredits(data.state.balance)} credits cannot fit another {data.settings.pack.toLocaleString()}-credit pack.
              </p>
            )}
          </div>
        );
      })()}

      {!admin && (
        <div className="credit-rules" aria-label="How credits and negative balance work">
          <p className="credit-rules-title">How credits and negative balance work</p>
          <ul>
            <li>
              <strong>All usage is priced in credits.</strong> Apps use compute credits only while awake — sleeping apps use zero compute credits. Object storage, requests, and backups accrue daily.
              {data.settings.custom_domain_daily_microcredits !== undefined && (
                <> Custom domains are prepaid daily ({formatCredits(data.settings.custom_domain_daily_microcredits)} credits/day, non-refundable) from positive credits.</>
              )}
            </li>
            {overdraftLimit > 0 && (
              <>
                <li>
                  <strong>Negative balance allowance (up to −{overdraftLimit.toLocaleString()} credits):</strong> You can launch apps, store files, and test backups before buying credits.
                </li>
                <li>
                  <strong>Not free credit:</strong> Any negative balance is automatically settled first from your next credit purchase.
                </li>
                <li>
                  <strong>When −{overdraftLimit.toLocaleString()} credits is reached:</strong> Running apps are paused and new deploys or backups are blocked until you top up strictly above 0 credits. Your app data, volumes, and backups stay saved while paused (daily storage continues to accrue).
                </li>
              </>
            )}
            {(data.settings.cap ?? 0) > 0 && (
              <li>
                <strong>Maximum credit balance ({data.settings.cap!.toLocaleString()} credits):</strong> Accounts can hold up to {data.settings.cap!.toLocaleString()} credits at a time.
              </li>
            )}
            {data.state.unfunded_app_limit !== undefined && data.state.funded_app_limit !== undefined && (
              <li>
                <strong>App creation limits:</strong> You can create up to {data.state.unfunded_app_limit} {data.state.unfunded_app_limit === 1 ? "app" : "apps"} without credits and up to {data.state.funded_app_limit} {data.state.funded_app_limit === 1 ? "app" : "apps"} with a positive credit balance. Existing apps stay running if your balance later dips below 0 credits. Need more apps?{" "}
                <a
                  href={supportNewHash({
                    kind: "billing",
                    subject: "Request app limit increase",
                    source: "credits",
                  })}
                >
                  Request a limit increase
                </a>
                .
              </li>
            )}
          </ul>
        </div>
      )}

      {(data.orders?.length ?? 0) > 0 && (
        <div className="credit-orders">
          <h3>Purchases &amp; statutory withdrawal</h3>
          {withdrawalOrder && !admin && (
            <div className="credit-note credit-withdraw-confirm" role="region" aria-label="Confirm contract withdrawal">
              <h4>Confirm contract withdrawal (§ 356a BGB)</h4>
              <p>
                Order <code>{withdrawalOrder.order_id}</code> (purchased {formatEntryTime(withdrawalOrder.created)}):
                {" "}refund of <strong>{formatCents(withdrawalOrder.refundable_cents)}</strong> for unused credits
                {withdrawalOrder.refundable_cents < withdrawalOrder.amount_cents
                  ? ` (proportional deduction for already-used compute/storage under § 357a Abs. 2 BGB from the ${formatCents(withdrawalOrder.amount_cents)} pack).`
                  : "."}
              </p>
              <p className="quiet">
                No reason is required. An immediate confirmation will be sent by email upon submission (§ 356a Abs. 4 BGB), and Polar will refund your original payment method.
              </p>
              <div className="row">
                <button className="danger" disabled={busy} onClick={() => void confirmWithdrawal()}>
                  {busy ? "Submitting withdrawal…" : "Confirm withdrawal"}
                </button>
                <button className="secondary" disabled={busy} onClick={() => setWithdrawalOrder(null)}>
                  Keep purchase
                </button>
              </div>
            </div>
          )}
          <div className="credit-table credit-orders-table"><table><thead><tr>
            <th>Date</th>
            <th>Order</th>
            <th>Paid</th>
            <th>Unused</th>
            <th>Valid through</th>
            <th>Status</th>
          </tr></thead><tbody>
            {data.orders!.map(o => (
              <tr key={o.order_id}>
                <td data-label="Date" title={new Date(o.created * 1000).toLocaleString()}>{formatEntryTime(o.created)}</td>
                <td data-label="Order"><code title={o.order_id}>{o.order_id.slice(0, 8)}…</code></td>
                <td data-label="Paid" title={o.tax_amount_cents > 0 ? `Net ${formatCents(o.net_amount_cents)} + VAT ${formatCents(o.tax_amount_cents)}` : undefined}>
                  {formatCents(o.total_amount_cents || o.amount_cents)}
                </td>
                <td data-label="Unused">
                  <span className="credit-cell-val">
                    {formatCredits(o.remaining_microcredits)} <small>({formatCents(o.refundable_cents)})</small>
                  </span>
                </td>
                <td data-label="Valid through">{o.expires_at > 0 ? formatValidThroughDate(o.expires_at) : "—"}</td>
                <td data-label="Status">
                  {!admin && o.withdrawable ? (
                    <button
                      className="secondary"
                      disabled={busy}
                      onClick={() => { setError(""); setWithdrawalOrder(o); }}
                    >
                      Withdraw from contract
                    </button>
                  ) : (
                    <span className="quiet">{orderStatusLabel(o)}</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody></table></div>
          {((data.orders_has_more ?? false) || ordersOffset > 0) && (
            <div className="row credit-pager">
              <button className="secondary" disabled={ordersOffset === 0} onClick={() => setOrdersOffset(n => Math.max(0, n - ordersPageSize))}>
                Newer orders
              </button>
              <button className="secondary" disabled={!data.orders_has_more} onClick={() => setOrdersOffset(n => n + ordersPageSize)}>
                Older orders
              </button>
              <span className="quiet">
                {ordersOffset + 1}–{ordersOffset + data.orders!.length}
                {data.orders_total ? ` of ${data.orders_total.toLocaleString()}` : ""}
              </span>
            </div>
          )}
        </div>
      )}

      {data.apps.length > 0 && (() => {
        const hasDomainSpend = data.apps.some(a => (a.custom_domain ?? 0) > 0);
        return <>
          <div className="flex items-center gap-1">
            <h3>App usage</h3>
            <Help topic="app-usage" />
          </div>
          <div className="credit-table credit-usage"><table><thead><tr>
            <th>App</th>
            <th>Rate</th>
            <th>Running costs</th>
            <th>S3 &amp; egress</th>
            <th>Backups</th>
            {hasDomainSpend && <th>Custom domain</th>}
          </tr></thead><tbody>
            {data.apps.map(a => {
              const hourly = a.tier_rate ?? a.rate;
              return <tr key={a.id}>
                <td>
                  <span className="inline-flex items-center gap-1.5 flex-wrap">
                    <span>{a.name}</span>
                    {a.developer_private && <span className="dashboard-tier">Custom</span>}
                    {a.admin_suspended && (
                      <span className="pc-chip pc-chip--danger">Suspended</span>
                    )}
                  </span>
                </td>
                <td data-label="Rate">
                  <span className="credit-cell-val">
                    {a.rate > 0
                      ? <>{a.rate} credits/h <small>· awake</small></>
                      : hourly > 0
                        ? <>0/h <small>({hourly} credits/h when awake)</small></>
                        : <>0/h</>}
                  </span>
                </td>
                <td data-label="Running costs">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.compute)} credits`}>
                    {formatCredits(a.compute)} credits
                  </span>
                </td>
                <td data-label="S3 &amp; egress">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.s3)} credits settled${(a.live_s3 ?? 0) > 0 ? ` · ~${formatCreditsExact(a.live_s3!)} estimated today` : ""}`}>
                    {formatCredits(a.s3)} credits
                    {(a.live_s3 ?? 0) > 0 && <small> · {formatApproxCredits(a.live_s3!)} est. today</small>}
                  </span>
                </td>
                <td data-label="Backups">
                  <span className="credit-cell-val" title={`${formatCreditsExact(a.backup_storage ?? 0)} credits`}>
                    {formatCredits(a.backup_storage ?? 0)} credits
                  </span>
                </td>
                {hasDomainSpend && (
                  <td data-label="Custom domain">
                    <span className="credit-cell-val" title={`${formatCreditsExact(a.custom_domain ?? 0)} credits`}>
                      {formatCredits(a.custom_domain ?? 0)} credits
                    </span>
                  </td>
                )}
              </tr>;
            })}
          </tbody></table></div>
        </>;
      })()}
      <details className="credit-history"><summary>Transaction history</summary>
      <div className="row">
        <label>Find transactions <input type="search" placeholder="App name or entry type" value={historyQuery} onChange={e => {
          setHistoryLoading(true); setHistoryQuery(e.target.value); setCursors([0]);
        }} /></label>
        <label>Entry type <select value={kind} onChange={e => {
          setHistoryLoading(true); setKind(e.target.value); setCursors([0]);
        }}><option value="">All types</option><option value="compute">App runtime</option><option value="s3">S3 &amp; egress</option><option value="backup_storage">Backup storage</option><option value="custom_domain">Custom domain</option><option value="purchase">Purchase</option><option value="refund">Refund</option><option value="expiry">Expired credits</option><option value="adjustment">Adjustment</option></select></label>
      </div>
      {historyLoading ? <p role="status">Loading transactions…</p> : data.entries.length ? <div className="credit-table credit-history-table"><table><thead><tr><th>Time</th><th>App</th><th>Entry</th><th>Credits</th></tr></thead><tbody>{data.entries.map(e => {
        const appLabel = e.app ? (appNames.get(e.app) || "Deleted app") : "Account";
        return <tr key={e.id}>
          <td className="credit-hist-time" title={new Date(e.created * 1000).toLocaleString()}>{formatEntryTime(e.created)}</td>
          <td className="credit-hist-app" title={e.app || undefined}>{appLabel}</td>
          <td className="credit-hist-kind">{entryLabel(e.kind)}</td>
          <td className={e.delta > 0 ? "credit-hist-amount credit-hist-pos" : "credit-hist-amount"} title={`${formatCreditsExact(e.delta)} credits`}>
            {formatSignedCredits(e.delta)} credits
          </td>
        </tr>;
      })}</tbody></table></div> : <p>No matching transactions.</p>}
      {data.has_more && <button className="secondary" disabled={historyLoading} onClick={() => {
        setHistoryLoading(true); setCursors([...cursors, data.entries[data.entries.length - 1].id]);
      }}>Older transactions</button>}
      {before > 0 && <button className="secondary" disabled={historyLoading} onClick={() => {
        setHistoryLoading(true); setCursors(cursors.slice(0, -1));
      }}>Newer transactions</button>}
      </details>
    </>}
  </section>;
}
