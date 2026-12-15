/** One bar of a cost histogram. */
export type CostBar = [label: string, cost: number];

/** The costliest `top` priced entries of `byKey` (costing something, not in `unpriced`), costliest first, the rest, and the longest bar's cost. */
export function topCosts(byKey: Map<string, number>, unpriced: Set<string>, top: number): { shown: CostBar[]; rest: CostBar[]; max: number } {
  const all = [...byKey].filter(([k, v]) => v > 0 && !unpriced.has(k)).sort((a, b) => b[1] - a[1]);
  const shown = all.slice(0, top);
  return { shown, rest: all.slice(top), max: Math.max(0, ...shown.map(([, v]) => v)) };
}

/** Each request's summed cost, costliest first, free ones dropped, and the longest bar's cost. */
export function requestCosts(runs: { request?: number; cost: number | null }[]): { bars: [number, number][]; max: number } {
  const by = new Map<number, number>();
  for (const r of runs) if (r.request !== undefined) by.set(r.request, (by.get(r.request) ?? 0) + (r.cost ?? 0));
  const bars = [...by].filter(([, v]) => v > 0).sort((a, b) => b[1] - a[1]);
  return { bars, max: Math.max(0, ...bars.map(([, v]) => v)) };
}

/** A bar's width as a percentage of the longest. */
export const barWidth = (cost: number, max: number) => (max ? (cost / max) * 100 : 0);
