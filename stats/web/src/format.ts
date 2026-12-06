// Small formatting helpers shared by the eight views. None of them ever
// substitutes a default for a missing value -- that is exactly what
// Unavailable.tsx exists to prevent -- they format only the value they are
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

export function formatRatio(value: number): string {
  return value.toFixed(2);
}

export const DAY_MS = 24 * 60 * 60 * 1000;

/** A span that can run to days (a lead time); shorter reads in formatMs's units. */
export function formatDays(value: number): string {
  return value >= DAY_MS ? `${(value / DAY_MS).toFixed(1)} d` : formatMs(value);
}

export function formatMs(value: number): string {
  if (value < 1000) return `${Math.round(value)} ms`;
  const seconds = value / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)} s`;
  const minutes = seconds / 60;
  return `${minutes.toFixed(1)} min`;
}

export function formatDateTime(iso: string): string {
  return new Date(iso).toLocaleString();
}

/**
 * Formats a stage run's wall-clock duration, or reports that it is still
 * running when it has no end instant yet. Deliberately distinct from
 * Unavailable's "unmeasured" reading: an open run's duration is not an
 * absent measurement, it simply hasn't happened yet, and rendering it
 * through Unavailable would blur that with a run whose duration truly
 * went unrecorded (StageRunTable.tsx, StageTimeline.tsx -- task 18's own
 * "a run with no endedAt is open, not zero-length" requirement).
 */
export function formatDurationOrOpen(startedAt: string, endedAt: string | undefined): string {
  if (!endedAt) return "still running";
  return formatMs(new Date(endedAt).getTime() - new Date(startedAt).getTime());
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
