// Plain words for what a running dispatch does, read from its dispatch key's
// documented shapes (task-, panel-, self-review-, pipeline-fix-, verify,
// visual-verify, graph-check-, explore-, fix-, test-fix-, minor-fix-, recommit-, designer-, triage-, agent-); a key matching none falls back to itself, a
// missing one to the role.
export function describeDispatch(key: string | undefined, role: string): string {
  if (!key) return role;
  // A stopped attempt's row (<key>-stopped-<seq>, kept beside its restart) reads as its key's work.
  const stopped = /^(.+)-stopped-\d+$/.exec(key);
  if (stopped) return `${describeDispatch(stopped[1], role)} (stopped)`;
  const after = (m: string | undefined) => (m ? ` after fix ${m}` : "");
  let m: RegExpExecArray | null;
  if ((m = /^tasks?-([\d+-]+)(?:-implementer(?:-fix-(\d+))?)?$/.exec(key)))
    return m[2] ? `Fixing review findings on ${taskWord(m[1])}, round ${m[2]}` : `Implementing ${taskWord(m[1])}`;
  if ((m = /^recommit-(\d+)-(\d+)$/.exec(key))) return `Re-committing task ${m[1]}, attempt ${m[2]}`;
  if ((m = /^tasks?-([\d+-]+)-reviewer(?:-fix-(\d+))?$/.exec(key))) return `Reviewing ${taskWord(m[1])}${after(m[2])}`;
  if ((m = /^panel-fix-(\d+)$/.exec(key))) return `Fixing code review findings, round ${m[1]}`;
  if ((m = /^minor-fix-(\d+)$/.exec(key))) return `Fixing minor review findings, round ${m[1]}`;
  if ((m = /^fix-(\d+)(?:-(?!implementer$|review$)(.+))?$/.exec(key)))
    return `Fixing defect, round ${m[1]}${m[2] ? ` · ${m[2]}` : ""}`;
  if ((m = /^fix-review-(\d+)$/.exec(key))) return `Reviewing fix round ${m[1]}`;
  if ((m = /^panel-(\d+)-(.+)$/.exec(key))) return `Code review round ${m[1]}: ${m[2].replace(/\+/g, ", ").replace(/-/g, " ")}`;
  if ((m = /^test-fix-(\d+)$/.exec(key))) return `Fixing test failures, round ${m[1]}`;
  if ((m = /^full-suite-fix-(\d+)$/.exec(key))) return `Fixing the full test suite, round ${m[1]}`;
  if ((m = /^runner-(\d+)$/.exec(key))) return `Running the tests, run ${m[1]}`;
  if (/^self-review-.+-pass$/.test(key)) return "Self-review: review pass";
  if ((m = /^self-review-.+-plan$/.exec(key))) return "Self-review: planning fixes";
  if ((m = /^self-review-.+-fix-g(\d+)$/.exec(key))) return `Self-review: fixing the plan, group ${m[1]}`;
  if ((m = /^self-review-.+-fix-v(\d+)$/.exec(key))) return `Self-review: verify fix round ${m[1]}`;
  if ((m = /^self-review-.+-fix(?:-r?(\d+))?$/.exec(key))) return m[1] ? `Self-review: fix round ${m[1]}` : "Self-review: fixing the plan";
  if ((m = /^self-review-.+-review-r?(\d+)$/.exec(key))) return `Self-review: review round ${m[1]}`;
  if ((m = /^pipeline-fix-(\d+)-(plan|fix|review)(?:-([gvr]?)(\d+))?$/.exec(key))) {
    const step = { plan: "planning", fix: "fixing", review: "reviewing" }[m[2] as "plan"];
    const unit = { g: "group", v: "verify fix round" }[m[3] as "g"] ?? "round";
    return `Pipeline fix ${m[1]}: ${step}${m[4] ? `, ${unit} ${m[4]}` : ""}`;
  }
  if (/^graph-check-\d+$/.test(key)) return "Checking the test graph";
  if ((m = /^qa-(\d+)$/.exec(key))) return `Running QA checklist, round ${m[1]}`;
  if ((m = /^visual-verify(?:-fix-(\d+))?(-full)?(?:-(.+))?$/.exec(key)))
    return `Checking the UI${m[2] ? " in full" : ""}${after(m[1])}${m[3] ? ` · ${m[3]}` : ""}`;
  if ((m = /^verify(?:-fix-(\d+))?(?:-(.+))?$/.exec(key))) return `Running lint and tests${after(m[1])}${m[2] ? ` · ${m[2]}` : ""}`;
  if ((m = /^designer-(\d+)$/.exec(key))) return `Designing, round ${m[1]}`;
  if ((m = /^triage-(\d+)$/.exec(key))) return `Triaging a failing check, round ${m[1]}`;
  if (/^explore-\d+$/.test(key)) return "Exploring the code";
  if (/^plan-\d+$/.test(key)) return "Planning the change";
  // An `agent-<tool_use_id>` key names no work: its role does.
  if (key.startsWith("agent-")) return role === "explorer" ? "Exploring the code" : role;
  return key;
}

/** "task 3", or "tasks 1, 2, 3" for a stored `+`-joined key (historical task groups; new runs key one task). */
const taskWord = (ids: string) => (/[+-]/.test(ids) ? `tasks ${ids.replace(/[+-]/g, ", ")}` : `task ${ids}`);
