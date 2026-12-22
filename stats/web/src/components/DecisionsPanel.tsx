// The run's latest recorded decision, one compact line per role: the model and
// effort the run gave it, the decision's reason (or a task's title) on hover. A plan-check
// decision names no model: each line shows the pair the run's own dispatch for that point was given
// (matched by its key), else the pair the decision names for it, else "not run yet".

import { useState } from "react";
import type { RecordDispatch } from "../api";

// Older rows hold `pairs` as prose rather than a list; this panel ignores those.
type Override = { to?: string; pairs?: unknown; instruction?: string };

type Pick = { model?: string; effort?: string; pair?: string; reason?: string; slots?: string[] };

/** A recorded decision, as `flow record decision` stores it; only the fields this panel reads. */
export interface Decision {
  class?: string;
  execution?: string;
  implementer?: Pick;
  fixer?: Pick;
  /** A plan-check decision lists its review bundles; an older one nests them under dispatches. */
  panel?: Pick[] | { dispatches?: Pick[]; rerun_dispatch?: Pick };
  visual?: { verify?: string; reason?: string };
  extra_dispatch?: Pick;
  extra_dispatch_mutation?: Pick;
  /** A plan-check decision lists every planned task. */
  tasks?: { id: string }[];
  /** An array of Override; legacy rows hold an object, which this panel ignores. */
  overrides?: unknown;
}

type Line = { role: string; model: string; reason?: string; prose?: boolean; why?: string };

const pairOf = (d: RecordDispatch) => (d.effort && d.effort !== "default" ? `${d.model} · ${d.effort}` : d.model);

const byStart = (a: RecordDispatch, b: RecordDispatch) => Date.parse(a.startedAt) - Date.parse(b.startedAt);

/** The row text for points' dispatches, one list per point: each point's ORIGINAL (earliest) dispatch is its main pair and never
 * replaced by a later fix, re-run, redo or later-round dispatch; the latest later one is its rerun pair. With no re-run the bare
 * pair(s), else "<main> (main) / <rerun> (rerun)"; "not run yet" when none ran. */
function pairsOf(points: RecordDispatch[][]): string {
  const ran = points.filter((p) => p.length).map((p) => [...p].sort(byStart));
  if (!ran.length) return "not run yet";
  const mains = [...new Set(ran.map((p) => pairOf(p[0])))];
  const reruns = [...new Set(ran.filter((p) => p.length > 1).map((p) => pairOf(p[p.length - 1])))];
  if (!reruns.length) return mains.join(" / ");
  return [...mains.map((m) => `${m} (main)`), ...reruns.map((r) => `${r} (rerun)`)].join(" / ");
}

/** The pairs of the dispatches whose key `want` accepts (one point): the earliest as main, the latest later one as rerun. */
function decided(dispatches: RecordDispatch[], want: (key: string) => boolean): string {
  return pairsOf([dispatches.filter((x) => x.key && want(x.key))]);
}

/** The current reviewer that runs for a retired slot a decision still names (skills/flow/review-panel.md). */
const REPLACED_BY: Record<string, string> = {
  mutation: "test-proof",
  "test-sanity": "test-proof",
  principles: "primary",
  performance: "primary",
  "failure-modes": "primary",
  security: "primary",
};

/** The pairs of the dispatches that covered any of a review's slots, one point per slot group the run dispatched (the run may regroup the slots the plan listed; a repo suffix keeps its own group). A group's `panel-<round>-<slots>` dispatch is its main; its `-rerun` keys and later-round panels of the same slots are the rerun. A retired slot with no dispatch of its own reads its replacement's. "not run yet" when none ran. */
function reviewed(dispatches: RecordDispatch[], slots: string[]): string {
  const covering = (s: string) => new RegExp(`^panel-\\d+-(?:[^+]+\\+)*${escapeRe(s)}(?:\\+|-[a-z0-9-]+$|$)`);
  const covers = slots.map((s) => {
    const own = covering(s);
    const ran = dispatches.some((d) => d.key && own.test(d.key));
    return ran || !REPLACED_BY[s] ? own : covering(REPLACED_BY[s]);
  });
  const groups = new Map<string, RecordDispatch[]>();
  for (const d of dispatches) {
    if (!d.key || !covers.some((re) => re.test(d.key!))) continue;
    const group = d.key.replace(/^panel-\d+-/, "").replace(/-rerun(?=-|$)/, "");
    groups.set(group, [...(groups.get(group) ?? []), d]);
  }
  return pairsOf([...groups.values()]);
}

/** One line per planned task -- the decision's own, plus any task the run dispatched an implementer for that it does not list -- in task order: the task's first implementer dispatch's pair (key `task-<id>-implementer`, or a bare `task-<id>` under the implementer role) as main, a later one as rerun, else "not run yet", with the task's title beneath. */
function implemented(dispatches: RecordDispatch[], planned: { id: string }[], titles: Map<string, string>): Line[] {
  const all = new Map<number, RecordDispatch[]>();
  for (const d of dispatches) {
    const m = d.key ? (/^task-(\d+)-implementer$/.exec(d.key) ?? (d.role === "implementer" ? /^task-(\d+)$/.exec(d.key) : null)) : null;
    if (!m) continue;
    all.set(Number(m[1]), [...(all.get(Number(m[1])) ?? []), d]);
  }
  const ids = [...new Set([...planned.map((t) => Number(t.id)).filter(Number.isFinite), ...all.keys()])].sort((a, b) => a - b);
  return ids.map((id) => {
    const title = titles.get(String(id));
    return { role: `Task ${id}`, model: pairsOf([all.get(id) ?? []]), reason: title };
  });
}

/** A decided "<model>/<agent definition>" pair as "model · effort": the effort after an `@`
 * (flow-planner@xhigh, Explore@low), else the definition's last `-` segment (flow-low). */
const named = (pair: string) => {
  const [model, agent] = pair.split("/");
  return `${model} · ${agent?.split("@")[1] ?? agent?.split("-").at(-1)}`;
};

const pick = (role: string, p: Pick | undefined, run?: string): Line[] =>
  p?.model
    ? [{ role, model: p.effort ? `${p.model} · ${p.effort}` : p.model, reason: p.reason }]
    : p?.reason
      ? [{ role, model: p.pair && run === "not run yet" ? named(p.pair) : (run ?? ""), reason: p.reason }]
      : [];

const escapeRe = (x: string) => x.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

function lines(d: Decision, dispatches: RecordDispatch[], titles: Map<string, string>): Line[] {
  const review = (p: Pick | undefined): Line[] => {
    // A multi-repository change dispatches each slot per repo: `panel-<round>-<slots>-<repo>`.
    return pick(`Review: ${p?.slots?.join(", ") ?? ""}`, p, reviewed(dispatches, p?.slots ?? []));
  };
  // An override names its pair as "<model>/<agent definition>", the definition ending in its effort.
  const overrides = (Array.isArray(d.overrides) ? (d.overrides as Override[]) : []).flatMap((o) => {
    return (Array.isArray(o.pairs) ? o.pairs : []).map((role) => ({ role: role[0].toUpperCase() + role.slice(1), model: named(o.to ?? ""), reason: o.instruction }));
  });
  const tasks = implemented(dispatches, d.tasks ?? [], titles);
  const implementers = tasks.length ? tasks : pick("Implementer", d.implementer);
  return [
    ...overrides,
    ...implementers,
    ...pick("Fixer", d.fixer),
    ...(Array.isArray(d.panel) ? d.panel : (d.panel?.dispatches ?? [])).flatMap(review),
    ...pick("Review re-run", Array.isArray(d.panel) ? undefined : d.panel?.rerun_dispatch),
    ...review(d.extra_dispatch),
    ...review(d.extra_dispatch_mutation),
    ...(d.visual?.verify ? pick(`Visual check: ${d.visual.verify}`, { reason: d.visual.reason ?? "" }, decided(dispatches, (k) => /^visual-verify(?:-|$)/.test(k))) : []),
  ];
}

/** Each model of a line's "model · effort (main) / model · effort (rerun)" as `versionOf` names it; "not run yet" matches nothing. */
const versioned = (pairs: string, versionOf: (model: string) => string) => pairs.replace(/(^| \/ )(\S+)(?= · | \/ | \(|$)/g, (_, sep, model) => sep + versionOf(model));

export function DecisionsPanel({ decision, dispatches = [], versionOf = (m) => m, titles = new Map() }: { decision: Decision; dispatches?: RecordDispatch[]; versionOf?: (model: string) => string; titles?: Map<string, string> }) {
  const [open, setOpen] = useState(false);
  const rows = lines(decision, dispatches, titles);
  return (
    <section className="lb-panel" aria-label="Decisions">
      <div className="lb-panel-h">
        <span>Decisions</span>
        {decision.class && <span className="lb-panel-note">{[decision.class, decision.execution].filter(Boolean).join(" · ")}</span>}
        <button type="button" className="lb-plan-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "Hide" : `Show ${rows.length}`}
        </button>
      </div>
      {open && (
        <div className="lb-panel-b lb-decisions">
          {rows.map((l, i) => (
            <div key={i} className="lb-decision" data-testid="decision-row" title={l.reason}>
              <span className="lb-n">{l.role}</span>
              <span className={l.model === "not run yet" ? "lb-muted r" : "r"}>{versioned(l.model, versionOf)}</span>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
