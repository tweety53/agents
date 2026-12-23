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
	guardtest.WriteFile(t, wt+"/.flow/project.md", "## visual verification\n\n| Setting | Value |\n")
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

const dgpvGood = `{"tasks":[{"id":"1","depends":[],"paths":["a.go"]},{"id":"2","depends":["1"],"paths":["b.go"]},{"id":"3","depends":[],"paths":["c.go"]}],` +
	`"panel":[{"slots":["primary"],"reason":"c"},{"slots":["test-proof"],"reason":"d"}],` +
	`"visual":{"verify":"skipped","reason":"e"}}`

const pcReport = "**F1** [finding] tasks.md:3 — a gap\n**F2** [advisory] design.md:1 — a nit\nPLAN-CHECK-FINDINGS 1\n"

func pcAnswer(report, decision string) string {
	return report + "===DECISION===\n" + decision + "\n"
}

// pcFixture is dgpvFixture plus the plan-check call's arguments.
func pcFixture(t *testing.T) (args []string, wt, out string) {
	t.Helper()
	wt, root, out := dgpvFixture(t)
	return []string{wt, root, out}, wt, out
}

// TestPlanCheckWritesReportAndDecision: the answer is split at the
// ===DECISION=== line; the report lands in the worktree's plan-check.md, the
// decision in today's schema.
func TestPlanCheckWritesReportAndDecision(t *testing.T) {
	t.Parallel()
	args, wt, out := pcFixture(t)
	stub := newPJStub(t, pjJSON(pcAnswer(pcReport, dgpvGood), ""))
	r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 {
		t.Fatalf("rc=%d stdout=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md"))
	if !strings.HasSuffix(strings.TrimSpace(string(b)), "PLAN-CHECK-FINDINGS 1") || strings.Contains(string(b), "===DECISION===") {
		t.Errorf("report %q", b)
	}
	if d := dgpvRead(t, out); len(d.Tasks) != 3 || d.Visual.Verify != "skipped" || d.Overrides == nil {
		t.Errorf("decision %+v", d)
	}
	if !strings.Contains(r.Stdout, "plan-check (judge):") {
		t.Errorf("stdout %q does not name the judge as the source", r.Stdout)
	}
	if !strings.Contains(r.Stdout, " · 3 tasks · panel ") || strings.Contains(r.Stdout, "gated") {
		t.Errorf("stdout %q names a gated review, or lacks the tasks and panel", r.Stdout)
	}
}

// TestPlanCheckBlocksOnTimeout: a runner past the limit, asked twice, blocks: exit 1, one stderr line, nothing written.
func TestPlanCheckBlocksOnTimeout(t *testing.T) {
	t.Parallel()
	args, wt, out := pcFixture(t)
	stub := newPJStub(t, core.Result{Code: -1, Err: context.DeadlineExceeded})
	env := pjEnv(t, pjPolicy(dgpvPolicy), stub)
	r := runGuard("plan-check", args, env)
	if r.Rc != 1 || r.Stdout != "" || !strings.Contains(r.Err, "the run is blocked") || stub.calls() != "2" {
		t.Fatalf("rc=%d stdout=%q err=%q, want 1, nothing on stdout and the block named", r.Rc, r.Stdout, r.Err)
	}
	for _, p := range []string{out, filepath.Join(wt, ".flow", "sdd", "plan-check.md")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("a blocked check wrote %s", p)
		}
	}
}

// TestPlanCheckPartialFallbacks: a bad last report line falls back the report
// alone; a rejected decision or no separator blocks.
func TestPlanCheckPartialFallbacks(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer                       core.Result
		reportNotRun, decisionFallbk bool
	}{
		"bad last line":   {pjJSON(pcAnswer("findings\nmaybe\n", dgpvGood), ""), true, false},
		"bad decision":    {pjJSON(pcAnswer(pcReport, `{"tasks":[]}`), ""), false, true},
		"no separator":    {pjJSON(pcReport+dgpvGood, ""), true, true},
		"clean report ok": {pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", dgpvGood), ""), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, wt, out := pcFixture(t)
			stub := newPJStub(t, c.answer)
			r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
			if c.decisionFallbk { // a bad decision blocks, never falls back
				if _, err := os.Stat(out); r.Rc != 1 || !os.IsNotExist(err) {
					t.Errorf("rc=%d err=%q, want 1 and no decision written", r.Rc, r.Err)
				}
				return
			}
			if r.Rc != 0 {
				t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
			}
			b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md"))
			if got := strings.HasSuffix(strings.TrimSpace(string(b)), "PLAN-CHECK-NOT-RUN"); got != c.reportNotRun {
				t.Errorf("not-run=%v, want %v: %q", got, c.reportNotRun, b)
			}
		})
	}
}

// TestPlanCheckRunsToolLess: the runner gets --tools "" (no codebase reads) and the
// worktree as cwd, whatever directory the guard runs from.
func TestPlanCheckRunsToolLess(t *testing.T) {
	t.Parallel()
	args, wt, _ := pcFixture(t)
	stub := newPJStub(t, pjJSON(pcAnswer(pcReport, dgpvGood), ""))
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

// TestPlanCheckDecisionChecks: through plan-check, a failed call or a decision breaking
// a rule blocks: exit 1, nothing written, one stderr line naming why.
func TestPlanCheckDecisionChecks(t *testing.T) {
	t.Parallel()
	swap := func(old, new string) core.Result {
		return pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", strings.Replace(dgpvGood, old, new, 1)), "")
	}
	for name, c := range map[string]struct {
		policy string
		answer core.Result
		cause  string
	}{
		"no pair":             {pjPolicy(`"pair-judge":{"base":["opus/flow-low"],"optin":[],"marked":[]}`), pjJSON("", ""), "no decider pair"},
		"command fails":       {pjPolicy(dgpvPolicy), core.Result{Code: 3}, "exit 3"},
		"not an object":       {pjPolicy(dgpvPolicy), pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", "no idea"), ""), "not a JSON object"},
		"task missing":        {pjPolicy(dgpvPolicy), swap(`,{"id":"3","depends":[],"paths":["c.go"]}`, ``), "task 3 is not in tasks"},
		"no primary":          {pjPolicy(dgpvPolicy), swap(`{"slots":["primary"],"reason":"c"},`, ``), "the panel lacks primary"},
		"unknown task":        {pjPolicy(dgpvPolicy), swap(`"id":"3"`, `"id":"9"`), "tasks entry 3 names task 9, which the plan lacks"},
		"task twice":          {pjPolicy(dgpvPolicy), swap(`"id":"3"`, `"id":"2"`), "task 2 is in tasks twice"},
		"later dependency":    {pjPolicy(dgpvPolicy), swap(`"depends":[]`, `"depends":["2"]`), "task 1 depends on 2, which is not an earlier task"},
		"no paths":            {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `[]`), "task 3 names no paths"},
		"dot path":            {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["c.go","."]`), "task 3 names path \".\", which is not repo-relative (absolute, `.` or `../`)"},
		"absolute path":       {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["/etc/c.go"]`), "task 3 names path \"/etc/c.go\", which is not repo-relative (absolute, `.` or `../`)"},
		"parent path":         {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `["a/../../c.go"]`), "task 3 names path \"a/../../c.go\", which is not repo-relative (absolute, `.` or `../`)"},
		"empty path":          {pjPolicy(dgpvPolicy), swap(`["c.go"]`, `[" "]`), "task 3 names path \" \", which is not repo-relative (absolute, `.` or `../`)"},
		"two slots":           {pjPolicy(dgpvPolicy), swap(`["primary"]`, `["primary","test-proof"]`), "panel entry 1 holds 2 slots, want one"},
		"no slots":            {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `[]`), "panel entry 2 holds 0 slots, want one"},
		"slot not in catalog": {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `["mutation"]`), "mutation, which the catalog lacks"},
		"slot twice":          {pjPolicy(dgpvPolicy), swap(`["test-proof"]`, `["primary"]`), "slot primary is in the panel twice"},
		"visual disagrees":    {pjPolicy(dgpvPolicy), swap(`"skipped"`, `"not configured"`), "disagrees with the project"},
		"unknown visual word": {pjPolicy(dgpvPolicy), swap(`"skipped"`, `"maybe"`), "is not required, skipped or not configured"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wt, root, out := dgpvFixture(t)
			r := runGuard("plan-check", []string{wt, root, out}, pjEnv(t, c.policy, newPJStub(t, c.answer)))
			if r.Rc != 1 || r.Stdout != "" || !strings.Contains(r.Err, c.cause) || strings.Count(r.Err, "\n") != 1 {
				t.Fatalf("rc=%d stdout=%q err=%q, want a block and one stderr line naming %q", r.Rc, r.Stdout, r.Err, c.cause)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("a blocked check wrote %s", out)
			}
		})
	}
}

// TestPlanCheckRefuses: usage and an unreadable or task-less
// tasks.md, and a missing or empty plan.md, exit 2 with nothing on stdout and no decision written.
func TestPlanCheckRefuses(t *testing.T) {
	t.Parallel()
	wt, root, out := dgpvFixture(t)
	env := pjEnv(t, pjPolicy(dgpvPolicy), newPJStub(t, pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", dgpvGood), "")))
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
		stub := newPJStub(t, pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", dgpvGood), ""))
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
	} {
		wt, root, out := dgpvFixture(t)
		root = filepath.Join(root, "chg")
		guardtest.WriteFile(t, root+"/tasks.md", c[1])
		guardtest.WriteFile(t, root+"/plan.md", dgpvPlanMD)
		stub := newPJStub(t, pjJSON(pcAnswer("PLAN-CHECK-CLEAN\n", dgpvGood), ""))
		env := pjEnvWith(t, pjFlow("{"+dgpvPolicy+"}", c[0]), stub)
		if r := runGuard("plan-check", []string{wt, root, out}, env); r.Rc != 0 || !stub.ran() {
			t.Errorf("%s: rc=%d ran=%v err=%q, want 0 and a judge run", name, r.Rc, stub.ran(), r.Err)
		}
	}
}

// TestPlanCheckNamesTheFallbackPart: a report with no verdict line falls back
// the report alone, and the stderr line says so.
func TestPlanCheckNamesTheFallbackPart(t *testing.T) {
	t.Parallel()
	args, _, _ := pcFixture(t)
	r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), newPJStub(t, pjJSON(pcAnswer("no verdict\n", dgpvGood), ""))))
	if r.Rc != 0 || !strings.Contains(r.Err, "fallback report —") {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
}

// TestPlanCheckDigest: the model is shown the visual declaration, then plan.md
// and tasks.md whole; no section of plan.md is required.
func TestPlanCheckDigest(t *testing.T) {
	t.Parallel()
	args, _, _ := pcFixture(t)
	stub := newPJStub(t, pjJSON(pcAnswer(pcReport, dgpvGood), ""))
	if r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	want := "## The project declares `## visual verification`: yes\n\n## Tasks (tasks.md)\n\n" + dgpvPlan + "\n\n## Plan (plan.md)\n\n" + dgpvPlanMD + "\n"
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
	one := core.PlanDecision{Tasks: []core.DecisionTask{{Id: "1", Paths: []string{"a"}}}, Panel: panel}
	one.Visual.Verify = "not configured"
	two := one
	two.Tasks = append(two.Tasks, core.DecisionTask{Id: "2", Depends: []string{"1"}, Paths: []string{"a"}})
	if got := dgpvInvalid(one, []TaskBody{{Id: "1"}}, false); got != "" {
		t.Errorf("one task: dgpvInvalid = %q", got)
	}
	if got := dgpvInvalid(two, []TaskBody{{Id: "1"}, {Id: "2"}}, false); got != "" {
		t.Errorf("two tasks: dgpvInvalid = %q", got)
	}
}

const pcSecondReport = "**F1** [finding] tasks.md:3 — closes with: plan — a gap\n" +
	"**F2** [finding] tasks.md:9 — closes with: plan — no task checks the flag — the evidence\n" +
	"**F3** [advisory] design.md:1 — closes with: running it — the migration is untried\n\nPLAN-CHECK-FINDINGS 3\n"

// pcSeq is a judge stub answering its first call with first and every later one with then.
func pcSeq(t *testing.T, first, then core.Result) *pjStub {
	t.Helper()
	return newPJStub(t, first, then)
}

// TestPlanCheckRetriesAReportWithNoTerminalLine (KAN-1130): the first answer whose report ends in no
// PLAN-CHECK-* line is not accepted — the judge is asked once more with the terminal line named, and
// a usable second answer is the result.
func TestPlanCheckRetriesAReportWithNoTerminalLine(t *testing.T) {
	t.Parallel()
	args, wt, _ := pcFixture(t)
	stub := pcSeq(t, pjJSON(pcAnswer("some prose, no terminal line\n", dgpvGood), ""), pjJSON(pcAnswer(pcSecondReport, dgpvGood), ""))
	r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 || stub.calls() != "2" || !strings.Contains(strings.Join(stub.argv(t), " "), "must be exactly PLAN-CHECK-CLEAN or PLAN-CHECK-FINDINGS") ||
		!strings.Contains(r.Stdout, "plan-check (judge):") {
		t.Fatalf("rc=%d calls=%s stdout=%q err=%q", r.Rc, stub.calls(), r.Stdout, r.Err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md")); !strings.Contains(string(b), "no task checks the flag") {
		t.Errorf("report %q is not the second answer", b)
	}
	// A first answer that already ends right is asked once.
	args2, _, _ := pcFixture(t)
	one := pcSeq(t, pjJSON(pcAnswer(pcReport, dgpvGood), ""), pjJSON(pcAnswer("bad\n", dgpvGood), ""))
	if r := runGuard("plan-check", args2, pjEnv(t, pjPolicy(dgpvPolicy), one)); r.Rc != 0 || one.calls() != "1" {
		t.Errorf("a good first answer: rc=%d calls=%s", r.Rc, one.calls())
	}
}

// TestPlanCheckAsksTheModelAtMostTwice: answers with no terminal line and no usable decision cost two
// model calls in all, never four, and the second names why the first could not be used.
func TestPlanCheckAsksTheModelAtMostTwice(t *testing.T) {
	t.Parallel()
	args, _, _ := pcFixture(t)
	bad := pjJSON(pcAnswer("no terminal line\n", `{"tasks":[]}`), "")
	stub := pcSeq(t, bad, bad)
	r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 1 || stub.calls() != "2" || !strings.Contains(strings.Join(stub.argv(t), " "), "Your previous answer could not be used: plan-check decision rejected") {
		t.Fatalf("rc=%d calls=%s err=%q argv=%q", r.Rc, stub.calls(), r.Err, stub.argv(t))
	}
}

// TestPlanCheckDerivesTheTerminalLine: after the retry, a body that still ends in no terminal line but
// holds finding lines is parsed, never discarded.
func TestPlanCheckDerivesTheTerminalLine(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ body, last string }{
		"findings": {"**F1** [finding] tasks.md:3 — a gap\n**F2** [advisory] design.md:1 — a nit\n", "PLAN-CHECK-FINDINGS 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, wt, _ := pcFixture(t)
			bad := pjJSON(pcAnswer(c.body, dgpvGood), "")
			stub := pcSeq(t, bad, bad)
			r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
			b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md"))
			if r.Rc != 0 || stub.calls() != "2" || !strings.HasSuffix(strings.TrimSpace(string(b)), c.last) || !strings.Contains(r.Stdout, c.last+" ") {
				t.Fatalf("rc=%d calls=%s report=%q stdout=%q", r.Rc, stub.calls(), b, r.Stdout)
			}
		})
	}
}

// TestPlanCheckAdvisoryIsNotAFinding: an `advisory` line is an idea, never owed a fix, so it never
// counts toward `PLAN-CHECK-FINDINGS` — the terminal line the triage dispatch keys on — whether
// the answer's own terminal line counted it or the guard derives one.
func TestPlanCheckAdvisoryIsNotAFinding(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ body, last string }{
		"model counted it":  {"**F1** [advisory] design.md:1 — an idea\nPLAN-CHECK-FINDINGS 1\n", "PLAN-CHECK-CLEAN"},
		"derived":           {"**F1** [advisory] design.md:1 — an idea\n", "PLAN-CHECK-CLEAN"},
		"mixed, model said": {"**F1** [finding] tasks.md:3 — a gap\n**F2** [advisory] design.md:1 — an idea\nPLAN-CHECK-FINDINGS 2\n", "PLAN-CHECK-FINDINGS 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, wt, _ := pcFixture(t)
			ans := pjJSON(pcAnswer(c.body, dgpvGood), "")
			r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), pcSeq(t, ans, ans)))
			b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md"))
			if r.Rc != 0 || !strings.HasSuffix(strings.TrimSpace(string(b)), c.last) {
				t.Fatalf("rc=%d report=%q stdout=%q", r.Rc, b, r.Stdout)
			}
		})
	}
}

// TestPlanCheckUnusableAnswersAreNotRun: two answers with no terminal line and nothing to derive one from give the
// PLAN-CHECK-NOT-RUN, in the report and on stdout, never a clean report.
func TestPlanCheckUnusableAnswersAreNotRun(t *testing.T) {
	t.Parallel()
	args, wt, _ := pcFixture(t)
	bad := pjJSON(pcAnswer("just thoughts\n", dgpvGood), "")
	stub := pcSeq(t, bad, bad)
	r := runGuard("plan-check", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	b, _ := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "plan-check.md"))
	if r.Rc != 0 || stub.calls() != "2" || !strings.Contains(r.Stdout, ": PLAN-CHECK-NOT-RUN · ") ||
		!strings.HasSuffix(string(b), "could not be used\nPLAN-CHECK-NOT-RUN\n") {
		t.Fatalf("rc=%d calls=%s stdout=%q report=%q", r.Rc, stub.calls(), r.Stdout, b)
	}
}

// pcPairPolicy gives the implementer and panel-reviewer roles two base pairs each.
var pcPairPolicy = pjPolicy(dgpvPolicy,
	`"implementer":{"base":["opus/flow-low","sonnet/flow-medium"],"optin":["opus/flow-high"],"marked":[]}`,
	`"panel-reviewer":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`)

// dgpvPaired is dgpvGood with a pair on every slot, as an earlier decider wrote them.
const dgpvPaired = `{"tasks":[{"id":"1","paths":["a.go"]},{"id":"2","depends":["1"],"paths":["b.go"]},{"id":"3","paths":["c.go"]}],` +
	`"panel":[{"slots":["primary"],"pair":"opus/flow-medium","reason":"c"},{"slots":["test-proof"],"pair":"opus/flow-low","reason":"d"}],` +
	`"visual":{"verify":"skipped","reason":"e"}}`

// TestPlanCheckDecidesNoPair: the decider is shown no allowed pairs, and every pair an answer
// names (a slot's, inside the role's pairs or not) is dropped from the written
// decision, since each dispatch takes the pair judge's pick right before it runs.
func TestPlanCheckDecidesNoPair(t *testing.T) {
	t.Parallel()
	args, _, out := pcFixture(t)
	answer := strings.Replace(dgpvPaired, `"pair":"opus/flow-medium"`, `"pair":"opus/flow-high"`, 1)
	stub := newPJStub(t, pjJSON(pcAnswer(pcReport, answer), ""))
	if r := runGuard("plan-check", args, pjEnv(t, pcPairPolicy, stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	d := dgpvRead(t, out)
	for _, e := range d.Panel {
		if e.Pair != "" {
			t.Errorf("decision entry %+v keeps a pair", e)
		}
	}
	if strings.Contains(stub.stdin(t), "## Allowed pairs") {
		t.Error("digest offers allowed pairs")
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
