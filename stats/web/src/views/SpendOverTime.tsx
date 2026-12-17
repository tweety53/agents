// Spend over time -- one view over what flow spent, by week or by day. Grain
// Week splits by Phase, Model · effort or Per change (cost per finished
// change); Grain Day is by phase only, with the quota each day used. Grain,
// Split, Period, Command and Project live in the hash query, so a link opens
// the same view and each survives a Grain or Split switch. A missing or
// unknown value reads as its default, and Day forces Phase.
import { useEffect, useMemo, useState } from "react";
import { DailySpend } from "../components/spend/DailySpend";
import { PerChangeSpend } from "../components/spend/PerChangeSpend";
import { WeeklySpend } from "../components/spend/WeeklySpend";
import { Chip, ChipGroup } from "../components/Chip";
import { PERIOD_WEEKS, type WeekPeriodChip, weekWindowFor } from "../format";

const GRAINS = [
  { key: "day", label: "Day" },
  { key: "week", label: "Week" },
] as const;
const SPLITS = [
  { key: "phase", label: "Phase" },
  { key: "model-effort", label: "Model · effort" },
  { key: "change", label: "Per change" },
] as const;

export interface SpendFilters {
  grain: (typeof GRAINS)[number]["key"];
  split: (typeof SPLITS)[number]["key"];
  period: WeekPeriodChip;
  command: string;
  project: string | null;
}

export const DEFAULT_FILTERS: SpendFilters = { grain: "week", split: "phase", period: "8w", command: "/flow", project: null };

function readHash(): SpendFilters {
  const q = new URLSearchParams(window.location.hash.split("?")[1]);
  const grain = q.get("grain") === "day" ? "day" : DEFAULT_FILTERS.grain;
  const split = SPLITS.find((s) => s.key === q.get("split"))?.key ?? DEFAULT_FILTERS.split;
  const period = q.get("period");
  return {
    grain,
    split: grain === "day" ? "phase" : split,
    period: period && Object.hasOwn(PERIOD_WEEKS, period) ? (period as WeekPeriodChip) : DEFAULT_FILTERS.period,
    command: q.get("command") || DEFAULT_FILTERS.command,
    project: q.get("project") || null,
  };
}

function writeHash({ project, ...rest }: SpendFilters) {
  const q = new URLSearchParams(rest);
  if (project) q.set("project", project);
  // replaceState: a chip press is not a history entry and fires no hashchange.
  window.history.replaceState(null, "", `#/spend?${q.toString()}`);
}

export function SpendOverTime() {
  const [f, setF] = useState(readHash);
  useEffect(() => {
    const onHashChange = () => setF(readHash());
    window.addEventListener("hashchange", onHashChange);
    return () => window.removeEventListener("hashchange", onHashChange);
  }, []);
  const set = (patch: Partial<SpendFilters>) => {
    const next = { ...f, ...patch };
    if (next.grain === "day") next.split = "phase";
    setF(next);
    writeHash(next);
  };
  // Computed when a Period chip is chosen and once at mount, never per render:
  // a per-render `new Date()` would refetch forever.
  const weekWindow = useMemo(() => weekWindowFor(f.period), [f.period]);
  const day = f.grain === "day";
  const perChange = f.split === "change";

  const lead = (
    <>
      <ChipGroup name="Grain">
        {GRAINS.map((g) => (
          <Chip key={g.key} on={f.grain === g.key} onClick={() => set({ grain: g.key })}>
            {g.label}
          </Chip>
        ))}
      </ChipGroup>
      {!day && (
        <ChipGroup name="Period">
          {(Object.keys(PERIOD_WEEKS) as WeekPeriodChip[]).map((p) => (
            <Chip key={p} on={f.period === p} onClick={() => set({ period: p })}>
              {p}
            </Chip>
          ))}
        </ChipGroup>
      )}
      <ChipGroup name="Split by">
        {SPLITS.map((s) => (
          <Chip key={s.key} on={f.split === s.key} disabled={day && s.key !== "phase"} onClick={() => set({ split: s.key })}>
            {s.label}
          </Chip>
        ))}
      </ChipGroup>
    </>
  );

  const question = day
    ? "Which day cost how much?"
    : perChange
      ? "Is a finished change getting cheaper as flow changes?"
      : "What did flow spend this week, and what moved it from last week?";

  return (
    <section aria-label="Spend over time" className={`dashboard lb${day ? "" : perChange ? " tr" : " wc"}`}>
      <div>
        <h2>Spend over time</h2>
        <p className="lb-sub">{question}</p>
      </div>
      {day ? (
        <DailySpend lead={lead} project={f.project} set={set} />
      ) : perChange ? (
        <PerChangeSpend lead={lead} filters={f} window={weekWindow} set={set} />
      ) : (
        <WeeklySpend lead={lead} filters={f} window={weekWindow} set={set} />
      )}
    </section>
  );
}
