// Spend over time at Grain Day -- "which day cost how much": the phases per
// 24-hour day, the days starting at the client's local midnight. The Range
// control picks 7 or 14 days, stepped earlier and later by its own length,
// never past now. Below the days, each weekday's mean
// from one daily-costs fetch over the whole recorded span, so it does not move
// with Range. Each bar carries the quota % that day used and the day's dollars
// per 1 % of quota, derived from the hourly weekly-quota snapshots
// `flow quota snapshot` stores: the sum of each snapshot's step against a
// running peak, the highest reading since the last reset. A reading above the
// peak steps by the part above it; one below half the peak is a new quota week
// and steps by itself; any other lower reading is a stale session's jitter and
// steps by 0, leaving the peak. A day with no snapshot, or whose day before has
// none, shows no note. A Project chip narrows the days and the weekday means;
// quota is the account's, so its figures keep the account's dollars.
import { useEffect, useState, type ReactNode } from "react";
import { getQuotaSnapshots, type QuotaSnapshot, type WeeklyCostPoint } from "../../api";
import { formatUsd } from "../../format";
import { useStatsView } from "../../hooks/useStatsView";
import type { SpendFilters } from "../../views/SpendOverTime";
import { RangeStepper } from "../RangeStepper";
import { StackedBars, type Series } from "../StackedBars";
import { ProjectChips } from "./ProjectChips";

const RANGES = [7, 14] as const;
const CATEGORIES: { key: keyof Omit<WeeklyCostPoint, "week">; name: string }[] = [
  { key: "overallUsd", name: "Overall" },
  { key: "planningUsd", name: "Planning" },
  { key: "implementationUsd", name: "Implementation" },
  { key: "reviewUsd", name: "Review" },
  { key: "selfReviewUsd", name: "Self-review" },
  { key: "visualVerifyUsd", name: "Visual verify" },
  { key: "otherUsd", name: "Other" },
];
const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];
// ponytail: a fixed start before flow recorded anything; leading empty days are trimmed below.
const ALL_TIME_FROM = new Date(2026, 0, 1);

const localDay = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
const dayOffset = (n: number) => {
  const t = localDay(new Date());
  t.setDate(t.getDate() + n);
  return t;
};
const weekday = (iso: string) => WEEKDAYS[(new Date(iso).getDay() + 6) % 7];
const label = (iso: string) => {
  const d = new Date(iso);
  return `${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
};
const usd = (v: number | null | undefined) => formatUsd(v ?? 0);
/** A local date as YYYY-MM-DD, the key a day's last snapshot is held under. */
const ymd = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
const dayAfter = (iso: string) => {
  const d = localDay(new Date(iso));
  d.setDate(d.getDate() + 1);
  return d;
};
const pct = (v: number) => `${+v.toFixed(1)}%`;

export function DailySpend({ lead, project, set }: { lead: ReactNode; project: string | null; set: (patch: Partial<SpendFilters>) => void }) {
  // end is when the grain opened: every window is counted back from it, so
  // stepping later returns to exactly the windows stepped through.
  const [end] = useState(() => Date.now());
  const [range, setRange] = useState<(typeof RANGES)[number]>(7);
  const [back, setBack] = useState(0);
  const to = back === 0 ? new Date(end) : dayOffset(1 - back * range);
  const from = dayOffset(1 - back * range - range);
  const scope = project ?? undefined;
  const state = useStatsView<WeeklyCostPoint[]>("daily-costs", { from, to, project: scope });
  const all = useStatsView<WeeklyCostPoint[]>("daily-costs", { from: ALL_TIME_FROM, to: new Date(end), project: scope });
  // Dollars per 1 % of quota divide the account's spend, so a Project needs the unrestricted days too.
  const account = useStatsView<WeeklyCostPoint[]>("daily-costs", { from, to }, project !== null);
  // weekly-costs' projects=1 answer lists the projects with spend in these days.
  const listing = useStatsView<WeeklyCostPoint[]>("weekly-costs", { from, to, project: scope, projects: true });
  const listed = listing.status === "ready" ? (listing.data.projects ?? []).map((p) => ({ key: p.projectKey })) : [];

  const rows = state.status === "ready" ? state.data.rows : null;
  const span = all.status === "ready" ? all.data.rows : null;
  const first = span ? span.findIndex((r) => r.overallUsd) : -1;
  const recorded = span && first >= 0 ? span.slice(first) : [];
  const meanOf = (wd: string) => {
    const mine = recorded.filter((r) => weekday(r.week) === wd);
    return mine.length ? mine.reduce((a, r) => a + (r.overallUsd ?? 0), 0) / mine.length : null;
  };
  const mean = (wd: string) => {
    const m = meanOf(wd);
    return m === null ? "—" : usd(m);
  };
  const parts = CATEGORIES.slice(1);
  const dayIsos = (rows ?? []).map((r) => r.week);
  const daySeries: Series[] = parts.map(({ key, name }, i) => ({ name, color: `var(--series-${i + 1})`, v: (rows ?? []).map((r) => r[key] ?? 0) }));
  const dayTotals = (rows ?? []).map((r) => r.overallUsd ?? 0);
  const means = WEEKDAYS.map((w) => meanOf(w) ?? 0);

  const accountRows = project === null ? rows : account.status === "ready" ? account.data.rows : null;
  const accountUsd = new Map((accountRows ?? []).map((r) => [r.week, r.overallUsd ?? 0]));

  // Snapshots from the day before the window's first day to the end of its last: a day's use is the steps between its snapshots, the first from the day before's last.
  const qFrom = dayIsos.length ? (() => {
    const d = localDay(new Date(dayIsos[0]));
    d.setDate(d.getDate() - 1);
    return d.toISOString();
  })() : "";
  const qTo = dayIsos.length ? dayAfter(dayIsos.at(-1)!).toISOString() : "";
  const [snapshots, setSnapshots] = useState<QuotaSnapshot[]>([]);
  const [quotaError, setQuotaError] = useState<string | null>(null);
  useEffect(() => {
    if (!qFrom) return;
    let cancelled = false;
    getQuotaSnapshots(qFrom, qTo)
      .then((r) => {
        if (cancelled) return;
        setSnapshots(r);
        setQuotaError(null);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        // Another window's snapshots would match this window's day keys.
        setSnapshots([]);
        setQuotaError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [qFrom, qTo]);
  // Snapshots arrive in time order, so the last one set per local day wins.
  const dayEnd = new Map(snapshots.map((s) => [ymd(new Date(s.takenAt)), s.pct]));
  // A day's use sums each snapshot's step from the one before, so a peak before a reset still counts.
  const dayUsed = new Map<string, number>();
  let peak = snapshots[0]?.pct ?? 0;
  snapshots.forEach((s, i) => {
    if (i === 0) return;
    const step = s.pct >= peak ? s.pct - peak : s.pct < peak / 2 ? s.pct : 0;
    if (s.pct >= peak || s.pct < peak / 2) peak = s.pct;
    const key = ymd(new Date(s.takenAt));
    dayUsed.set(key, (dayUsed.get(key) ?? 0) + step);
  });
  const quota = dayIsos.map((iso) => {
    const day = localDay(new Date(iso));
    const own = dayEnd.get(ymd(day));
    day.setDate(day.getDate() - 1);
    const prev = dayEnd.get(ymd(day));
    if (own === undefined || prev === undefined) return null;
    const used = dayUsed.get(ymd(localDay(new Date(iso)))) ?? 0;
    const usdDay = accountUsd.get(iso);
    return { reading: own, used, perPct: used && usdDay !== undefined ? usdDay / used : null };
  });
  return (
    <>
      <div className="lb-fbar" role="toolbar" aria-label="Filters">
        {lead}
        <ProjectChips listed={listed} selected={project} onSelect={(p) => set({ project: p })} />
      </div>
      <RangeStepper
        ranges={RANGES}
        days={range}
        back={back}
        label={`${label(from.toISOString())} – ${label(to.toISOString())}`}
        onDays={setRange}
        onBack={setBack}
      />
      {quotaError && <p role="alert">Quota: {quotaError}</p>}
      {state.status === "loading" && <p role="status">Loading…</p>}
      {state.status === "error" && <p role="alert">Failed to load: {state.message}</p>}
      {rows && (
        <StackedBars
          title="Spend per day by phase"
          slots={rows.map((r) => ({ key: r.week, label: label(r.week), sub: weekday(r.week) }))}
          series={daySeries}
          totals={dayTotals}
          slotTestId="dc-bar"
          segLabel={(name, i) => `${name}, ${label(dayIsos[i])} ${weekday(dayIsos[i])}`}
          tipTitle={(i) => `${label(dayIsos[i])} ${weekday(dayIsos[i])}`}
          notes={(i) => {
            const q = quota[i];
            return q?.used == null ? [] : [`+${pct(q.used)}`, ...(q.perPct === null ? [] : [`${formatUsd(q.perPct)}/%`])];
          }}
          tipRows={(i) => {
            const q = quota[i];
            if (!q) return [];
            return [
              ["Quota at day end", pct(q.reading)],
              ...(q.used === null ? [] : [["Quota used", `+${pct(q.used)}`] as [string, string]]),
              ...(q.perPct === null ? [] : [["Per 1% of quota", formatUsd(q.perPct)] as [string, string]]),
            ];
          }}
          aria={`Daily costs, ${label(rows[0]?.week ?? from.toISOString())} to ${label(rows.at(-1)?.week ?? to.toISOString())}, stacked by ${parts.map((c) => c.name).join(", ")}: ${rows.map((r) => `${label(r.week)} ${usd(r.overallUsd)}`).join(", ")}`}
        />
      )}
      {span && (
        <StackedBars
          title="Average per weekday"
          slots={WEEKDAYS.map((w) => ({ key: w, label: w }))}
          series={[{ name: "Average", color: "var(--series-1)", v: means }]}
          totals={means}
          slotTestId="dc-wbar"
          segLabel={(_, i) => `${WEEKDAYS[i]} average`}
          tipTitle={(i) => `${WEEKDAYS[i]} average`}
          aria={`Average cost per weekday: ${WEEKDAYS.map((w) => `${w} ${mean(w)}`).join(", ")}`}
        />
      )}
    </>
  );
}
