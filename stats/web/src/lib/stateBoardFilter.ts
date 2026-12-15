import type { StateBoardRow } from "../api";

export const STATES = ["IN_PROGRESS", "STARTED", "FINISHED"] as const;

export const PERIOD_MINUTES = { "24h": 1440, "7d": 10080, "30d": 43200, All: Infinity } as const;
export type PeriodChip = keyof typeof PERIOD_MINUTES;

// The cost tile counts only stage runs started within the chosen window, whatever change they belong to.
export const PERIOD_COST: Record<PeriodChip, (r: StateBoardRow) => number> = {
  "24h": (r) => r.cost24h,
  "7d": (r) => r.cost7d,
  "30d": (r) => r.cost30d,
  All: (r) => r.costUsd,
};

export interface Filters {
  project: string | null;
  states: Set<string>;
  period: PeriodChip;
  query: string;
}

export const NO_FILTERS: Filters = { project: null, states: new Set(), period: "7d", query: "" };

/** A row's key: project and change name, joined by a character neither may hold, so no two rows share one. */
export const rowKey = (r: Pick<StateBoardRow, "projectKey" | "name">) => `${r.projectKey}\u0000${r.name}`;

/** Pipeline-fix and self-review sub-runs are not changes of their own. */
export function isPipelineFix(row: Pick<StateBoardRow, "name">): boolean {
  return row.name.startsWith("pipeline-fix-") || row.name.startsWith("self-review-");
}

/** The rows in the period, those also matching project and search, and those also in a chosen state. */
export function filterRows(rows: StateBoardRow[], filters: Filters, now: number): { inPeriod: StateBoardRow[]; base: StateBoardRow[]; shown: StateBoardRow[] } {
  const query = filters.query.trim().toLowerCase();
  const inPeriod = rows.filter((r) => (now - Date.parse(r.updatedAt)) / 60000 <= PERIOD_MINUTES[filters.period]);
  const base = inPeriod.filter((r) => (!filters.project || r.projectKey === filters.project) && (!query || r.name.toLowerCase().includes(query)));
  const shown = base.filter((r) => filters.states.size === 0 || filters.states.has(r.state));
  return { inPeriod, base, shown };
}

/** The projects with a row in the period, plus the chosen one. */
export const projectsOf = (inPeriod: StateBoardRow[], chosen: string | null): string[] => [...new Set(inPeriod.map((r) => r.projectKey).concat(chosen ?? []))];

/** Whether any filter differs from the default. */
export const isDirty = (f: Filters): boolean => !!(f.project || f.states.size > 0 || f.period !== "7d" || f.query);
