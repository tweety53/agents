package plans

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard plan-check <worktree> <changeRoot> <out-decision.json>
// — review a change's plan and its tasks and decide its tasks' dependencies and paths, review panel
// slots and visual verdict with one headless, tool-less model call.
//
// The call is pjRun on the decider role's first base pair, run in <worktree>
// with no tools under a 120 s deadline (Env.PairJudgeTimeout overrides it).
// Its system prompt is skills/flow/plan-check-prompt.md under FLOW_GUARD_REPO_ROOT
// — the checks and the decision rules — followed by skills/flow/fragments/review-catalog.md;
// its stdin is whether <worktree>/.flow/project.md declares `## visual verification`,
// followed by <changeRoot>/plan.md's `## Summary` section and the whole tasks.md (planContext).
//
// The answer is the report, a line reading exactly `===DECISION===`, then the
// decision JSON. The report is written to <worktree>/.superpowers/sdd/plan-check.md
// and must end in `PLAN-CHECK-CLEAN` or `PLAN-CHECK-FINDINGS <n>`; the decision
// is checked by dgpvInvalid and
// written to <out-decision.json> in the same schema.
//
// The decision lists every plan task once, in any order, with the earlier tasks it depends on and
// the paths it edits; /flow runs up to three tasks at once only when neither depends on the other
// and their paths are disjoint.
//
// Each panel entry is one slot, one dispatch. The panel carries `primary` and the catalog slots the
// change gives something to read, each once, or the decision is unusable. The decision names no pair — every implementer and reviewer dispatch takes the
// pair judge's pick right before it runs — so a pair the answer names is dropped from the written decision.
//
// One plan-check makes at most two model calls (pcAsks): an answer owed a retry — a failed call, an
// unusable decision, a report with no terminal line — is asked once more with its reason appended to
// the system prompt, and a usable first decision is kept over an unusable retry.
//
// A report whose last line is no PLAN-CHECK-* line is not accepted at first: the judge is asked once
// more with the terminal line named (pcNoTerminal); a report still lacking it is closed from its body
// (pcDerive: `PLAN-CHECK-FINDINGS <n>` from its finding lines, `PLAN-CHECK-CLEAN` from an advisory
// line alone).
//
// A report holding neither a terminal line nor anything to derive one from falls back the report
// alone, to `PLAN-CHECK-NOT-RUN`. The decision has no fallback: one failing its
// checks, a failed call (no decider pair, the command missing or failing, the deadline) or a missing
// separator is retried within those two calls and then BLOCKS — exit 1, one stderr line naming the cause, reason
// decision-unusable, nothing written — since a run on a made-up decision is an unplanned run.
// Otherwise stdout is one line, `plan-check (judge): <report> · <n>
// tasks · panel <a+b> … · visual <verify>`.
//
// Exit 0 on a written result. Exit 1 on no usable decision. Exit 2, nothing on
// stdout: usage (reason usage), a multi-repo change whose tasks sit under no recorded `## <repo>`
// heading (tasks-outside-repo-headings, before any judge run), a tasks.md that is unreadable or holds no
// task, or a plan.md without a `## Summary` section (plan-unreadable), or a decision or report that cannot be written
// (cannot-write-result).
//
// Go, in flow-guard (stats/internal/guard/plans/plancheck.go).
func init() { core.Registry["plan-check"] = planCheck }

const pcLimit = 5 * time.Minute

var (
	pcSeparator  = regexp.MustCompile(`(?m)^===DECISION===[ \t]*$`)
	pcLastLine   = regexp.MustCompile(`^(PLAN-CHECK-CLEAN|PLAN-CHECK-FINDINGS [0-9]+)$`)
	pcNotRunText = "plan check not run: the model answer could not be used\nPLAN-CHECK-NOT-RUN\n"
	pcFinding    = regexp.MustCompile(`(?m)^\*\*F[0-9]+\*\* \[(?:finding|blocker)\]`)
	pcAnyFinding = regexp.MustCompile(`(?m)^\*\*F[0-9]+\*\* \[(?:finding|advisory|blocker)\]`)
)

// pcNoTerminal is the retry reason of a report with no terminal line.
const pcNoTerminal = "its report did not end with a terminal line. The report's last line, before the ===DECISION=== line, must be exactly PLAN-CHECK-CLEAN or PLAN-CHECK-FINDINGS <n>, <n> the number of finding lines above it."

// pcAsks bounds the model calls one plan-check makes: the first, and one retry naming why the
// first could not be used.
const pcAsks = 2

// pcHasTerminal is whether the answer's report part (all of it when no ===DECISION=== line is there)
// ends in a PLAN-CHECK-* line.
func pcHasTerminal(result string) bool {
	r := result
	if loc := pcSeparator.FindStringIndex(result); loc != nil {
		r = result[:loc[0]]
	}
	r = strings.TrimSpace(r)
	return pcLastLine.MatchString(r[strings.LastIndex(r, "\n")+1:])
}

// pcDerive closes a report from its body: the blocker and finding lines it holds make
// `PLAN-CHECK-FINDINGS <n>`; with none, an advisory line makes
// `PLAN-CHECK-CLEAN` — an advisory is never owed a fix, so it never sends the plan to triage;
// "" for a body holding neither (nothing to derive from).
func pcDerive(body string) string {
	if n := len(pcFinding.FindAllString(body, -1)); n > 0 {
		return fmt.Sprintf("PLAN-CHECK-FINDINGS %d", n)
	}
	if pcAnyFinding.MatchString(body) {
		return "PLAN-CHECK-CLEAN"
	}
	return ""
}

func planCheck(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 3 {
		fmt.Fprintln(stderr, "usage: flow-guard plan-check <worktree> <changeRoot> <out-decision.json>")
		core.Reason(env, "usage")
		return 2
	}
	wt, root, out := args[0], args[1], args[2]
	planPath := filepath.Join(root, "tasks.md")
	lines, err := tcfReadPlan(env, planPath)
	tasks := IterTasks(lines)
	if err == nil && len(tasks) == 0 {
		err = fmt.Errorf("%s holds no task", planPath)
	}
	if err == nil && planSummary(psAbs(env, root)) == "" {
		err = fmt.Errorf("%s holds no `## Summary` section", filepath.Join(root, "plan.md"))
	}
	if err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "plan-unreadable")
		return 2
	}
	if why := pcRepoHeadings(env, wt, root, lines); why != "" {
		fmt.Fprintf(stderr, "plan-check: %s\n", why)
		core.Reason(env, "tasks-outside-repo-headings")
		return 2
	}
	project, _ := os.ReadFile(filepath.Join(wt, ".flow", "project.md"))
	visual := dgpvVisualHeading.Match(project)

	var report, source, spend, cause, note string
	var d *core.PlanDecision
	for range pcAsks {
		r, dd, src, sp, c, retry := pcAsk(env, wt, root, lines, tasks, visual, note)
		spend += sp
		if dd != nil || d == nil { // a usable first answer is never traded for an unusable retry
			report, d, source, cause = r, dd, src, c
		}
		if retry == "" {
			break
		}
		if len(retry) > 2000 {
			retry = retry[:2000]
		}
		note = "\n\nYour previous answer could not be used: " + retry + "\n"
	}
	if d == nil {
		fmt.Fprintf(stderr, "plan-check: no usable decision, the run is blocked — %s\n", strings.TrimSpace(pjSpace.ReplaceAllString(cause, " ")))
		core.Reason(env, "decision-unusable")
		return 1
	}
	if cause != "" {
		fmt.Fprintf(stderr, "plan-check: judge answer unusable, using the fallback report — %s\n", strings.TrimSpace(pjSpace.ReplaceAllString(cause, " ")))
	}
	d.Overrides = []json.RawMessage{}
	b, _ := json.MarshalIndent(d, "", "  ")
	write := func(path string, content []byte) error {
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err == nil {
			err = os.WriteFile(path, content, 0o644)
		}
		return err
	}
	if report == "" {
		report = pcNotRunText
	}
	if err := write(filepath.Join(core.SDDDir(wt), "plan-check.md"), []byte(report)); err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "cannot-write-result")
		return 2
	}
	last := strings.TrimSpace(report[strings.LastIndex(strings.TrimSpace(report), "\n")+1:])
	if err := write(out, append(b, '\n')); err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "cannot-write-result")
		return 2
	}
	var slots []string
	for _, p := range d.Panel {
		slots = append(slots, strings.Join(p.Slots, "+"))
	}
	fmt.Fprintf(stdout, "plan-check (%s): %s · %d tasks · panel %s · visual %s%s\n", source, last, len(d.Tasks), strings.Join(slots, " "), d.Visual.Verify, spend)
	return 0
}

var pcRepoHeadingRE = regexp.MustCompile(`^## +(\S.*?) *$`)

// pcRecordedRepos is the repositories (main checkout basenames) of the change's state record
// worktrees, each `<main>-worktrees/<name>`; nil when the record is unreadable.
func pcRecordedRepos(env core.Env, wt, change string) []string {
	flow, ok := core.LookPath(env, "flow")
	if !ok {
		return nil
	}
	r := core.Runner(env)(core.Call{Name: flow, Args: []string{"state", "get", "-C", wt, change}, Dir: env.Dir, Env: core.ChildEnv(env)})
	if r.Code != 0 || r.Err != nil {
		return nil
	}
	out := r.Stdout
	var repos []string
	for _, tree := range core.ParseState(string(out)).Keys {
		dir := filepath.Base(filepath.Dir(filepath.Clean(tree)))
		if !strings.HasSuffix(dir, "-worktrees") { // not in the `<main>-worktrees/<name>` layout
			continue
		}
		if repo := strings.TrimSuffix(dir, "-worktrees"); repo != "" && !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	return repos
}

// pcRepoHeadings is why tasks.md's tasks do not sit under the `## <repo>` headings a multi-repo
// change needs ("" when the change records one repository or fewer, or they do). It costs no judge run.
func pcRepoHeadings(env core.Env, wt, root string, lines []string) string {
	repos := pcRecordedRepos(env, wt, filepath.Base(filepath.Clean(root)))
	if len(repos) < 2 {
		return ""
	}
	fix := fmt.Sprintf("the change records %d repositories (%s): in tasks.md put every task under a `## <repo>` heading naming one of them (<repo> = the main checkout's basename), with paths relative to that repo, and no `Repo:` lines", len(repos), strings.Join(repos, ", "))
	heading, why := "", ""
	tcfUnfenced(lines, func(_ int, line string) bool {
		if m := pcRepoHeadingRE.FindStringSubmatch(line); m != nil {
			if heading = m[1]; !slices.Contains(repos, heading) {
				why = fmt.Sprintf("tasks.md has a `## %s` heading, which names no recorded repository; %s", heading, fix)
				return true
			}
		} else if tcfTaskLineRE.MatchString(line) && heading == "" {
			why = fmt.Sprintf("tasks.md task %s sits under no `## <repo>` heading; %s", tcfTaskLineRE.FindStringSubmatch(line)[2], fix)
			return true
		}
		return false
	})
	return why
}

// pcAsk runs the check once, note appended to the system prompt; a nil decision or empty report
// is the part to fall back. retry is why the answer is owed one more model call ("" none): a
// failed run, an unusable decision, or a report with no terminal line.
func pcAsk(env core.Env, wt, root string, lines []string, tasks []TaskBody, visual bool, note string) (report string, d *core.PlanDecision, source, spend, cause, retry string) {
	source = "fallback"
	repo := env.Getenv("FLOW_GUARD_REPO_ROOT")
	prompt, err := os.ReadFile(filepath.Join(repo, "skills", "flow", "plan-check-prompt.md"))
	if err != nil {
		return "", nil, source, "", "plan-check prompt unreadable: " + err.Error(), ""
	}
	catalog, err := os.ReadFile(filepath.Join(repo, "skills", "flow", "fragments", "review-catalog.md"))
	if err != nil {
		return "", nil, source, "", "plan-check prompt unreadable: " + err.Error(), ""
	}
	prompt = append(append(prompt, '\n'), catalog...)
	rows, err := core.PolicyTable(env)
	if err != nil {
		return "", nil, source, "", err.Error(), ""
	}
	digest := pcBuildDigest(psAbs(env, root), visual)
	env.Dir = wt
	result, spend, cause := pjRun(env, rows, "decider", string(prompt)+note, digest, "", pcLimit)
	if cause != "" {
		return "", nil, source, spend, cause, cause
	}
	if !pcHasTerminal(result) {
		retry = pcNoTerminal
	}
	report, d, source, cause = pcParse(result, tasks, visual, spend)
	if d == nil {
		retry = cause
	}
	return report, d, source, spend, cause, retry
}

// pcBuildDigest is the tool-less decider's stdin: the visual declaration and
// the change's plan summary and tasks.
func pcBuildDigest(root string, visual bool) []byte {
	declares := "no"
	if visual {
		declares = "yes"
	}
	return pjCap([]byte("## The project declares `## visual verification`: " + declares + "\n" + planContext(root)))
}

// planSummary is the `## Summary` section of root's plan.md, "" when none.
func planSummary(root string) string {
	return core.ProjectSection(filepath.Join(root, "plan.md"), "Summary")
}

// planContext is what every judge knows of a change: planSummary and root's
// tasks.md, each under its own heading, "" for an absent one.
func planContext(root string) string {
	var out strings.Builder
	if s := planSummary(root); s != "" {
		out.WriteString("\n## Summary\n\n" + s + "\n")
	}
	if b, err := os.ReadFile(filepath.Join(root, "tasks.md")); err == nil {
		out.WriteString("\n## Tasks (tasks.md)\n\n" + string(b) + "\n")
	}
	return out.String()
}

// pcParse splits one answer into its report and its checked decision.
func pcParse(result string, tasks []TaskBody, visual bool, spend string) (report string, d *core.PlanDecision, source, cause string) {
	source = "fallback"
	loc := pcSeparator.FindStringIndex(result)
	if loc == nil {
		return "", nil, source, "plan-check answer has no ===DECISION=== line: " + result + spend
	}
	if r := strings.TrimSpace(result[:loc[0]]); pcLastLine.MatchString(r[strings.LastIndex(r, "\n")+1:]) {
		report = r + "\n"
		if body := r[:max(strings.LastIndex(r, "\n"), 0)]; pcAnyFinding.MatchString(body) {
			// The answer's own count is re-derived from its lines, so an advisory never counts.
			report = body + "\n" + pcDerive(body) + "\n"
		}
	} else if last := pcDerive(r); last != "" {
		report = r + "\n" + last + "\n"
	} else {
		cause = "plan-check report does not end in PLAN-CHECK-CLEAN or PLAN-CHECK-FINDINGS <n>" + spend
	}
	source = "judge"
	text := result[loc[1]:]
	var got core.PlanDecision
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i || json.Unmarshal([]byte(text[i:j+1]), &got) != nil {
		return report, nil, source, "plan-check decision is not a JSON object: " + text + spend
	}
	dgpvClearPairs(&got)
	if why := dgpvInvalid(got, tasks, visual); why != "" {
		return report, nil, source, "plan-check decision rejected: " + why + spend
	}
	return report, &got, source, cause
}

var dgpvVisualHeading = regexp.MustCompile(`(?m)^## visual verification[ \t]*$`)

// dgpvBasePairs is panel-reviewer's base pairs, as `flow policy get` gives them (review-decide's).
func dgpvBasePairs(rows map[string][]core.PolicyRow) map[string][]string {
	base := map[string][]string{}
	for _, c := range pjCandidates(rows, core.BundleRole) {
		base[core.BundleRole] = append(base[core.BundleRole], c.pair)
	}
	return base
}

func dgpvClearPairs(d *core.PlanDecision) {
	for i := range d.Panel {
		d.Panel[i].Pair = ""
	}
}

// dgpvPairInvalid is why an entry's pair breaks the role's base pairs, "" when none or the role has none.
func dgpvPairInvalid(what, pair, role string, base map[string][]string) string {
	switch {
	case len(base[role]) == 0:
		return ""
	case pair == "":
		return what + " names no pair"
	case !slices.Contains(base[role], pair):
		return fmt.Sprintf("%s's pair %q is not one of %s's allowed pairs (%s)", what, pair, role, strings.Join(base[role], ", "))
	}
	return ""
}

// dgpvSlots is the slot catalog, in the order of the table skills/flow/fragments/review-catalog.md shows
// the model (TestDgpvCatalogMatchesTheDecisionTable holds the two equal).
var dgpvSlots = []string{"primary", "principles", "test-sanity", "performance", "failure-modes", "security", "mutation"}

// dgpvInvalid is why d breaks a rule the header names, "" when none.
func dgpvInvalid(d core.PlanDecision, tasks []TaskBody, visual bool) string {
	pos := map[string]int{}
	for i, t := range tasks {
		pos[t.Id] = i
	}
	listed := map[string]bool{}
	for i, t := range d.Tasks {
		at, ok := pos[t.Id]
		switch {
		case !ok:
			return fmt.Sprintf("tasks entry %d names task %s, which the plan lacks", i+1, t.Id)
		case listed[t.Id]:
			return fmt.Sprintf("task %s is in tasks twice", t.Id)
		case len(t.Paths) == 0:
			return fmt.Sprintf("task %s names no paths", t.Id)
		}
		listed[t.Id] = true
		for _, p := range t.Paths {
			if c := path.Clean(strings.TrimSpace(p)); c == "." || c == ".." || path.IsAbs(c) || strings.HasPrefix(c, "../") {
				return fmt.Sprintf("task %s names path %q, which is not repo-relative (absolute, `.` or `../`)", t.Id, p)
			}
		}
		for _, dep := range t.Depends {
			if p, ok := pos[dep]; !ok || p >= at {
				return fmt.Sprintf("task %s depends on %s, which is not an earlier task", t.Id, dep)
			}
		}
	}
	for _, t := range tasks {
		if !listed[t.Id] {
			return fmt.Sprintf("task %s is not in tasks", t.Id)
		}
	}
	var seen []string
	for i, p := range d.Panel {
		if len(p.Slots) != 1 {
			return fmt.Sprintf("panel entry %d holds %d slots, want one", i+1, len(p.Slots))
		}
		s := p.Slots[0]
		switch {
		case !slices.Contains(dgpvSlots, s):
			return fmt.Sprintf("panel entry %d names %s, which the catalog lacks", i+1, s)
		case slices.Contains(seen, s):
			return fmt.Sprintf("slot %s is in the panel twice", s)
		}
		seen = append(seen, s)
	}
	if !slices.Contains(seen, "primary") {
		return "the panel lacks primary"
	}
	if v := d.Visual.Verify; v != "required" && v != "skipped" && v != "not configured" {
		return fmt.Sprintf("visual.verify %q is not required, skipped or not configured", v)
	} else if (v == "not configured") == visual {
		return fmt.Sprintf("visual.verify %q disagrees with the project's `## visual verification`", v)
	}
	return ""
}
