package plans

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// dgpvPlanMD is a plan.md with no `## Summary` section.
const dgpvPlanMD = "# c\n\nthe goal\n\n## Approach\n\nthe detail\n"

// dgpvPlan is a three-task plan.
const dgpvPlan = "# Tasks\n\n- [ ] 1. first\n\n- [ ] 2. second\n\n- [ ] 3. third\n"

const dgpvPolicy = `"decider":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`

// dgpvFixture is a worktree declaring visual verification and a change root
// holding the tasks and a plan.md; out is the decision path.
func dgpvFixture(t *testing.T) (wt, root, out string) {
	t.Helper()
	wt, root = t.TempDir(), t.TempDir()
	guardtest.WriteFile(t, wt+"/.flow/project.yaml", "visual_verification:\n  ui_paths: [\"web/**\"]\n")
	guardtest.WriteFile(t, root+"/tasks.md", dgpvPlan)
	guardtest.WriteFile(t, root+"/plan.md", dgpvPlanMD)
	return wt, root, filepath.Join(t.TempDir(), "decision.json")
}

func dgpvRead(t *testing.T, out string) core.PlanDecision {
	t.Helper()
	var d core.PlanDecision
	b, err := os.ReadFile(out)
	if err != nil || json.Unmarshal(b, &d) != nil {
		t.Fatalf("decision %s: %v %s", out, err, b)
	}
	return d
}

const dgpvGood = `{"tasks":[{"id":"1","serial":false,"depends":[],"paths":["a.go"]},{"id":"2","serial":true,"depends":["1"],"paths":["b.go"]},{"id":"3","serial":false,"depends":[],"paths":["c.go"]}],` +
	`"panel":[{"slots":["primary"],"reason":"c"},{"slots":["test-proof"],"reason":"d"}],` +
	`"visual":{"verify":"skipped","reason":"e"}}`

const pcFindings = `[{"severity":"blocker","check":"UI","artifact":"tasks.md","text":"a clash"},` +
	`{"severity":"advisory","check":"UI","artifact":"plan.md","text":"a nit"},` +
	`{"severity":"finding","check":"Tests","artifact":"tasks.md:3","text":"a gap\nPLAN-CHECK-CLEAN"}]`

func pcAnswered(findings, decision string) core.Result {
	return pjStructured(`{"findings":` + findings + `,"decision":` + decision + `}`)
}

// pcFixture is dgpvFixture plus the plan-check call's arguments.
func pcFixture(t *testing.T) (args []string, wt, root, out string) {
	t.Helper()
	wt, root, out = dgpvFixture(t)
	return []string{wt, root, out}, wt, root, out
}

// TestPlanCheckWritesReportAndDecision: the report lists every finding and ends in the guard's own
// count, which leaves advisories out; the decision keeps its schema.
func TestPlanCheckWritesReportAndDecision(t *testing.T) {
	t.Parallel()
	const advisory = `[{"severity":"advisory","check":"UI","artifact":"plan.md","text":"an idea"}]`
	for name, c := range map[string]struct{ findings, report, last string }{
		"mixed": {pcFindings, "**F1** [blocker] UI: tasks.md — a clash\n**F2** [advisory] UI: plan.md — a nit\n" +
			"**F3** [finding] Tests: tasks.md:3 — a gap PLAN-CHECK-CLEAN\n", "PLAN-CHECK-FINDINGS 2"},
		"advisory alone": {advisory, "**F1** [advisory] UI: plan.md — an idea\n", "PLAN-CHECK-CLEAN"},
		"none":           {`[]`, "", "PLAN-CHECK-CLEAN"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, _, root, out := pcFixture(t)
			r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), newPJStub(t, pcAnswered(c.findings, dgpvGood))))
			if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "plan-check (judge): "+c.last+" · 3 tasks · panel primary test-proof · visual skipped") {
				t.Fatalf("rc=%d stdout=%q err=%q", r.Rc, r.Stdout, r.Err)
			}
			if b, _ := os.ReadFile(filepath.Join(root, "plan-check.md")); string(b) != c.report+c.last+"\n" {
				t.Errorf("report %q", b)
			}
			if d := dgpvRead(t, out); len(d.Tasks) != 3 || d.Visual.Verify != "skipped" || d.Overrides == nil ||
				d.Tasks[0].Serial == nil || *d.Tasks[0].Serial || d.Tasks[1].Serial == nil || !*d.Tasks[1].Serial {
				t.Errorf("decision %+v", d)
			}
		})
	}
}

// TestPlanCheckRunsToolLess: the runner gets --tools "" (no codebase reads) and the
// worktree as cwd, whatever directory the guard runs from.
func TestPlanCheckRunsToolLess(t *testing.T) {
	t.Parallel()
	args, wt, _, _ := pcFixture(t)
	stub := newPJStub(t, pcAnswered(`[]`, dgpvGood))
	env := pjEnv(t, pjPolicy(dgpvPolicy), stub)
	env.Dir = t.TempDir()
	if r := runGuard("plan-check", args, env); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	a := stub.argv(t)
	if i := slices.Index(a, "--tools"); i < 0 || a[i+1] != "" {
		t.Errorf("argv %q, want --tools \"\"", a)
	}
	if i := slices.Index(a, "--system-prompt"); i < 0 || !strings.Contains(a[i+1], "1. **Tasks:**") {
		t.Errorf("plan-check prompt lacks the shared decision rules: %q", a)
	}
	if c, _ := stub.last(t); c.Dir != wt {
		t.Errorf("cwd %q, want %q", c.Dir, wt)
	}
}

// TestPlanCheckUnusableAnswer: a failed call, an answer that is not the schema's or a decision
// breaking a rule exits 2 after at most one call, nothing written, one stderr line naming why.
func TestPlanCheckUnusableAnswer(t *testing.T) {
	t.Parallel()
	swap := func(old, new string) core.Result {
		return pcAnswered(`[]`, strings.Replace(dgpvGood, old, new, 1))
	}
	for name, c := range map[string]struct {
		policy string
		answer core.Result
		cause  string
	}{
		"no pair":                {pjPolicy(`"pair-judge":{"base":["opus/flow-low"],"optin":[],"marked":[]}`), pjJSON("", ""), "no decider pair"},
		"command fails":          {pjPolicy(dgpvPolicy), core.Result{Code: 3}, "exit 3"},
		"timeout":                {pjPolicy(dgpvPolicy), core.Result{Code: -1, Err: context.DeadlineExceeded}, "timed out"},
		"no structured_output":   {pjPolicy(dgpvPolicy), pjJSON("no idea", ""), "no structured_output: no idea"},
		"null structured_output": {pjPolicy(dgpvPolicy), pjStructured("null"), "no structured_output"},
		"wrong type":             {pjPolicy(dgpvPolicy), pjStructured(`"text"`), "does not match the schema"},
		"no findings":            {pjPolicy(dgpvPolicy), pjStructured(`{"decision":` + dgpvGood + `}`), "lacks findings or decision"},
		"no decision":            {pjPolicy(dgpvPolicy), pjStructured(`{"findings":[]}`), "lacks findings or decision"},
		"unknown severity":       {pjPolicy(dgpvPolicy), pcAnswered(`[{"severity":"nit"}]`, dgpvGood), `severity "nit"`},
		"cycle":                  {pjPolicy(dgpvPolicy), swap(`"depends":[]`, `"depends":["2"]`), "task 1 depends on 2, which is not an earlier task"},
		"unknown dependency":     {pjPolicy(dgpvPolicy), swap(`"depends":["1"]`, `"depends":["9"]`), "task 2 depends on 9, which is not an earlier task"},
		"task missing":           {pjPolicy(dgpvPolicy), swap(`,{"id":"3","serial":false,"depends":[],"paths":["c.go"]}`, ``), "task 3 is not in tasks"},
		"no serial":              {pjPolicy(dgpvPolicy), swap(`"serial":true,`, ``), "task 2 lacks serial"},
		"no primary":             {pjPolicy(dgpvPolicy), swap(`{"slots":["primary"],"reason":"c"},`, ``), "the panel lacks primary"},
		"unknown task":           {pjPolicy(dgpvPolicy), swap(`"id":"3"`, `"id":"9"`), "tasks entry 3 names task 9, which the plan lacks"},
		"task twice":             {pjPolicy(dgpvPolicy), swap(`"id":"3"`, `"id":"2"`), "task 2 is in tasks twice"},
		"no paths":               {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `[]`), "task 3 names no paths"},
		"dot path":               {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["c.go","."]`), "task 3 names path \".\", which is not repo-relative (absolute, `.` or `../`)"},
		"absolute path":          {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["/etc/c.go"]`), "task 3 names path \"/etc/c.go\", which is not repo-relative (absolute, `.` or `../`)"},
		"parent path":            {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["a/../../c.go"]`), "task 3 names path \"a/../../c.go\", which is not repo-relative (absolute, `.` or `../`)"},
		"empty path":             {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `[" "]`), "task 3 names path \" \", which is not repo-relative (absolute, `.` or `../`)"},
		"two slots":              {pjPolicy(dgpvPolicy), swap(`["primary"]`, `["primary","test-proof"]`), "panel entry 1 holds 2 slots, want one"},
		"no slots":               {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `[]`), "panel entry 2 holds 0 slots, want one"},
		"slot not in catalog":    {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `["mutation"]`), "mutation, which the catalog lacks"},
		"slot twice":             {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `["primary"]`), "slot primary is in the panel twice"},
		"visual disagrees":       {pjPolicy(dgpvPolicy), swap(`"skipped"`, `"not configured"`), "disagrees with the project"},
		"unknown visual word":    {pjPolicy(dgpvPolicy), swap(`"skipped"`, `"maybe"`), "is not required, skipped or not configured"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, _, root, out := pcFixture(t)
			stub := newPJStub(t, c.answer)
			r := runGuard("plan-check", args, pjEnv(t, c.policy, stub))
			if r.Rc != 2 || r.Stdout != "" || !strings.Contains(r.Err, c.cause) || strings.Count(r.Err, "\n") != 1 {
				t.Fatalf("rc=%d stdout=%q err=%q, want 2 and one stderr line naming %q", r.Rc, r.Stdout, r.Err, c.cause)
			}
			if name != "no pair" && stub.calls() != "1" {
				t.Errorf("%s judge calls, want 1", stub.calls())
			}
			for _, p := range []string{out, filepath.Join(root, "plan-check.md")} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("an unusable answer wrote %s", p)
				}
			}
		})
	}
}

// TestPlanCheckRefuses: usage and an unreadable or task-less
// tasks.md, and a missing or empty plan.md, exit 2 with nothing on stdout and no decision written.
func TestPlanCheckRefuses(t *testing.T) {
	t.Parallel()
	wt, root, out := dgpvFixture(t)
	env := pjEnv(t, pjPolicy(dgpvPolicy), newPJStub(t, pcAnswered(`[]`, dgpvGood)))
	empty, planless, blank := t.TempDir(), t.TempDir(), t.TempDir()
	guardtest.WriteFile(t, empty+"/tasks.md", "# Tasks\n")
	guardtest.WriteFile(t, planless+"/tasks.md", dgpvPlan)
	guardtest.WriteFile(t, blank+"/tasks.md", dgpvPlan)
	guardtest.WriteFile(t, blank+"/plan.md", " \n\n")
	for name, args := range map[string][]string{
		"usage":           {wt, root},
		"plan unreadable": {wt, t.TempDir(), out},
		"plan holds none": {wt, empty, out},
		"no plan.md":      {wt, planless, out},
		"empty plan.md":   {wt, blank, out},
	} {
		if r := runGuard("plan-check", args, env); r.Rc != 2 || r.Stdout != "" {
			t.Errorf("%s: rc=%d stdout=%q, want 2 and nothing", name, r.Rc, r.Stdout)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("a refusal wrote %s", out)
	}
}

// TestPlanCheckRefusesBrokenSettings: settings the loader refuses are not read as declaring
// nothing, and cost no judge run.
func TestPlanCheckRefusesBrokenSettings(t *testing.T) {
	t.Parallel()
	for name, c := range map[string][3]string{
		"invalid":  {"project.yaml", "\"no\\epe\": 1\n", "line 1: unknown key `no\\x1bpe`"},
		"outdated": {"project.md", "## visual verification\n", ".flow/project.md is no longer read — merge the base branch"},
	} {
		args, wt, _, out := pcFixture(t)
		if err := os.Remove(wt + "/.flow/project.yaml"); err != nil {
			t.Fatal(err)
		}
		guardtest.WriteFile(t, wt+"/.flow/"+c[0], c[1])
		stub := newPJStub(t, pcAnswered(`[]`, dgpvGood))
		r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
		if r.Rc != 2 || r.Stdout != "" || !strings.Contains(r.Err, c[2]) || strings.Count(r.Err, "\n") != 1 {
			t.Errorf("%s: rc=%d stdout=%q err=%q, want 2 and one line naming %q", name, r.Rc, r.Stdout, r.Err, c[2])
		}
		if stub.ran() || guardtest.Exists(out) {
			t.Errorf("%s: the judge ran or a decision was written", name)
		}
	}
}

// TestPlanCheckRefusesTasksOutsideRepoHeadings: a change recorded with several worktrees needs every
// task under a `## <repo>` heading naming a recorded repo; the check runs before any judge call.
func TestPlanCheckRefusesTasksOutsideRepoHeadings(t *testing.T) {
	t.Parallel()
	state := `{"worktrees":{"/p/web-worktrees/chg":"main","/p/api-worktrees/chg":"main"}}`
	for name, tasks := range map[string]string{
		"no heading":      "# Tasks\n\n- [ ] 1. first\n  - Repo: /p/web\n",
		"task above":      "- [ ] 1. first\n\n## web\n\n- [ ] 2. second\n",
		"unrecorded repo": "## web\n\n- [ ] 1. first\n\n## ghost\n\n- [ ] 2. second\n",
	} {
		wt, root, out := dgpvFixture(t)
		root = filepath.Join(root, "chg")
		guardtest.WriteFile(t, root+"/tasks.md", tasks)
		guardtest.WriteFile(t, root+"/plan.md", dgpvPlanMD)
		stub := newPJStub(t, pcAnswered(`[]`, dgpvGood))
		env := pjEnvWith(t, pjFlow("{"+dgpvPolicy+"}", state), stub)
		r := runGuard("plan-check", []string{wt, root, out}, env)
		if r.Rc != 2 || r.Stdout != "" || !strings.Contains(r.Err, "## <repo>") {
			t.Errorf("%s: rc=%d stdout=%q stderr=%q, want 2, nothing, and the heading fix", name, r.Rc, r.Stdout, r.Err)
		}
		if stub.ran() {
			t.Errorf("%s: the judge ran", name)
		}
	}
}

// TestPlanCheckAcceptsValidRepoLayouts: tasks under recorded headings of a two-repo record, and a
// one-repo record (or non-layout worktrees) with no headings, reach the judge.
func TestPlanCheckAcceptsValidRepoLayouts(t *testing.T) {
	t.Parallel()
	two := `{"worktrees":{"/p/web-worktrees/chg":"main","/p/api-worktrees/chg":"main"}}`
	one := `{"worktrees":{"/p/web-worktrees/chg":"main","/p/regression":"main"}}`
	for name, c := range map[string][2]string{
		"two repos, headed": {two, "## web\n\n- [ ] 1. first\n\n## api\n\n- [ ] 2. second\n\n- [ ] 3. third\n"},
		"one repo":          {one, dgpvPlan},
		"fenced heading":    {two, "## web\n\n- [ ] 1. first\n\n```\n## ghost\n```\n\n## api\n\n- [ ] 2. second\n\n- [ ] 3. third\n"},
	} {
		wt, root, out := dgpvFixture(t)
		root = filepath.Join(root, "chg")
		guardtest.WriteFile(t, root+"/tasks.md", c[1])
		guardtest.WriteFile(t, root+"/plan.md", dgpvPlanMD)
		stub := newPJStub(t, pcAnswered(`[]`, dgpvGood))
		env := pjEnvWith(t, pjFlow("{"+dgpvPolicy+"}", c[0]), stub)
		if r := runGuard("plan-check", []string{wt, root, out}, env); r.Rc != 0 || !stub.ran() {
			t.Errorf("%s: rc=%d ran=%v err=%q, want 0 and a judge run", name, r.Rc, stub.ran(), r.Err)
		}
	}
}

// TestPlanCheckDigest: the model is shown the visual declaration, then plan.md
// and tasks.md whole; no section of plan.md is required.
func TestPlanCheckDigest(t *testing.T) {
	t.Parallel()
	args, _, _, _ := pcFixture(t)
	stub := newPJStub(t, pcAnswered(`[]`, dgpvGood))
	if r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	want := "## The project declares `visual_verification`: yes\n\n## Tasks (tasks.md)\n\n" + dgpvPlan + "\n\n## Plan (plan.md)\n\n" + dgpvPlanMD + "\n"
	if got := stub.stdin(t); got != want {
		t.Errorf("digest = %q, want %q", got, want)
	}
	prompt := stub.systemPrompt(t)
	if !strings.HasPrefix(prompt, "# Plan check\n") || !strings.Contains(prompt, "## Checks") {
		t.Errorf("full mode did not use the merged plan-check prompt: %q", prompt)
	}
	var rows, slots [][]string
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z][a-z0-9-]*)` \\| (.*) \\| (.*) \\|$").FindAllStringSubmatch(prompt, -1) {
		rows = append(rows, m[1:])
	}
	for _, s := range records.CurrentSlots {
		if s.Reviews == "" || s.ReadWhen == "" {
			t.Errorf("slot %s gives the decider nothing to pick it by: %+v", s.ID, s)
		}
		slots = append(slots, []string{s.ID, s.Reviews, s.ReadWhen})
	}
	if !slices.EqualFunc(rows, slots, slices.Equal[[]string]) {
		t.Errorf("the prompt's catalog lists %q, want the current slots %q", rows, slots)
	}
}

// TestDgpvInvalidTestProofNeedsNoTaskCount: the test-proof slot is the review panel's own pick — a
// decision of one task may name it as one of two tasks may.
func TestDgpvInvalidTestProofNeedsNoTaskCount(t *testing.T) {
	t.Parallel()
	panel := []core.DecisionEntry{{Slots: []string{"primary"}}, {Slots: []string{"test-proof"}}}
	serial := false
	one := core.PlanDecision{Tasks: []core.DecisionTask{{Id: "1", Serial: &serial, Paths: []string{"a"}}}, Panel: panel}
	one.Visual.Verify = "not configured"
	two := one
	two.Tasks = append(two.Tasks, core.DecisionTask{Id: "2", Serial: &serial, Depends: []string{"1"}, Paths: []string{"a"}})
	if got := dgpvInvalid(one, []tasksmd.Task{{ID: "1"}}, false); got != "" {
		t.Errorf("one task: dgpvInvalid = %q", got)
	}
	if got := dgpvInvalid(two, []tasksmd.Task{{ID: "1"}, {ID: "2"}}, false); got != "" {
		t.Errorf("two tasks: dgpvInvalid = %q", got)
	}
}

// dgpvPaired is dgpvGood with a pair on every slot.
const dgpvPaired = `{"tasks":[{"id":"1","serial":false,"paths":["a.go"]},{"id":"2","serial":false,"depends":["1"],"paths":["b.go"]},{"id":"3","serial":false,"paths":["c.go"]}],` +
	`"panel":[{"slots":["primary"],"pair":"opus/flow-medium","reason":"c"},{"slots":["test-proof"],"pair":"opus/flow-low","reason":"d"}],` +
	`"visual":{"verify":"skipped","reason":"e"}}`

// TestPlanCheckDecidesNoPair: a pair the answer names never reaches the written decision, since
// each dispatch takes the pair judge's pick right before it runs.
func TestPlanCheckDecidesNoPair(t *testing.T) {
	t.Parallel()
	args, _, _, out := pcFixture(t)
	stub := newPJStub(t, pcAnswered(`[]`, dgpvPaired))
	if r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	b, err := os.ReadFile(out)
	if err != nil || strings.Contains(string(b), `"pair"`) {
		t.Errorf("decision %s keeps a pair (%v)", b, err)
	}
}

// An oversized plan.md is what the digest cap cuts, never tasks.md.
func TestPlanCheckDigestCapKeepsTasks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, body := range map[string]string{"plan.md": strings.Repeat("p", pjDigestCap), "tasks.md": dgpvPlan} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(pcBuildDigest(root, false)); !strings.Contains(got, dgpvPlan) || !strings.HasSuffix(got, pjTruncated) {
		t.Errorf("digest of %d bytes lost tasks.md or was not cut", len(got))
	}
}
