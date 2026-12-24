package plans

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// flow-guard plan-check <worktree> <changeRoot> <out-decision.json>
// — review a change's plan and its tasks and decide its tasks' dependencies and paths, review panel
// slots and visual verdict with one headless, tool-less model call.
//
// The call is pjRun on the decider role's first base pair, run in <worktree>
// with no tools under the pcLimit deadline (Env.PairJudgeTimeout overrides it).
// Its system prompt is the embedded pcPrompt — the checks and the decision rules — followed by the
// catalog of current reviewer slots (pcCatalog);
// its stdin is whether <worktree>/.flow/project.yaml declares `visual_verification`,
// followed by <changeRoot>/tasks.md and plan.md (planContext).
//
// The answer is `{findings, decision}`, held to pcSchema by the CLI. The report is written from the
// findings to <changeRoot>/plan-check.md; its last line is `PLAN-CHECK-FINDINGS <n>`, n
// counting blockers and findings, or `PLAN-CHECK-CLEAN` when there are none: an advisory is never
// owed a fix. The decision is checked by dgpvInvalid and written to <out-decision.json>.
//
// The decision lists every plan task once, in any order, with the earlier tasks it depends on, the
// paths it edits and whether it is serial; /flow runs tasks at once only when neither is serial,
// neither depends on the other and their paths are disjoint.
//
// Each panel entry is one slot, one dispatch. The panel carries `primary` and the catalog slots the
// change gives something to read, each once, or the decision is unusable. The decision names no pair: every implementer and
// reviewer dispatch takes the pair judge's pick right before it runs.
//
// The model is asked once. A failed call (no decider pair, the command missing or failing, the
// deadline), an answer that is not the schema's, or a decision failing its checks writes nothing:
// a run on a made-up decision is an unplanned run.
//
// Stdout is one line, `plan-check (judge): <report's last line> · <n> tasks · panel <a> <b> … ·
// visual <verify>`.
//
// Exit 0 on a written result. Exit 2, nothing on stdout and one stderr line naming the cause:
// usage (reason usage), project settings the loader refuses (project-settings-refused), a multi-repo change whose tasks sit under no recorded `## <repo>`
// heading (tasks-outside-repo-headings, before any judge run), a tasks.md that is unreadable or holds no
// task, or a plan.md that is unreadable or empty (plan-unreadable), no policy (policy-unreadable), an
// unusable answer (decision-unusable), or a decision or report that cannot be written
// (cannot-write-result).
//
// Go, in flow-guard (stats/internal/guard/plans/plancheck.go).
func init() { core.Registry["plan-check"] = planCheck }

//go:embed plan_check_prompt.md
var pcPrompt string

// pcCatalog is the reviewer slots the decider picks from, as the prompt's last section.
func pcCatalog() string {
	var b strings.Builder
	b.WriteString("\n## The review catalog\n\n" +
		"Each reviewer runs in its own dispatch; pick one only when its last column holds.\n\n" +
		"| id | Reviews | Has something to read when the change |\n" +
		"|----|---------|----------------------------------------|\n")
	for _, s := range records.CurrentSlots {
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", s.ID, s.Reviews, s.ReadWhen)
	}
	return b.String()
}

const pcLimit = 5 * time.Minute

// pcSchema is the answer's JSON schema.
const pcSchema = `{"type":"object","additionalProperties":false,"required":["findings","decision"],"properties":{` +
	`"findings":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["severity","check","artifact","text"],"properties":{` +
	`"severity":{"enum":["blocker","finding","advisory"]},"check":{"type":"string"},"artifact":{"type":"string"},"text":{"type":"string"}}}},` +
	`"decision":{"type":"object","additionalProperties":false,"required":["tasks","panel","visual"],"properties":{` +
	`"tasks":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","depends","paths","serial"],"properties":{` +
	`"id":{"type":"string"},"depends":{"type":"array","items":{"type":"string"}},"paths":{"type":"array","items":{"type":"string"}},"serial":{"type":"boolean"}}}},` +
	`"panel":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["slots","reason"],"properties":{` +
	`"slots":{"type":"array","items":{"type":"string"}},"reason":{"type":"string"}}}},` +
	`"visual":{"type":"object","additionalProperties":false,"required":["verify","reason"],"properties":{` +
	`"verify":{"enum":["required","skipped","not configured"]},"reason":{"type":"string"}}}}}}}`

type pcFinding struct {
	Severity string `json:"severity"`
	Check    string `json:"check"`
	Artifact string `json:"artifact"`
	Text     string `json:"text"`
}

type pcAnswer struct {
	Findings []pcFinding        `json:"findings"`
	Decision *core.PlanDecision `json:"decision"`
}

// pcReport is the report's text and its last line.
func pcReport(findings []pcFinding) (report, last string) {
	var b strings.Builder
	owed := 0
	for i, f := range findings {
		if f.Severity != "advisory" {
			owed++
		}
		fmt.Fprintf(&b, "**F%d** [%s] %s: %s — %s\n", i+1, f.Severity, pcOneLine(f.Check), pcOneLine(f.Artifact), pcOneLine(f.Text))
	}
	last = "PLAN-CHECK-CLEAN"
	if owed > 0 {
		last = fmt.Sprintf("PLAN-CHECK-FINDINGS %d", owed)
	}
	return b.String() + last + "\n", last
}

func pcOneLine(s string) string { return strings.TrimSpace(pjSpace.ReplaceAllString(s, " ")) }

func planCheck(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 3 {
		fmt.Fprintln(stderr, "usage: flow-guard plan-check <worktree> <changeRoot> <out-decision.json>")
		core.Reason(env, "usage")
		return 2
	}
	wt, root, out := args[0], args[1], args[2]
	planPath := filepath.Join(root, "tasks.md")
	tasksMD, err := os.ReadFile(psAbs(env, planPath))
	if err == nil && !utf8.Valid(tasksMD) {
		err = fmt.Errorf("%s is not valid UTF-8", planPath)
	}
	tasks := tasksmd.Parse(tasksMD)
	if err == nil && len(tasks) == 0 {
		err = fmt.Errorf("%s holds no task", planPath)
	}
	if err == nil {
		var plan []byte
		plan, err = os.ReadFile(filepath.Join(psAbs(env, root), "plan.md"))
		if err == nil && len(bytes.TrimSpace(plan)) == 0 {
			err = fmt.Errorf("%s is empty", filepath.Join(root, "plan.md"))
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "plan-unreadable")
		return 2
	}
	if why := pcRepoHeadings(env, wt, root, tasksMD); why != "" {
		fmt.Fprintf(stderr, "plan-check: %s\n", why)
		core.Reason(env, "tasks-outside-repo-headings")
		return 2
	}
	project, err := core.LoadProject(env, wt)
	if err != nil && !errors.Is(err, core.ErrProjectNotConfigured) {
		fmt.Fprintf(stderr, "plan-check: %s\n", core.Sanitize(err.Error()))
		core.Reason(env, "project-settings-refused")
		return 2
	}
	visual := err == nil && project.VisualVerification != nil

	rows, err := core.PolicyTable(env)
	if err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "policy-unreadable")
		return 2
	}
	findings, d, spend, cause := pcAsk(env, rows, wt, root, tasks, visual)
	if cause != "" {
		fmt.Fprintf(stderr, "plan-check: no usable answer — %s\n", pcOneLine(cause))
		core.Reason(env, "decision-unusable")
		return 2
	}
	report, last := pcReport(findings)
	d.Overrides = []json.RawMessage{}
	b, _ := json.MarshalIndent(d, "", "  ")
	write := func(path string, content []byte) error {
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err == nil {
			err = os.WriteFile(path, content, 0o644)
		}
		return err
	}
	if err := write(filepath.Join(psAbs(env, root), "plan-check.md"), []byte(report)); err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "cannot-write-result")
		return 2
	}
	if err := write(out, append(b, '\n')); err != nil {
		fmt.Fprintf(stderr, "plan-check: %v\n", err)
		core.Reason(env, "cannot-write-result")
		return 2
	}
	var slots []string
	for _, p := range d.Panel {
		slots = append(slots, strings.Join(p.Slots, "+"))
	}
	fmt.Fprintf(stdout, "plan-check (judge): %s · %d tasks · panel %s · visual %s%s\n", last, len(d.Tasks), strings.Join(slots, " "), d.Visual.Verify, spend)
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
func pcRepoHeadings(env core.Env, wt, root string, tasksMD []byte) string {
	repos := pcRecordedRepos(env, wt, filepath.Base(filepath.Clean(root)))
	if len(repos) < 2 {
		return ""
	}
	fix := fmt.Sprintf("the change records %d repositories (%s): in tasks.md put every task under a `## <repo>` heading naming one of them (<repo> = the main checkout's basename), with paths relative to that repo, and no `Repo:` lines", len(repos), strings.Join(repos, ", "))
	heading := ""
	for i, line := range tasksmd.Unfenced(tasksMD) {
		if m := pcRepoHeadingRE.FindStringSubmatch(line); m != nil {
			if heading = m[1]; !slices.Contains(repos, heading) {
				return fmt.Sprintf("tasks.md has a `## %s` heading, which names no recorded repository; %s", heading, fix)
			}
		} else if t, ok := tasksmd.ParseLine(i, line); ok && heading == "" {
			return fmt.Sprintf("tasks.md task %s sits under no `## <repo>` heading; %s", t.ID, fix)
		}
	}
	return ""
}

// pcAsk runs the check; a non-empty cause is why its answer cannot be used.
func pcAsk(env core.Env, rows map[string][]core.PolicyRow, wt, root string, tasks []tasksmd.Task, visual bool) (findings []pcFinding, d *core.PlanDecision, spend, cause string) {
	digest := pcBuildDigest(psAbs(env, root), visual)
	env.Dir = wt
	result, spend, cause := pjRun(env, rows, "decider", pcPrompt+pcCatalog(), digest, "", pcSchema, pcLimit)
	if cause != "" {
		return nil, nil, spend, cause
	}
	var a pcAnswer
	if err := json.Unmarshal([]byte(result), &a); err != nil {
		return nil, nil, spend, "the answer does not match the schema: " + err.Error() + spend
	}
	if a.Findings == nil || a.Decision == nil {
		return nil, nil, spend, "the answer lacks findings or decision" + spend
	}
	for i, f := range a.Findings {
		if !slices.Contains([]string{"blocker", "finding", "advisory"}, f.Severity) {
			return nil, nil, spend, fmt.Sprintf("finding %d has severity %q", i+1, f.Severity) + spend
		}
	}
	if why := dgpvInvalid(*a.Decision, tasks, visual); why != "" {
		return nil, nil, spend, "decision rejected: " + why + spend
	}
	return a.Findings, a.Decision, spend, ""
}

// pcBuildDigest is the tool-less decider's stdin: the visual declaration and
// the change's plan and tasks.
func pcBuildDigest(root string, visual bool) []byte {
	declares := "no"
	if visual {
		declares = "yes"
	}
	return pjCap([]byte("## The project declares `visual_verification`: " + declares + "\n" + planContext(root)))
}

// planContext is what every judge knows of a change: root's tasks.md, then its
// plan.md, each under its own heading, "" for an absent one. tasks.md goes first so
// pjCap cuts plan.md's tail, not the tasks.
func planContext(root string) string {
	var out strings.Builder
	if b, err := os.ReadFile(filepath.Join(root, "tasks.md")); err == nil {
		out.WriteString("\n## Tasks (tasks.md)\n\n" + string(b) + "\n")
	}
	if b, err := os.ReadFile(filepath.Join(root, "plan.md")); err == nil {
		out.WriteString("\n## Plan (plan.md)\n\n" + string(b) + "\n")
	}
	return out.String()
}

// dgpvInvalid is why d breaks a rule the header names, "" when none.
func dgpvInvalid(d core.PlanDecision, tasks []tasksmd.Task, visual bool) string {
	pos := map[string]int{}
	for i, t := range tasks {
		pos[t.ID] = i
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
		if t.Serial == nil {
			return fmt.Sprintf("task %s lacks serial", t.Id)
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
		if !listed[t.ID] {
			return fmt.Sprintf("task %s is not in tasks", t.ID)
		}
	}
	var seen []string
	for i, p := range d.Panel {
		if len(p.Slots) != 1 {
			return fmt.Sprintf("panel entry %d holds %d slots, want one", i+1, len(p.Slots))
		}
		s := p.Slots[0]
		switch {
		case !slices.Contains(records.CurrentPanelSlots, s):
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
		return fmt.Sprintf("visual.verify %q disagrees with the project's `visual_verification`", v)
	}
	return ""
}
