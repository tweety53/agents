// Spend over time split Per change -- "Is a finished change getting cheaper as
// flow changes?" (decision trend-question-cost-per-change), built as the
// approved prototype draws it: whole-life cost per finished change, by the
// Wednesday week it finished.
//
// Command has exactly one chip selected, default /flow, no "All"
// (trend-command-chip-single); Period is whole Wednesday weeks ending with the
// current one (trend-period-weeks).
//
// One request returns every finished change in the window; the chips filter
// it client-side. The tiles compare the window's latest half with its first
// (trend-headline-halves). Flow changes landed counts every command's
// changes finished in the `agents` project, whatever the Command and Project
// chips say (trend-flow-changes-agents-project). A week with no finished
// change is a gap in both lines and "—" in the table, never $0.
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { flushSync } from "react-dom";
import type { TrendChange } from "../../api";
import { formatUsdCompact, sum, type weekWindowFor } from "../../format";
import { useStatsView } from "../../hooks/useStatsView";
import { projectLabel } from "../../lib/projectLabel";
import { DEFAULT_FILTERS, type SpendFilters } from "../../views/SpendOverTime";
import { Chip, ChipGroup } from "../Chip";
import { QueryState } from "../QueryState";
import { ProjectChips } from "./ProjectChips";

function median(xs: number[]): number | null {
  if (!xs.length) return null;
  const s = [...xs].sort((a, b) => a - b);
  const m = s.length >> 1;
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
}
const mean = (xs: number[]) => (xs.length ? sum(xs) / xs.length : null);
const wkLabel = (w: string) => new Date(w + "T00:00:00Z").toLocaleDateString("en-US", { month: "short", day: "numeric", timeZone: "UTC" });

function Delta({ cur, prev }: { cur: number | null; prev: number | null }) {
  if (cur == null || prev == null || prev < 0.005) return <span className="lb-muted">—</span>;
  const d = cur - prev;
  const p = Math.round(Math.abs(d / prev) * 100);
  const s = d > 0 ? "+" : "−";
  return <span className={d > 0 ? "up" : "down"}>{`${s}${formatUsdCompact(Math.abs(d))} (${s}${p}%)`}</span>;
}

interface Point {
  w: string;
  n: number;
  med: number | null;
  mean: number | null;
  total: number;
  fc: number;
}

// Chart geometry, as the prototype draws it.
const W = 960,
  H = 280,
  L = 56,
  R = 16,
  T = 12,
  B = 34,
  FCH = 46;
// Rendered at the approved Trend prototype's scale, never with the viewport
// (decision trend-chart-beside-by-week): the geometry above stays, so no tick
// or label coordinate moves.
const SW = 1029,
  SH = 300;
const plotB = H - B - FCH - 8;

function Chart({ pts }: { pts: Point[] }) {
  const [hover, setHover] = useState<number | null>(null);
  const chartRef = useRef<HTMLDivElement>(null);
  const tipRef = useRef<HTMLDivElement>(null);

  const vals = pts.flatMap((p) => [p.med, p.mean]).filter((v): v is number => v != null);
  const raw = Math.max(1, ...vals) * 1.05;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const max = [1, 1.2, 1.6, 2, 2.4, 3, 4, 5, 6, 8, 10].map((m) => m * mag).find((m) => m >= raw)!;
  const fcMax = Math.max(1, ...pts.map((p) => p.fc));
  const step = (W - L - R) / pts.length;
  const x = (i: number) => L + step * (i + 0.5);
  const y = (v: number) => T + (plotB - T) * (1 - v / max);
  const line = (k: "med" | "mean") => {
    let d = "";
    let pen = false;
    pts.forEach((p, i) => {
      const v = p[k];
      if (v == null) {
        pen = false;
        return;
      }
      d += (pen ? "L" : "M") + x(i).toFixed(1) + "," + y(v).toFixed(1);
      pen = true;
    });
    return d;
  };
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((t) => max * t);
  const every = pts.length > 12 ? 2 : 1;
  const hp = hover == null ? null : pts[hover];

  // The tip sits beside the guide, flipped left when it would overflow.
  useLayoutEffect(() => {
    const chart = chartRef.current;
    const tip = tipRef.current;
    if (hover == null || !chart || !tip) return;
    const sx = SW / W;
    const left = x(hover) * sx + 12;
    tip.style.left = (left + tip.offsetWidth > SW ? x(hover) * sx - tip.offsetWidth - 12 : left) + "px";
    tip.style.top = "8px";
  });

  return (
    <div className="tr-chart" ref={chartRef}>
      <svg viewBox={`0 0 ${W} ${H}`} width={SW} height={SH} role="img" aria-label="Cost per finished change by week">
        <g className="grid">
          {ticks.map((t) => (
            <line key={t} x1={L} x2={W - R} y1={y(t)} y2={y(t)} />
          ))}
        </g>
        <g className="axis">
          {ticks.map((t) => (
            <text key={t} x={L - 6} y={y(t) + 4} textAnchor="end">
              ${Math.round(t)}
            </text>
          ))}
          {pts.map((p, i) =>
            i % every ? null : (
              <text key={p.w} x={x(i)} y={H - 8} textAnchor="middle">
                {wkLabel(p.w)}
              </text>
            ),
          )}
        </g>
        {pts.map((p, i) => {
          const bh = (FCH * p.fc) / fcMax;
          return <rect key={p.w} className="fc" x={x(i) - step * 0.3} y={H - B - bh} width={step * 0.6} height={bh} />;
        })}
        <line className="guide" y1={T} y2={H - B} x1={hover == null ? -10 : x(hover)} x2={hover == null ? -10 : x(hover)} />
        <path className="mean" d={line("mean")} />
        <path className="median" d={line("med")} />
        {pts.map((p, i) => (p.med == null ? null : <circle key={p.w} className="pt" cx={x(i)} cy={y(p.med)} r={3} />))}
        {pts.map((p, i) => (
          <rect
            key={p.w}
            className="hit"
            data-testid={"trend-week-" + p.w}
            x={L + step * i}
            y={T}
            width={step}
            height={H - B - T}
            onMouseEnter={() => flushSync(() => setHover(i))}
            onMouseLeave={() => flushSync(() => setHover(null))}
          />
        ))}
      </svg>
      <div className="tr-tip" ref={tipRef} style={hp ? { display: "block" } : undefined}>
        {hp && (
          <>
            <b>Week of {wkLabel(hp.w)}</b>
            {hp.n ? `${hp.n} ${hp.n === 1 ? "change" : "changes"} · median ${formatUsdCompact(hp.med!)} · mean ${formatUsdCompact(hp.mean!)}` : "no finished changes"}
            <br />
            {hp.fc} flow changes landed
          </>
        )}
      </div>
    </div>
  );
}

export function PerChangeSpend({ lead, filters: f, window: win, set }: { lead: ReactNode; filters: SpendFilters; window: ReturnType<typeof weekWindowFor>; set: (patch: Partial<SpendFilters>) => void }) {
  const state = useStatsView<TrendChange[]>("trend", { from: win.from, to: win.to });
  const ready = state.status === "ready" && state.data.recorded && !state.data.unmeasured;

  const inWin = ready ? state.data.rows.filter((c) => win.weeks.includes(c.week)) : [];
  const cmds = [...new Set(inWin.map((c) => c.command))];
  const byCmd = inWin.filter((c) => c.command === f.command);
  const projCounts = new Map<string, number>();
  for (const c of byCmd) projCounts.set(c.projectKey, (projCounts.get(c.projectKey) ?? 0) + 1);
  const rows = byCmd.filter((c) => f.project === null || c.projectKey === f.project);
  const offDefaults = f.period !== DEFAULT_FILTERS.period || f.command !== DEFAULT_FILTERS.command || f.project !== null;

  const pts: Point[] = win.weeks.map((w) => {
    const cs = rows.filter((c) => c.week === w).map((c) => c.costUsd);
    const fc = inWin.filter((c) => c.week === w && projectLabel(c.projectKey) === "agents").length;
    return { w, n: cs.length, med: median(cs), mean: mean(cs), total: sum(cs), fc };
  });
  const half = win.weeks.length / 2;
  const firstMed = median(rows.filter((c) => win.weeks.indexOf(c.week) < half).map((c) => c.costUsd));
  const lastMed = median(rows.filter((c) => win.weeks.indexOf(c.week) >= half).map((c) => c.costUsd));
  const fcTotal = sum(pts.map((p) => p.fc));

  return (
    <>
      <div className="lb-fbar" role="toolbar" aria-label="Filters">
        {lead}
        <ChipGroup name="Command">
          {cmds.map((c) => (
            <Chip key={c} on={f.command === c} onClick={() => set({ command: c, project: null })}>
              {c}
              <span className="lb-c">{inWin.filter((x) => x.command === c).length}</span>
            </Chip>
          ))}
        </ChipGroup>
        <ProjectChips listed={[...projCounts].map(([key, count]) => ({ key, count }))} selected={f.project} onSelect={(project) => set({ project })} />
        {offDefaults && (
          <button type="button" className="lb-fclear" onClick={() => set({ period: DEFAULT_FILTERS.period, command: DEFAULT_FILTERS.command, project: null })}>
            Clear filters
          </button>
        )}
      </div>
      {!ready ? (
        <QueryState title="Cost per finished change, by week" state={state} />
      ) : (
        <>
          <div className="tr-tiles">
            <div className="lb-tile static tr-tile">
              <span className="lb-lbl">Median per change</span>
              <span className="lb-val">{lastMed == null ? "—" : formatUsdCompact(lastMed)}</span>
              <span className="tr-note">
                last {half} weeks · <Delta cur={lastMed} prev={firstMed} /> vs the {half} weeks before
              </span>
            </div>
            <div className="lb-tile static tr-tile">
              <span className="lb-lbl">Changes finished</span>
              <span className="lb-val">{rows.length.toLocaleString("en-US")}</span>
              <span className="tr-note">{formatUsdCompact(sum(rows.map((r) => r.costUsd)))} spent on them</span>
            </div>
            <div className="lb-tile static tr-tile">
              <span className="lb-lbl">Flow changes landed</span>
              <span className="lb-val">{fcTotal}</span>
              <span className="tr-note">changes finished in agents, every command</span>
            </div>
          </div>
          <div className="tr-row">
            <div className="lb-panel tr-chartpanel">
              <div className="lb-panel-h">
                <span>Cost per finished change, by week</span>
                <span className="lb-panel-note">{`${f.command}${f.project ? " · " + projectLabel(f.project) : ""}`}</span>
              </div>
              <div className="lb-panel-b">
                <div className="tr-legend">
                  <span>
                    <i></i>Median
                  </span>
                  <span>
                    <i className="mean"></i>Mean
                  </span>
                  <span>
                    <i className="fc"></i>Flow changes landed
                  </span>
                </div>
                <Chart pts={pts} />
              </div>
            </div>
            <div className="lb-panel tr-byweek">
              <div className="lb-panel-h">
                <span>By week</span>
                <span className="lb-panel-note">weeks start Wednesday 00:00 UTC</span>
              </div>
              <div className="lb-scroll">
                {!rows.length ? (
                  <div className="tr-empty">No finished changes in this period.</div>
                ) : (
                  <table className="lb-table">
                    <thead>
                      <tr>
                        <th>Week</th>
                        <th className="r">Changes</th>
                        <th className="r">Median</th>
                        <th className="r">vs previous week</th>
                        <th className="r">Mean</th>
                        <th className="r">Spend</th>
                        <th className="r">Flow changes</th>
                      </tr>
                    </thead>
                    <tbody>
                      {pts
                        .map((p, i) => (
                          <tr key={p.w}>
                            <td>
                              {wkLabel(p.w)}
                              {i === pts.length - 1 && (
                                <>
                                  {" "}
                                  <span className="lb-muted">so far</span>
                                </>
                              )}
                            </td>
                            <td className="r">{p.n}</td>
                            <td className="r">{p.med == null ? "—" : formatUsdCompact(p.med)}</td>
                            <td className="r">
                              <Delta cur={p.med} prev={i > 0 ? pts[i - 1].med : null} />
                            </td>
                            <td className="r">{p.mean == null ? "—" : formatUsdCompact(p.mean)}</td>
                            <td className="r">{p.n ? formatUsdCompact(p.total) : "—"}</td>
                            <td className="r">{p.fc}</td>
                          </tr>
                        ))
                        .reverse()}
                    </tbody>
                  </table>
                )}
              </div>
            </div>
          </div>
        </>
      )}
    </>
  );
}
