// The run view's plan cards: the change's steps, a plan's tasks and an interactive session's requests.
import { useState } from "react";
import type { ChangeStep, PlanTask } from "../../api";
import { LATEST_ROWS, STEP_CLASS, STEP_MARK, TASK_MARK, doneOf, latestTasks, requestLook, uniqueKeys } from "../../lib/runDetail";

/** Derived abstract step list from flowd, rendered above the Tasks/Requests panel. */
export function StepsPanel({ steps, order }: { steps: ChangeStep[]; order: number }) {
  const done = steps.filter((s) => s.status === "done" || s.status === "skipped").length;
  const stepKeys = uniqueKeys(steps.map((s) => String(s.id)));
  return (
    <section className="lb-panel lb-tasks-panel lb-steps-panel" aria-label="Steps" style={{ order }}>
      <div className="lb-panel-h">
        <span>Steps</span>
        <span className="lb-panel-note">
          {done}/{steps.length}
        </span>
      </div>
      <ul className="lb-tasks">
        {steps.map((s, i) => (
          <li key={stepKeys[i]} className={STEP_CLASS[s.status]} aria-current={s.status === "in_progress" ? "step" : undefined}>
            <span className="lb-task-mark">{STEP_MARK[s.status]}</span> {s.title}
            {s.detail && <span className="lb-step-detail">({s.detail})</span>}
          </li>
        ))}
      </ul>
    </section>
  );
}

/** A header toggle between a plan's latest rows and all of them; absent when the plan fits the latest rows. */
function PlanToggle({ total, all, onToggle }: { total: number; all: boolean; onToggle: () => void }) {
  if (total <= LATEST_ROWS) return null;
  return (
    <button type="button" className="lb-plan-toggle" aria-expanded={all} onClick={onToggle}>
      {all ? "Show latest" : `Show all ${total}`}
    </button>
  );
}

/** The change's plan as its own card, collapsed to its latest rows until expanded. */
export function TasksPanel({ tasks, current, order }: { tasks: PlanTask[]; current: number[]; order: number }) {
  const [all, setAll] = useState(false);
  const shown = all ? tasks : latestTasks(tasks, (t) => current.includes(t.n));
  return (
    <section className="lb-panel lb-tasks-panel" aria-label="Tasks" style={{ order }}>
      <div className="lb-panel-h">
        <span>Tasks</span>
        <span className="lb-panel-note">{doneOf(tasks)}</span>
        <PlanToggle total={tasks.length} all={all} onToggle={() => setAll(!all)} />
      </div>
      <TaskList tasks={shown} current={current} />
    </section>
  );
}

/** A plan's tasks, each marked done, in progress or pending. */
function TaskList({ tasks, current }: { tasks: PlanTask[]; current: number[] }) {
  const keys = uniqueKeys(tasks.map((t) => String(t.n)));
  return (
    <ul className="lb-tasks">
      {tasks.map((t, i) =>
        current.includes(t.n) ? (
          <li key={keys[i]} className="current" aria-current="step">
            <span className="lb-task-mark">●</span> {t.n}. {t.title}
          </li>
        ) : (
          <li key={keys[i]} className={t.state.replace(" ", "-")}>
            <span className="lb-task-mark">{TASK_MARK[t.state]}</span> {t.n}. {t.title}
          </li>
        ),
      )}
    </ul>
  );
}

/** An interactive session's requests in the Tasks slot (KAN-1061): each with its mark, its short commit or outcome, and its brainstorm reason under it. */
export function RequestsPanel({ tasks, order }: { tasks: PlanTask[]; order: number }) {
  const [all, setAll] = useState(false);
  const shown = all ? tasks : latestTasks(tasks, (t) => t.state === "in progress");
  const keys = uniqueKeys(shown.map((t) => String(t.n)));
  return (
    <section className="lb-panel lb-tasks-panel" aria-label="Requests" style={{ order }}>
      <div className="lb-panel-h">
        <span>Requests</span>
        <span className="lb-panel-note">{doneOf(tasks)}</span>
        <PlanToggle total={tasks.length} all={all} onToggle={() => setAll(!all)} />
      </div>
      <ul className="lb-reqs">
        {shown.map((t, i) => {
          const { cls, mark } = requestLook(t);
          return (
            <li key={keys[i]} className={cls} aria-current={cls === "current" ? "step" : undefined}>
              <span className="m">{mark}</span>
              <span className="t">
                {t.n}. {t.title}
              </span>
              {cls === "landed" ? (
                <span className="lb-num">{t.commit}</span>
              ) : cls === "queued" ? (
                <span className="lb-muted">queued</span>
              ) : (
                <span>{cls === "current" ? "" : cls}</span>
              )}
              {t.reason && <span className="why">brainstormed — {t.reason}</span>}
              {t.outcome === "dropped" && t.dropReason && <span className="why">{t.dropReason}</span>}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
