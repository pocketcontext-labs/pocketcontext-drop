export type CadenceMode = "hourly" | "every6h" | "daily" | "weekly" | "custom";

export interface ParsedCadence {
  mode: CadenceMode;
  minute: number;
  hour: number;
  weekday: number;
}

const WEEKDAYS = [
  "Sunday",
  "Monday",
  "Tuesday",
  "Wednesday",
  "Thursday",
  "Friday",
  "Saturday",
];

const SHORT_WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

export const WEEKDAY_OPTIONS = WEEKDAYS.map((label, value) => ({ value, label }));

const COMMON_TIMEZONES = [
  "UTC",
  "America/Los_Angeles",
  "America/Denver",
  "America/Chicago",
  "America/New_York",
  "America/Sao_Paulo",
  "Europe/London",
  "Europe/Dublin",
  "Europe/Paris",
  "Europe/Berlin",
  "Europe/Rome",
  "Europe/Madrid",
  "Europe/Amsterdam",
  "Europe/Stockholm",
  "Europe/Zurich",
  "Europe/Athens",
  "Asia/Dubai",
  "Asia/Kolkata",
  "Asia/Singapore",
  "Asia/Tokyo",
  "Asia/Seoul",
  "Australia/Sydney",
  "Pacific/Auckland",
];

export const pad2 = (n: number) => String(n).padStart(2, "0");

export function localTimezone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz && isValidTimezone(tz)) return tz;
  } catch {
    /* Fall back to UTC. */
  }
  return "UTC";
}

export function isValidTimezone(tz: string): boolean {
  if (!tz || !tz.trim()) return false;
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: tz.trim() });
    return true;
  } catch {
    return false;
  }
}

export function timezoneOffsetLabel(tz: string, at = new Date()): string {
  try {
    const parts = new Intl.DateTimeFormat("en-US", {
      timeZone: tz,
      timeZoneName: "shortOffset",
    }).formatToParts(at);
    const raw = parts.find((p) => p.type === "timeZoneName")?.value || "UTC";
    if (raw === "GMT" || raw === "UTC") return "UTC+00:00";
    const match = /^(?:GMT|UTC)([+-])(\d{1,2})(?::(\d{2}))?$/.exec(raw);
    if (match) return `UTC${match[1]}${pad2(Number(match[2]))}:${match[3] || "00"}`;
    return raw.replace("GMT", "UTC");
  } catch {
    return "UTC";
  }
}

export interface TimezoneOption {
  value: string;
  label: string;
}

export function timezoneOptions(current?: string): TimezoneOption[] {
  const local = localTimezone();
  const seen = new Set<string>();
  const ordered: string[] = [];
  const push = (tz?: string) => {
    if (!tz) return;
    const trimmed = tz.trim();
    if (!trimmed || seen.has(trimmed)) return;
    seen.add(trimmed);
    ordered.push(trimmed);
  };
  push(local);
  push("UTC");
  push(current);
  for (const tz of COMMON_TIMEZONES) push(tz);
  return ordered.map((tz) => {
    const offset = timezoneOffsetLabel(tz);
    const suffix = tz === local ? " — Local" : "";
    return {
      value: tz,
      label: tz === "UTC" ? `UTC (UTC+00:00)${suffix}` : `${tz} (${offset})${suffix}`,
    };
  });
}

function expandAlias(raw: string): string {
  switch (raw.trim().toLowerCase()) {
    case "@hourly":
      return "0 * * * *";
    case "@daily":
    case "@midnight":
      return "0 0 * * *";
    case "@weekly":
      return "0 0 * * 0";
    case "@monthly":
      return "0 0 1 * *";
    default:
      return raw.trim();
  }
}

function intToken(s: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(s)) return null;
  const n = Number(s);
  return n >= min && n <= max ? n : null;
}

export function detectCadence(expr: string, allowHourly = true): ParsedCadence {
  const expanded = expandAlias(expr);
  const parts = expanded.split(/\s+/);
  if (parts.length !== 5) return { mode: "custom", minute: 0, hour: 3, weekday: 0 };
  const [mRaw, hRaw, dom, mon, dowRaw] = parts;
  if (dom !== "*" || mon !== "*") return { mode: "custom", minute: 0, hour: 3, weekday: 0 };

  const m = intToken(mRaw, 0, 59);
  if (m === null) return { mode: "custom", minute: 0, hour: 3, weekday: 0 };

  if (hRaw === "*" && dowRaw === "*" && allowHourly) {
    return { mode: "hourly", minute: m, hour: 0, weekday: 0 };
  }
  if ((hRaw === "*/6" || hRaw === "0-23/6") && dowRaw === "*") {
    return { mode: "every6h", minute: m, hour: 0, weekday: 0 };
  }
  const h = intToken(hRaw, 0, 23);
  if (h !== null && dowRaw === "*") {
    return { mode: "daily", minute: m, hour: h, weekday: 0 };
  }
  const dow = intToken(dowRaw, 0, 7);
  if (h !== null && dow !== null) {
    return { mode: "weekly", minute: m, hour: h, weekday: dow % 7 };
  }
  return { mode: "custom", minute: 0, hour: 3, weekday: 0 };
}

export function buildCron(cadence: ParsedCadence, customExpr: string): string {
  const m = Math.max(0, Math.min(59, Math.floor(cadence.minute || 0)));
  const h = Math.max(0, Math.min(23, Math.floor(cadence.hour || 0)));
  const d = ((Math.floor(cadence.weekday || 0) % 7) + 7) % 7;
  switch (cadence.mode) {
    case "hourly":
      return `${m} * * * *`;
    case "every6h":
      return `${m} */6 * * *`;
    case "daily":
      return `${m} ${h} * * *`;
    case "weekly":
      return `${m} ${h} * * ${d}`;
    case "custom":
      return customExpr.trim();
  }
}

export function describeCron(expr: string): string {
  const expanded = expandAlias(expr);
  const parts = expanded.split(/\s+/);
  if (parts.length !== 5) return expr.trim();
  const c = detectCadence(expanded, true);
  if (c.mode === "hourly") {
    return c.minute === 0 ? "Every hour" : `Every hour at :${pad2(c.minute)}`;
  }
  if (c.mode === "every6h") {
    return c.minute === 0 ? "Every 6 hours" : `Every 6 hours at :${pad2(c.minute)}`;
  }
  if (c.mode === "daily") {
    return `Daily at ${pad2(c.hour)}:${pad2(c.minute)}`;
  }
  if (c.mode === "weekly") {
    return `${WEEKDAYS[c.weekday]}s at ${pad2(c.hour)}:${pad2(c.minute)}`;
  }
  const [mRaw, hRaw, dom, mon, dow] = parts;
  const m = intToken(mRaw, 0, 59);
  const h = intToken(hRaw, 0, 23);
  if (m !== null && h !== null && dom === "*" && mon === "*") {
    if (dow === "1-5") return `Weekdays at ${pad2(h)}:${pad2(m)}`;
    if (dow === "0,6" || dow === "6,0") return `Weekends at ${pad2(h)}:${pad2(m)}`;
  }
  if (/^\*\/(\d+)$/.test(mRaw) && hRaw === "*" && dom === "*" && mon === "*" && dow === "*") {
    return `Every ${mRaw.slice(2)} minutes`;
  }
  if (m !== null && /^\*\/(\d+)$/.test(hRaw) && dom === "*" && mon === "*" && dow === "*") {
    return `Every ${hRaw.slice(2)} hours at :${pad2(m)}`;
  }
  return `Custom (${expr.trim()})`;
}

interface ParsedField {
  values: Set<number>;
  wildcard: boolean;
}

function parseField(raw: string, min: number, max: number, allowSevenAsZero = false): ParsedField | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const values = new Set<number>();
  const wildcard = trimmed === "*";
  for (const part of trimmed.split(",")) {
    const stepSplit = part.split("/");
    if (stepSplit.length > 2) return null;
    const rangePart = stepSplit[0];
    let step = 1;
    if (stepSplit.length === 2) {
      const s = intToken(stepSplit[1], 1, max - min + 1);
      if (s === null) return null;
      step = s;
    }
    let start = min;
    let end = max;
    if (rangePart !== "*") {
      const bounds = rangePart.split("-");
      if (bounds.length === 1) {
        const v = intToken(bounds[0], min, allowSevenAsZero ? 7 : max);
        if (v === null) return null;
        start = v;
        end = stepSplit.length === 2 ? max : v;
      } else if (bounds.length === 2) {
        const a = intToken(bounds[0], min, allowSevenAsZero ? 7 : max);
        const b = intToken(bounds[1], min, allowSevenAsZero ? 7 : max);
        if (a === null || b === null || a > b) return null;
        start = a;
        end = b;
      } else {
        return null;
      }
    }
    for (let v = start; v <= end; v += step) {
      values.add(allowSevenAsZero && v === 7 ? 0 : v);
    }
  }
  return values.size > 0 ? { values, wildcard } : null;
}

interface ZonedParts {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  weekday: number;
}

const partFormatters = new Map<string, Intl.DateTimeFormat>();

function getZonedParts(date: Date, timeZone: string): ZonedParts {
  let fmt = partFormatters.get(timeZone);
  if (!fmt) {
    fmt = new Intl.DateTimeFormat("en-US", {
      timeZone,
      hourCycle: "h23",
      year: "numeric",
      month: "numeric",
      day: "numeric",
      hour: "numeric",
      minute: "numeric",
      weekday: "short",
    });
    partFormatters.set(timeZone, fmt);
  }
  const out: Record<string, string> = {};
  for (const p of fmt.formatToParts(date)) out[p.type] = p.value;
  const weekday = SHORT_WEEKDAYS.indexOf(out.weekday);
  return {
    year: Number(out.year),
    month: Number(out.month),
    day: Number(out.day),
    hour: Number(out.hour) % 24,
    minute: Number(out.minute),
    weekday: weekday >= 0 ? weekday : 0,
  };
}

export interface CronPreview {
  valid: boolean;
  error?: string;
  summary: string;
  runs: Date[];
}

export function previewCron(
  expr: string,
  timeZone: string,
  count = 3,
  from = new Date(),
): CronPreview {
  const trimmed = expr.trim();
  if (!trimmed) return { valid: false, error: "Enter a 5-field cron expression.", summary: "", runs: [] };
  const tz = timeZone.trim() || "UTC";
  if (!isValidTimezone(tz)) {
    return { valid: false, error: "Choose a valid IANA timezone.", summary: "", runs: [] };
  }
  const expanded = expandAlias(trimmed);
  const parts = expanded.split(/\s+/);
  if (parts.length !== 5) {
    return {
      valid: false,
      error: "Use 5 fields: minute hour day-of-month month day-of-week.",
      summary: "",
      runs: [],
    };
  }
  const minF = parseField(parts[0], 0, 59);
  const hourF = parseField(parts[1], 0, 23);
  const domF = parseField(parts[2], 1, 31);
  const monF = parseField(parts[3], 1, 12);
  const dowF = parseField(parts[4], 0, 6, true);
  if (!minF || !hourF || !domF || !monF || !dowF) {
    return { valid: false, error: "Invalid cron field syntax or range.", summary: "", runs: [] };
  }

  const runs: Date[] = [];
  const seenWall = new Set<string>();
  // Start at the next whole minute after `from`.
  let ms = Math.floor(from.getTime() / 60_000) * 60_000 + 60_000;
  const maxMs = ms + 366 * 24 * 60 * 60_000;
  let guard = 0;

  while (runs.length < count && ms <= maxMs && guard++ < 50_000) {
    const d = new Date(ms);
    const z = getZonedParts(d, tz);

    if (!monF.values.has(z.month)) {
      ms += (24 - z.hour) * 3_600_000 - z.minute * 60_000;
      continue;
    }
    const dayMatches =
      domF.wildcard && dowF.wildcard
        ? true
        : domF.wildcard
          ? dowF.values.has(z.weekday)
          : dowF.wildcard
            ? domF.values.has(z.day)
            : domF.values.has(z.day) || dowF.values.has(z.weekday);
    if (!dayMatches) {
      ms += (24 - z.hour) * 3_600_000 - z.minute * 60_000;
      continue;
    }
    if (!hourF.values.has(z.hour)) {
      ms += (60 - z.minute) * 60_000;
      continue;
    }
    if (!minF.values.has(z.minute)) {
      ms += 60_000;
      continue;
    }
    // Deduplicate repeated DST fall-back wall times.
    const wallKey = `${z.year}-${z.month}-${z.day} ${z.hour}:${z.minute}`;
    if (!seenWall.has(wallKey)) {
      seenWall.add(wallKey);
      runs.push(d);
    }
    ms += 60_000;
  }

  if (runs.length === 0) {
    return { valid: false, error: "No upcoming runs found within the next year.", summary: "", runs: [] };
  }
  return { valid: true, summary: describeCron(trimmed), runs };
}

export function formatRunChip(date: Date, timeZone: string): string {
  try {
    const tz = isValidTimezone(timeZone) ? timeZone : "UTC";
    const day = new Intl.DateTimeFormat("en-US", {
      timeZone: tz,
      weekday: "short",
      month: "short",
      day: "numeric",
    }).format(date);
    const time = new Intl.DateTimeFormat("en-GB", {
      timeZone: tz,
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).format(date);
    return `${day} · ${time}`;
  } catch {
    return date.toISOString();
  }
}
