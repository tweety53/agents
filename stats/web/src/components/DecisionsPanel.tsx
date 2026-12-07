// The run's latest recorded decision, one line per role: the model and
// effort the run gave it, the decision's reason on hover. A plan-check
// decision names no model: each line shows the pair the run's own dispatch for that point was given
// (matched by its key), else the pair the decision names for it, else "not run yet", with the decision's
// reason beneath it.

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

/** The pair of the latest dispatch whose key `want` accepts, "not run yet" when none ran. */
function decided(dispatches: RecordDispatch[], want: (key: string) => boolean): string {
  const d = dispatches.filter((x) => x.key && want(x.key)).sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt))[0];
  return d ? pairOf(d) : "not run yet";
}

/** The pairs of the dispatches that covered any of a review's slots, one per slot group the run dispatched (the run may regroup the slots the plan listed), "not run yet" when none ran. */
function reviewed(dispatches: RecordDispatch[], slots: string[]): string {
  const covers = slots.map((s) => new RegExp(`^panel-\\d+-(?:[^+]+\\+)*${escapeRe(s)}(?:\\+|-[a-z0-9-]+$|$)`));
  const latest = new Map<string, RecordDispatch>();
  for (const d of dispatches) {
    if (!d.key || !covers.some((re) => re.test(d.key!))) continue;
    const group = d.key.replace(/^panel-\d+-/, "");
    const have = latest.get(group);
    if (!have || Date.parse(d.startedAt) > Date.parse(have.startedAt)) latest.set(group, d);
  }
  return latest.size ? [...new Set([...latest.values()].map(pairOf))].join(" / ") : "not run yet";
}

/** A pair-judge pick's reason alone: its "judge: "/"fallback: " label and trailing "(judge 6.9s, $0.0328)" spend dropped. */
const judged = (pick: string) => pick.replace(/^(?:judge|fallback): /, "").replace(/ \(judge [^)]*\)$/, "");

/** One line per planned task -- the decision's own, plus any task the run dispatched an implementer for that it does not list -- in task order: the latest implementer dispatch's pair (key `task-<id>-implementer`, or a bare `task-<id>` under the implementer role), else "not run yet", with the task's title beneath. */
function implemented(dispatches: RecordDispatch[], planned: { id: string }[], titles: Map<string, string>): Line[] {
  const latest = new Map<number, RecordDispatch>();
  for (const d of dispatches) {
    const m = d.key ? (/^task-(\d+)-implementer$/.exec(d.key) ?? (d.role === "implementer" ? /^task-(\d+)$/.exec(d.key) : null)) : null;
    if (!m) continue;
    const id = Number(m[1]);
    const have = latest.get(id);
    if (!have || Date.parse(d.startedAt) > Date.parse(have.startedAt)) latest.set(id, d);
  }
  const ids = [...new Set([...planned.map((t) => Number(t.id)).filter(Number.isFinite), ...latest.keys()])].sort((a, b) => a - b);
  return ids.map((id) => {
    const d = latest.get(id);
    const title = titles.get(String(id));
    return { role: `Task ${id}`, model: d ? pairOf(d) : "not run yet", reason: title, prose: !!title, why: d?.pairPick ? judged(d.pairPick) : undefined };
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
      ? [{ role, model: p.pair && run === "not run yet" ? named(p.pair) : (run ?? ""), reason: p.reason, prose: true }]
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

/** Each model of a line's "model · effort / model · effort" as `versionOf` names it; "not run yet" matches nothing. */
const versioned = (pairs: string, versionOf: (model: string) => string) => pairs.replace(/(^| \/ )(\S+)(?= · | \/ |$)/g, (_, sep, model) => sep + versionOf(model));

export function DecisionsPanel({ decision, dispatches = [], versionOf = (m) => m, titles = new Map() }: { decision: Decision; dispatches?: RecordDispatch[]; versionOf?: (model: string) => string; titles?: Map<string, string> }) {
  return (
    <section className="lb-panel" aria-label="Decisions">
      <div className="lb-panel-h">
        <span>Decisions</span>
        {decision.class && <span className="lb-panel-note">{[decision.class, decision.execution].filter(Boolean).join(" · ")}</span>}
      </div>
      <div className="lb-panel-b lb-decisions">
        {lines(decision, dispatches, titles).map((l, i) => (
          <div key={i} className={l.prose ? "lb-decision lb-decision-prose" : "lb-decision"} data-testid="decision-row" title={l.prose ? undefined : l.reason}>
            <span className="lb-decision-head">
              <span className="lb-n">{l.role}</span>
              <span className={l.model === "not run yet" ? "lb-muted r" : "r"}>
                {versioned(l.model, versionOf)}
              </span>
            </span>
            {l.prose && <span className="lb-decision-why">{l.reason}</span>}
            {l.why && <span className="lb-decision-why">{l.why}</span>}
          </div>
        ))}
      </div>
    </section>
  );
}
