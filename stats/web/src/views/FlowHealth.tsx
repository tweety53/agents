// Flow guards -- "Which guards catch something, which never fire, and what
// does each cost in run time?" (decision flow-health-question), built as the
// approved prototype draws it. The eight period totals it used to show are
// gone, each answered by a sibling view (drop-eight-tiles); the name and
// route stay (keep-name-and-route).
//
// One endpoint, internal/api/health.go's guard-health: one row per guard with
// runs in the window and project, flow-guard's helper commands left out.
// The view owns its filters: a KAN-1048 chip bar of Period (7d / 30d / 90d,
// a rolling window computed when the chip is chosen, 7d by default --
// default-period-7d), Project (from the response's `projects`, each with
// its guard-run count) and Rank by (Fires by default -- default-rank-fires),
// replacing the shared dashboard bar, so App's period, project and model
// props are ignored (chip-filters-period-project-rank). Chip state is local.
//
// Every rank, tile, share and footer total is derived here from the rows
// (candidates-derived-in-spa): ties break by guard name (ties-by-guard-name);
// Each tile is a toggle filtering the table to its set
// (tiles-toggle-table-filter). The panel note is the prototype's text
// (panel-note-as-prototype); formats follow flow-health-display-formats;
// loading, error, not-recorded and an empty window read as Reviewers renders
// them (flow-health-empty-and-loading).
import { useEffect, useState } from "react";
import { fetchGuards, type GuardHealthRow, type GuardMeta, type GuardProject } from "../api";
import { Chip, ChipGroup } from "../components/Chip";
import { QueryState } from "../components/QueryState";
import { PERIOD_DAYS, type PeriodChip, int, windowFor } from "../format";
import { useStatsView } from "../hooks/useStatsView";
import { projectLabel } from "../lib/projectLabel";

const RANKS = { fires: "Fires", rate: "Fire rate", silent: "Never fired", time: "Run time" } as const;
type Rank = keyof typeof RANKS;
const TITLE: Record<Rank, string> = {
  fires: "Every guard, most fires first",
  rate: "Every guard, highest fire rate first",
  silent: "Every guard, never-fired first, most runs first",
  time: "Every guard, most run time first",
};

interface Filters {
  period: PeriodChip;
  project: string | null;
  from: Date;
  to: Date;
}

const defaults = (): Filters => ({ ...windowFor("7d"), project: null });

const pct = (v: number) => (v === 0 ? "0%" : v < 0.001 ? "<0.1%" : v < 0.1 ? `${(v * 100).toFixed(1)}%` : `${Math.round(v * 100)}%`);
const dur = (ms: number) => {
  if (Math.round(ms) < 1000) return `${Math.round(ms)} ms`;
  const tenths = Math.round(ms / 100);
  if (tenths < 600) return `${(tenths / 10).toFixed(1)} s`;
  const m = Math.round(ms / 60000);
  if (m < 60) return `${m} min`;
  return `${Math.floor(m / 60)} h ${m % 60} min`;
};
const total = (rows: GuardHealthRow[]) => rows.reduce((s, r) => s + r.totalMs, 0);

const groupOf = (guard: string, groups: GuardMeta["groups"]) => groups.find((g) => g.guards.includes(guard))?.title ?? "Other";

/** A guard that ran inside another guard's run belongs to its caller's panel, nested under it. */
export function panelOf(r: GuardHealthRow, rows: GuardHealthRow[], groups: GuardMeta["groups"]): string {
  let cur = r;
  for (const seen = new Set([r.guard]); cur.parent; ) {
    const p = rows.find((x) => x.guard === cur.parent);
    if (!p || seen.has(p.guard)) break;
    seen.add(p.guard);
    cur = p;
  }
  return groupOf(cur.guard, groups);
}

const byName = (a: GuardHealthRow, b: GuardHealthRow) => a.guard.localeCompare(b.guard);
const ORDER: Record<Rank, (a: GuardHealthRow, b: GuardHealthRow) => number> = {
  fires: (a, b) => b.fired - a.fired || b.runs - a.runs,
  rate: (a, b) => b.fired / b.runs - a.fired / a.runs || b.fired - a.fired,
  silent: (a, b) => Number(a.fired > 0) - Number(b.fired > 0) || b.runs - a.runs,
  time: (a, b) => b.totalMs - a.totalMs,
};
const ranked = (rows: GuardHealthRow[], rank: Rank) => [...rows].sort((a, b) => ORDER[rank](a, b) || byName(a, b));

/** Each guard that ran inside another guard of the same panel sits right under its caller, ranked order kept otherwise. */
export function nested(rows: GuardHealthRow[]): GuardHealthRow[] {
  const here = new Set(rows.map((r) => r.guard));
  const kids = (g: string) => rows.filter((r) => r.parent === g);
  const top = rows.filter((r) => !r.parent || !here.has(r.parent));
  const walk = (r: GuardHealthRow, seen: Set<string>): GuardHealthRow[] =>
    seen.has(r.guard) ? [] : [r, ...kids(r.guard).flatMap((k) => walk(k, new Set([...seen, r.guard])))];
  return top.flatMap((r) => walk(r, new Set()));
}

const Slot = ({ name }: { name: string }) => <span className="rv-slot">{name}</span>;

function Table({ rows, all, rank, info }: { rows: GuardHealthRow[]; all: number; rank: Rank; info: GuardMeta["guards"] }) {
  // A panel of helpers only leaves the fire columns blank (a helper refuses nothing) but keeps them, so every panel lines up.
  const fires = rows.some((r) => !r.helper);
  const sort = (k: Rank) => (k === rank ? "descending" : undefined);
  const share = (v: number) => (
    <>
      {pct(v)}
      <span className="wc-sharebar">
        <span style={{ width: `${(v * 100).toFixed(1)}%` }} />
      </span>
    </>
  );
  const t = rows.reduce(
    (s, r) => ({ runs: s.runs + r.runs, fired: s.fired + r.fired, ca: s.ca + r.cannotAnswer, total: s.total + r.totalMs }),
    { runs: 0, fired: 0, ca: 0, total: 0 },
  );
  return (
    <table className="lb-table fh-table">
      <colgroup>
        {["n", "guard", "runs", "fired", "rate", "silent", "median", "time", "share", "last"].map((c) => (
          <col key={c} className={`fh-c-${c}`} />
        ))}
      </colgroup>
      <thead>
        <tr>
          <th>#</th>
          <th>Guard</th>
          <th className="r">Runs</th>
          <th className="r" aria-sort={fires ? sort("fires") : undefined}>
            {fires && "Fired"}
          </th>
          <th className="r" aria-sort={fires ? sort("rate") : undefined}>
            {fires && "Fire rate"}
          </th>
          <th className="r">{fires && "Cannot answer"}</th>
          <th className="r">Median run</th>
          <th className="r" aria-sort={sort("time")}>
            Run time
          </th>
          <th className="r">Share of run time</th>
          <th aria-sort={fires ? sort("silent") : undefined}>{fires && "Last fired"}</th>
        </tr>
      </thead>
      <tbody>
        {nested(ranked(rows, rank)).map((r, i) => (
          <tr key={r.guard} className={r.fired || r.helper ? undefined : "lb-muted"}>
            <td className="lb-num lb-muted">{i + 1}</td>
            <td style={r.parent && rows.some((p) => p.guard === r.parent) ? { paddingLeft: 24 } : undefined}>
              {r.parent && rows.some((p) => p.guard === r.parent) && <span className="lb-muted" title={`runs inside ${r.parent}`}>↳ </span>}
              <Slot name={r.guard} />
              {info[r.guard]?.approved && <span className="lb-pill fh-approved">approved</span>}
              {info[r.guard] && (
                <span className="fh-info" role="img" tabIndex={0} title={info[r.guard].does} aria-label={info[r.guard].does}>
                  i
                </span>
              )}
            </td>
            <td className="r lb-num">{int(r.runs)}</td>
            <td className="r lb-num">{r.helper ? "" : r.fired ? int(r.fired) : "—"}</td>
            <td className="r lb-num">{r.helper ? "" : pct(r.fired / r.runs)}</td>
            <td className="r lb-num">{r.helper ? "" : r.cannotAnswer ? pct(r.cannotAnswer / r.runs) : "—"}</td>
            <td className="r lb-num">{dur(r.medianMs)}</td>
            <td className="r lb-num">{dur(r.totalMs)}</td>
            <td className="r lb-num">{share(all ? r.totalMs / all : 0)}</td>
            <td className="lb-num">{r.helper ? "" : r.lastFiredAt ? r.lastFiredAt.slice(0, 10) : <span className="lb-muted">never</span>}</td>
          </tr>
        ))}
      </tbody>
      <tfoot>
        <tr>
          <td></td>
          <td>
            {rows.length} {rows.length === 1 ? "script" : "scripts"}
          </td>
          <td className="r lb-num">{int(t.runs)}</td>
          <td className="r lb-num">{fires && int(t.fired)}</td>
          <td className="r lb-num">{fires && pct(t.runs ? t.fired / t.runs : 0)}</td>
          <td className="r lb-num">{fires && pct(t.runs ? t.ca / t.runs : 0)}</td>
          <td></td>
          <td className="r lb-num">{dur(t.total)}</td>
          <td className="r lb-num">{pct(all ? t.total / all : 0)}</td>
          <td></td>
        </tr>
      </tfoot>
    </table>
  );
}

type MetaState = { status: "loading" } | { status: "error"; message: string } | { status: "ready"; data: GuardMeta };

/** Guard metadata, fetched once per load of the view. */
function useGuardMeta(): MetaState {
  const [state, setState] = useState<MetaState>({ status: "loading" });
  useEffect(() => {
    let live = true;
    fetchGuards()
      .then((data) => live && setState({ status: "ready", data }))
      .catch((err: Error) => live && setState({ status: "error", message: err.message }));
    return () => {
      live = false;
    };
  }, []);
  return state;
}

export function FlowHealth() {
  const [f, setF] = useState<Filters>(defaults);
  const [rank, setRank] = useState<Rank>("fires");
  const state = useStatsView<GuardHealthRow[], GuardProject>("guard-health", {
    from: f.from,
    to: f.to,
    project: f.project ?? undefined,
    projects: true,
  });

  const meta = useGuardMeta();

  const offDefaults = f.period !== "7d" || f.project !== null;
  const ready = state.status === "ready" && state.data.recorded && !state.data.unmeasured && meta.status === "ready";
  const groups = meta.status === "ready" ? meta.data.groups : [];
  const rows = state.status === "ready" ? state.data.rows : [];
  const projects = state.status === "ready" ? (state.data.projects ?? []) : [];
  const panels = [...groups, { title: "Other", note: "" }]
    .map(({ title, note }) => ({ title, note, rows: rows.filter((r) => panelOf(r, rows, groups) === title) }))
    .filter((p) => p.rows.length > 0);

  return (
    <section aria-label="Flow guards" className="dashboard lb sl">
      <div>
        <h2>Flow guards</h2>
        <p className="lb-sub">Which guards catch something, which never fire, and what does each cost in run time?</p>
      </div>
      <div className="lb-fbar" role="toolbar" aria-label="Filters">
        <ChipGroup name="Period">
          {(Object.keys(PERIOD_DAYS) as PeriodChip[]).map((p) => (
            <Chip key={p} on={f.period === p} onClick={() => setF({ ...f, ...windowFor(p) })}>
              {p}
            </Chip>
          ))}
        </ChipGroup>
        <ChipGroup name="Project">
          <Chip on={f.project === null} onClick={() => setF({ ...f, project: null })}>
            All
          </Chip>
          {projects.map((p) => (
            <Chip key={p.projectKey} on={f.project === p.projectKey} onClick={() => setF({ ...f, project: p.projectKey })} title={p.projectKey}>
              {projectLabel(p.projectKey)}
              <span className="lb-c">{int(p.runs)}</span>
            </Chip>
          ))}
        </ChipGroup>
        <ChipGroup name="Rank by">
          {(Object.keys(RANKS) as Rank[]).map((k) => (
            <Chip key={k} on={rank === k} onClick={() => setRank(k)}>
              {RANKS[k]}
            </Chip>
          ))}
        </ChipGroup>
        {offDefaults && (
          <button
            type="button"
            className="lb-fclear"
            onClick={() => {
              setF(defaults());
            }}
          >
            Clear filters
          </button>
        )}
      </div>
      {ready && rows.length > 0 && (
        <p className="lb-sub">
          {TITLE[rank]}. fired = the guard refused; helper commands refuse nothing, so show no fire columns.
        </p>
      )}
      {!ready ? (
        <QueryState title="Flow guards" state={meta.status === "ready" ? state : meta} />
      ) : !rows.length ? (
        <div className="lb-panel">
          <div className="sl-empty">No guard runs in this period.</div>
        </div>
      ) : (
        panels.map((p) => {
          return (
            <div className="lb-panel" key={p.title} aria-label={p.title}>
              <div className="lb-panel-h">
                <span>{p.title}</span>
                <span className="lb-panel-note">{p.note}</span>
              </div>
              <div className="lb-scroll">
                <Table rows={p.rows} all={total(p.rows)} rank={rank} info={meta.status === "ready" ? meta.data.guards : {}} />
              </div>
            </div>
          );
        })
      )}
    </section>
  );
}
