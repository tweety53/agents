// Confidence -- the plan check's confidence that each plan runs as written (KAN-1130), as a
// summary to decide from at a glance: four tiles (plans scored, their average, how many wait for a
// decision, how many are low), the decision queue -- the plans to review, lowest score first, one
// line each with the top gap, approved or declined in place -- the decided plans folded away, and
// the average score by week. Planning estimates only: an implement row never shows. One endpoint;
// a decision refetches it.
import { useEffect, useState } from "react";
import { fetchConfidenceSummary, reviewConfidenceEstimate, type ConfidenceRow, type ConfidenceSummary, type ConfidenceStatus } from "../api";

const LOW = 70;

/** A gap as a human reads it: the plan check's bold markers dropped. */
const plain = (g: string) => g.replace(/\*\*/g, "");

const DISPOSITION: Record<string, string> = {
  raised: "the gaps were closed in the plan",
  later: "the gaps were left for later",
};

function Bar({ score }: { score: number }) {
  return (
    <span className="cf-score">
      <span className="cf-bar" aria-hidden="true">
        <span className={score < LOW ? "low" : undefined} style={{ width: `${score}%` }} />
      </span>
      <span className="lb-num">{score}%</span>
    </span>
  );
}

function Tile({ label, value, tone }: { label: string; value: string; tone?: string }) {
  return (
    <div className="lb-tile static" aria-label={label}>
      <span className="lb-lbl">{label}</span>
      <span className={tone ? `lb-val ${tone}` : "lb-val"}>{value}</span>
    </div>
  );
}

function QueueRow({ row, onDecide }: { row: ConfidenceRow; onDecide: (to: ConfidenceStatus, reason: string) => void }) {
  const [open, setOpen] = useState(false);
  const [declining, setDeclining] = useState(false);
  const [reason, setReason] = useState("");
  const top = row.gaps[0] ? plain(row.gaps[0]) : "";
  return (
    <li className="cf-row" data-testid="queue-row">
      <div className="cf-line">
        <span className="cf-change" title={`${row.project}/${row.change}`}>
          {row.change}
        </span>
        <Bar score={row.score} />
        <span className="cf-gap" title={top}>
          {top}
        </span>
        <button type="button" className="cf-more" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "less" : "more"}
        </button>
        {row.disposition && (
          <span className="sr-pill" title={DISPOSITION[row.disposition]}>
            {row.disposition}
          </span>
        )}
        <button type="button" className="sr-approve cf-btn" onClick={() => onDecide("approved", "")}>
          Approve
        </button>
        <button type="button" className="sr-decline cf-btn" aria-pressed={declining} onClick={() => setDeclining(!declining)}>
          Decline
        </button>
      </div>
      {declining && (
        <form
          className="cf-decline"
          onSubmit={(e) => {
            e.preventDefault();
            onDecide("declined", reason.trim());
          }}
        >
          <input aria-label="Reason" placeholder="Reason (optional)" value={reason} onChange={(e) => setReason(e.target.value)} autoFocus />
          <button type="submit" className="sr-decline cf-btn">
            Confirm decline
          </button>
        </form>
      )}
      {open && (
        <div className="cf-detail">
          <ul className="sr-list">
            {row.gaps.map((g, i) => (
              <li key={i}>{plain(g)}</li>
            ))}
          </ul>
          <span className="sr-meta">
            {row.tags.map((t) => (
              <code key={t} className="sr-theme">
                {t}
              </code>
            ))}
            <span className="lb-muted">{row.recordedAt.slice(0, 10)}</span>
          </span>
        </div>
      )}
    </li>
  );
}

function Weeks({ weeks }: { weeks: ConfidenceSummary["weeks"] }) {
  return (
    <div className="cf-weeks" role="img" aria-label="Average plan score by week">
      {weeks.map((w) => (
        <div key={w.week} className="cf-week" data-testid="week" title={w.average === null ? `week of ${w.week}: no plan scored` : `week of ${w.week}: ${w.plans} ${w.plans === 1 ? "plan" : "plans"}, average ${w.average}%`}>
          <span className="cf-week-v lb-num">{w.average === null ? "—" : `${w.average}%`}</span>
          <span className="cf-week-track">
            {w.average !== null && <span className={w.average < LOW ? "low" : undefined} style={{ height: `${w.average}%` }} />}
          </span>
          <span className="cf-week-l lb-muted">{w.week.slice(5)}</span>
        </div>
      ))}
    </div>
  );
}

export function Confidence() {
  const [data, setData] = useState<ConfidenceSummary | null>(null);
  const [error, setError] = useState("");
  const [failed, setFailed] = useState("");
  const [reload, setReload] = useState(0);
  const [showDecided, setShowDecided] = useState(false);

  // The page on screen; a decision made here refetches it.
  useEffect(() => {
    let live = true;
    fetchConfidenceSummary().then(
      (d) => {
        if (!live) return;
        setError("");
        setData(d);
      },
      (e: unknown) => live && setError(e instanceof Error ? e.message : String(e)),
    );
    return () => {
      live = false;
    };
  }, [reload]);

  const decide = (row: ConfidenceRow, to: ConfidenceStatus, reason: string) =>
    reviewConfidenceEstimate(row.project, row.id, to, reason).then(
      () => {
        setFailed("");
        setReload((n) => n + 1);
      },
      (err: unknown) => setFailed(err instanceof Error ? err.message : String(err)),
    );

  const queue = (data?.queue ?? []).filter((r) => r.stage === "plan");
  const decided = (data?.decided ?? []).filter((r) => r.stage === "plan");

  return (
    <section aria-label="Confidence" className="dashboard lb">
      <div>
        <h2>Confidence</h2>
        <p className="lb-sub">How sure the plan check was that each plan runs as written, and the plans waiting for your decision.</p>
      </div>
      {error && <p className="sr-err">{error}</p>}
      {failed && <p className="sr-err">Could not save: {failed}</p>}
      {!data && !error && <p className="lb-muted">Loading…</p>}
      {data && (
        <>
          <div className="lb-strip">
            <Tile label="Plans scored" value={String(data.scored)} />
            <Tile label="Average score" value={data.average === null ? "—" : `${data.average}%`} />
            <Tile label="To review" value={String(data.toReview)} tone={data.toReview ? "cf-warn" : undefined} />
            <Tile label={`Low (<${LOW}%)`} value={String(data.low)} tone={data.low ? "cf-bad" : undefined} />
          </div>

          <section className="lb-panel" aria-label="Needs your decision">
            <div className="lb-panel-h">
              <span>Needs your decision ({data.toReview})</span>
              <span className="lb-panel-note">
                {data.toReview > queue.length ? `lowest ${queue.length} of ${data.toReview}, ` : ""}lowest score first
              </span>
            </div>
            {queue.length === 0 ? (
              <div className="sl-empty">Nothing waiting for a decision.</div>
            ) : (
              <ul className="cf-list">
                {queue.map((r) => (
                  <QueueRow key={r.id} row={r} onDecide={(to, reason) => void decide(r, to, reason)} />
                ))}
              </ul>
            )}
          </section>

          <section className="lb-panel" aria-label="Decided">
            <button type="button" className="lb-panel-h cf-toggle" aria-expanded={showDecided} onClick={() => setShowDecided(!showDecided)}>
              <span>
                {showDecided ? "▾" : "▸"} Decided ({data.decidedTotal})
              </span>
              <span className="lb-panel-note">{data.decidedTotal > decided.length ? `newest ${decided.length} of ${data.decidedTotal}` : "newest first"}</span>
            </button>
            {showDecided &&
              (decided.length === 0 ? (
                <div className="sl-empty">Nothing decided yet.</div>
              ) : (
                <ul className="cf-list">
                  {decided.map((r) => (
                    <li key={r.id} className="cf-row" data-testid="decided-row">
                      <div className="cf-line">
                        <span className={`lb-pill cf-${r.reviewStatus}`}>{r.reviewStatus}</span>
                        <span className="cf-change" title={`${r.project}/${r.change}`}>
                          {r.change}
                        </span>
                        <Bar score={r.score} />
                        <span className={r.reason ? "cf-gap" : "cf-gap lb-muted"} title={r.reason}>
                          {r.reason || "no reason given"}
                        </span>
                        <span className="lb-muted lb-num">{r.recordedAt.slice(0, 10)}</span>
                      </div>
                    </li>
                  ))}
                </ul>
              ))}
          </section>

          <section className="lb-panel" aria-label="Score by week">
            <div className="lb-panel-h">
              <span>Score by week</span>
              <span className="lb-panel-note">average plan score, last {data.weeks.length} weeks</span>
            </div>
            <div className="lb-panel-b">
              <Weeks weeks={data.weeks} />
            </div>
          </section>
        </>
      )}
    </section>
  );
}
