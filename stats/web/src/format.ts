// Small formatting helpers shared by the eight views. None of them ever
// substitutes a default for a missing value -- that is exactly what
// StageRunTable.tsx's Unavailable exists to prevent -- they format only the value they are
// actually given.
export function formatUsd(value: number): string {
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  }).format(value);
}

/** Whole dollars with grouping from $100, cents below: the chip views' spend format. */
export function formatUsdCompact(v: number): string {
  return v >= 100 ? "$" + Math.round(v).toLocaleString("en-US") : "$" + v.toFixed(2);
}

export function formatInt(value: number): string {
  return new Intl.NumberFormat("en-US").format(Math.round(value));
}

export const DAY_MS = 24 * 60 * 60 * 1000;

export function formatMs(value: number): string {
  if (value < 1000) return `${Math.round(value)} ms`;
  const seconds = value / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)} s`;
  const minutes = seconds / 60;
  return `${minutes.toFixed(1)} min`;
}

/** How long ago `iso` was, as the board reads it: "just now", "5m ago", "2h ago", "3d ago". */
export function formatRelative(iso: string, now: number): string {
  const minutes = Math.round((now - Date.parse(iso)) / 60000);
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes}m ago`;
  if (minutes < 1440) return `${Math.round(minutes / 60)}h ago`;
  return `${Math.round(minutes / 1440)}d ago`;
}

/** A span in whole minutes, with hours once it reaches one: "23m", "1h 28m". */
export function formatSpan(ms: number): string {
  const minutes = Math.round(ms / 60000);
  if (minutes < 60) return `${minutes}m`;
  return `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, "0")}m`;
}

/** A model id as the run view reads it: family and version, `claude-opus-4-7` → `opus 4.7`, `claude-sonnet-5` → `sonnet 5`, `claude-haiku-4-5-20251001` → `haiku 4.5`. */
export function formatModel(id: string): string {
  const m = /^(?:claude-)?([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$/.exec(id);
  if (!m) return id.replace(/^claude-/, "");
  return m[3] === undefined ? `${m[1]} ${m[2]}` : `${m[1]} ${m[2]}.${m[3]}`;
}

/** `HH:MM` of an instant, in UTC as the prototype draws it. */
export function formatClock(ms: number): string {
  return new Date(ms).toISOString().slice(11, 16);
}

export const sum = (xs: number[]) => xs.reduce((a, x) => a + x, 0);

/** A 0..1 share as a whole percentage ("42%"). */
export const pct = (v: number) => `${Math.round(v * 100)}%`;

/** A count with en-US grouping ("1,234"). */
export const int = (v: number) => v.toLocaleString("en-US");

// The Period chips the weekly views share, in weeks.
export const PERIOD_WEEKS = { "8w": 8, "12w": 12, "26w": 26 } as const;
export type WeekPeriodChip = keyof typeof PERIOD_WEEKS;

const WEEK_MS = 7 * DAY_MS;

// The n Wednesday-00:00-UTC weeks ending with the current one, from that first
// Wednesday to now; `weeks` names each week by its Wednesday's date.
export function weekWindow(n: number, now: number): { from: Date; to: Date; weeks: string[] } {
  const day = Math.floor(now / DAY_MS) * DAY_MS;
  const current = day - ((new Date(day).getUTCDay() + 4) % 7) * DAY_MS;
  const weeks = Array.from({ length: n }, (_, i) => new Date(current - (n - 1 - i) * WEEK_MS).toISOString().slice(0, 10));
  return { from: new Date(current - (n - 1) * WEEK_MS), to: new Date(now), weeks };
}

// The week window ending now for a weekly Period chip, computed only when one is chosen.
export function weekWindowFor(period: WeekPeriodChip): { period: WeekPeriodChip; from: Date; to: Date; weeks: string[] } {
  return { period, ...weekWindow(PERIOD_WEEKS[period], Date.now()) };
}

// The Period chips the dashboard views share, in days.
export const PERIOD_DAYS = { "7d": 7, "30d": 30, "90d": 90 } as const;
export type PeriodChip = keyof typeof PERIOD_DAYS;

// The window ending now for a Period chip, computed only when one is chosen.
export function windowFor(period: PeriodChip): { period: PeriodChip; from: Date; to: Date } {
  const to = Date.now();
  return { period, from: new Date(to - PERIOD_DAYS[period] * DAY_MS), to: new Date(to) };
}

/** A duration as hours and zero-padded minutes ("4h 07m"). */
export function hm(ms: number): string {
  const m = Math.round(ms / 60_000);
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

/** The finding weights every reviewer score uses: critical 5, important 2, minor 0.25 (withdrawn findings are excluded). */
export const FINDING_WEIGHTS_TEXT = "critical 5 · important 2 · minor 0.25";
export const weightedOf = (r: { critical: number; important: number; minor: number }) => 5 * r.critical + 2 * r.important + 0.25 * r.minor;
