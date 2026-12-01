// The run's latest recorded decision, one line per role: the model and
// effort the run gave it, the decision's reason on hover. A plan-check
// decision names no model: each line shows the pair the run's own dispatch for that point was given
// (matched by its key), else the pair the decision names for it, else "not run yet", with the decision's
// reason beneath it.

import type { ConfidenceRow, RecordDispatch } from "../api";

// Older rows hold `pairs` as prose rather than a list; this panel ignores those.
type Override = { to?: string; pairs?: unknown; instruction?: string };

type Pick = { model?: string; effort?: string; pair?: string; reason?: string; slots?: string[]; bundles?: number[]; tasks?: string[] };

/** A recorded decision, as `flow record decision` stores it; only the fields this panel reads. */
export interface Decision {
  class?: string;
  execution?: string;
  implementer?: Pick;
  groups?: Pick[];
  fixer?: Pick;
  /** A plan-check decision lists its review bundles; an older one nests them under dispatches. */
  panel?: Pick[] | { dispatches?: Pick[]; rerun_dispatch?: Pick };
  visual?: { verify?: string; reason?: string };
  extra_dispatch?: Pick;
  extra_dispatch_mutation?: Pick;
  /** An array of Override; legacy rows hold an object, which this panel ignores. */
  overrides?: unknown;
}

type Line = { role: string; model: string; reason?: string; prose?: boolean; pct?: string; why?: string };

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

/** The pairs of the implementer dispatches whose key `task-<ids>-implementer` names any task of a group: the run may bundle the plan's groups together or split them. */
function implemented(dispatches: RecordDispatch[], ids: string[]): string {
  const latest = new Map<string, RecordDispatch>();
  for (const d of dispatches) {
    const m = d.key ? /^task-(\d+(?:[+-]\d+)*)-implementer$/.exec(d.key) : null;
    if (!m || !m[1].split(/[+-]/).some((i) => ids.includes(i))) continue;
    const have = latest.get(d.key!);
    if (!have || Date.parse(d.startedAt) > Date.parse(have.startedAt)) latest.set(d.key!, d);
  }
  return latest.size ? [...new Set([...latest.values()].map(pairOf))].join(" / ") : "not run yet";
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

/** The lowest estimate an implementer filed for any task of a group; none when it filed none. */
const confidenceOf = (rows: ConfidenceRow[], ids: string[]): { pct: string; why: string } | undefined => {
  const hit = rows.filter((r) => r.stage === "implement" && (r.task ?? "").split("+").some((t) => ids.includes(t)));
  if (hit.length === 0) return undefined;
  const low = hit.reduce((a, b) => (b.score < a.score ? b : a));
  return { pct: `${low.score}%`, why: low.gaps.join("\n") };
};

function lines(d: Decision, dispatches: RecordDispatch[], confidence: ConfidenceRow[]): Line[] {
  const review = (p: Pick | undefined): Line[] => {
    // A multi-repository change dispatches each slot per repo: `panel-<round>-<slots>-<repo>`.
    return pick(`Review: ${p?.slots?.join(", ") ?? ""}`, p, reviewed(dispatches, p?.slots ?? []));
  };
  // An override names its pair as "<model>/<agent definition>", the definition ending in its effort.
  const overrides = (Array.isArray(d.overrides) ? (d.overrides as Override[]) : []).flatMap((o) => {
    return (Array.isArray(o.pairs) ? o.pairs : []).map((role) => ({ role: role[0].toUpperCase() + role.slice(1), model: named(o.to ?? ""), reason: o.instruction }));
  });
  const implementers = d.groups?.length
    ? d.groups.flatMap((g) =>
        ((ids) => pick(`${ids.length > 1 ? "Tasks" : "Task"} ${ids.join(", ")}`, g, implemented(dispatches, ids)).map((l) => ({ ...l, ...confidenceOf(confidence, ids) })))(
          g.tasks ?? (g.bundles ?? []).map(String),
        ),
      )
    : pick("Implementer", d.implementer);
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

/** `confidence` is the change's estimates (KAN-1130): a group that filed one shows its percentage beside its pair. */
export function DecisionsPanel({ decision, dispatches = [], confidence = [], versionOf = (m) => m }: { decision: Decision; dispatches?: RecordDispatch[]; confidence?: ConfidenceRow[]; versionOf?: (model: string) => string }) {
  return (
    <section className="lb-panel" aria-label="Decisions">
      <div className="lb-panel-h">
        <span>Decisions</span>
        {decision.class && <span className="lb-panel-note">{[decision.class, decision.execution].filter(Boolean).join(" · ")}</span>}
      </div>
      <div className="lb-panel-b lb-decisions">
        {lines(decision, dispatches, confidence).map((l, i) => (
          <div key={i} className={l.prose ? "lb-decision lb-decision-prose" : "lb-decision"} data-testid="decision-row" title={l.prose ? undefined : l.reason}>
            <span className="lb-decision-head">
              <span className="lb-n">{l.role}</span>
              <span className={l.model === "not run yet" ? "lb-muted r" : "r"}>
                {versioned(l.model, versionOf)}
                {l.pct !== undefined && (
                  <>
                    {" · "}
                    <span className="lb-num" data-testid="decision-confidence" title={l.why || undefined}>{l.pct}</span>
                  </>
                )}
              </span>
            </span>
            {l.prose && <span className="lb-decision-why">{l.reason}</span>}
          </div>
        ))}
      </div>
    </section>
  );
}
