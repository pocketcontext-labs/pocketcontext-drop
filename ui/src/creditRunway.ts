export interface CreditSummary {
  balance: number;
  available?: number;
  overdraft_limit?: number;
  euro_micros_per_credit?: number;
  daily_cost?: number;
  awake_rate?: number;
  active_rate?: number;
  blocked?: boolean;
}

export interface Runway {
  availableMicrocredits: number;
  days: number | null;
  basis: "limit" | "observed" | "awake" | "active" | "idle";
  dailyMicrocredits: number;
  hourlyCredits: number;
  label: string;
}

const euroFormat = new Intl.NumberFormat(undefined, { style: "currency", currency: "EUR" });

// Human-readable credits: up to 2 decimals, with "< 0.01" for tiny non-zero amounts.
export function formatCredits(micro: number): string {
  const value = micro / 1_000_000;
  if (value !== 0 && Math.abs(value) < 0.01) {
    return `${value < 0 ? "−" : ""}< 0.01`;
  }
  const abs = Math.abs(value).toLocaleString(undefined, { maximumFractionDigits: 2 });
  return value < 0 ? `−${abs}` : abs;
}

// Signed delta for transaction history (+500, −0.03, −< 0.01).
export function formatSignedCredits(micro: number): string {
  if (micro > 0) return `+${formatCredits(micro)}`;
  return formatCredits(micro);
}

// Approximate positive credit rate/estimate ("~1.5", or "< 0.01" without redundant "~").
export function formatApproxCredits(micro: number): string {
  const formatted = formatCredits(micro);
  return formatted.includes("<") ? formatted : `~${formatted}`;
}

// Exact microcredit representation for tooltips/details.
export function formatCreditsExact(micro: number): string {
  return (micro / 1_000_000).toLocaleString(undefined, { maximumFractionDigits: 6 });
}

export function formatEuro(microcredits: number, euroMicrosPerCredit: number): string {
  const amount = (microcredits / 1e6) * (euroMicrosPerCredit / 1e6);
  if (amount !== 0 && Math.abs(amount) < 0.01) {
    return `${amount < 0 ? "−" : ""}< ${euroFormat.format(0.01)}`;
  }
  if (amount < 0) {
    return `−${euroFormat.format(Math.abs(amount))}`;
  }
  return euroFormat.format(amount);
}

export function formatDaysLeft(days: number): string {
  if (days <= 0) return "0 days left";
  if (days < 1) {
    const hours = days * 24;
    if (hours < 1) return "< 1 hour left (< 1 day)";
    return `~${hours.toFixed(1)} hours left (< 1 day)`;
  }
  if (days > 365) return "365+ days left";
  if (days < 10) return `~${days.toFixed(1)} days left`;
  return `~${Math.round(days)} days left`;
}

export function computeRunway(s: CreditSummary): Runway {
  const overdraftMicros = (s.overdraft_limit ?? 0) * 1_000_000;
  const available = Math.max(0, s.available ?? s.balance + overdraftMicros);
  const daily = s.daily_cost ?? 0;
  const awake = s.awake_rate ?? 0;
  const active = s.active_rate ?? 0;

  if (s.blocked || available <= 0) {
    return {
      availableMicrocredits: 0,
      days: 0,
      basis: "limit",
      dailyMicrocredits: daily,
      hourlyCredits: awake || active,
      label: "0 days left",
    };
  }
  if (daily > 0) {
    const days = available / daily;
    return {
      availableMicrocredits: available,
      days,
      basis: "observed",
      dailyMicrocredits: daily,
      hourlyCredits: awake || active,
      label: formatDaysLeft(days),
    };
  }
  if (awake > 0) {
    const dailyMicrocredits = awake * 24 * 1_000_000;
    const days = available / dailyMicrocredits;
    return {
      availableMicrocredits: available,
      days,
      basis: "awake",
      dailyMicrocredits,
      hourlyCredits: awake,
      label: formatDaysLeft(days),
    };
  }
  if (active > 0) {
    const dailyMicrocredits = active * 24 * 1_000_000;
    const days = available / dailyMicrocredits;
    return {
      availableMicrocredits: available,
      days,
      basis: "active",
      dailyMicrocredits,
      hourlyCredits: active,
      label: formatDaysLeft(days),
    };
  }
  return {
    availableMicrocredits: available,
    days: null,
    basis: "idle",
    dailyMicrocredits: 0,
    hourlyCredits: 0,
    label: "",
  };
}
