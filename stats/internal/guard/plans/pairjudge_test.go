package plans

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

var pjCandidateLine = regexp.MustCompile(`(?m)^- (\S+)$`)

// candidates are the pairs the stub's system prompt lists, in order.
func (s pjStub) candidates(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range pjCandidateLine.FindAllStringSubmatch(s.systemPrompt(t), -1) {
		out = append(out, m[1])
	}
	return out
}

var pjAnswer = pjJSON("PAIR: sonnet/flow-low\nREASON: renames only", "")

// TestPairJudgeCandidates: the candidates are the role's base pairs, the
// overlay applied, every effort the row admits kept; marked and opt-in pairs
// are never listed. Each pair shape prints parsed into model and effort.
func TestPairJudgeCandidates(t *testing.T) {
	t.Parallel()
	const row = `{"base":["opus/flow-low","opus/flow-medium","opus/flow-high","sonnet/flow-low","opus/flow-xhigh"],"optin":["sonnet/flow-medium"],"marked":[{"pair":"opus/flow-max","marker":"No-progress escalation"}]}`
	cases := []struct {
		name   string
		policy string
		args   []string
		want   []string
	}{
		{"implementer keeps every base pair", pjPolicy(`"implementer":` + row), []string{"implementer"}, []string{"opus/flow-low", "opus/flow-medium", "opus/flow-high", "sonnet/flow-low", "opus/flow-xhigh"}},
		{"planner keeps every base pair", pjPolicy(`"planner":{"base":["opus/flow-planner@medium","opus/flow-planner@max","sonnet/flow-planner@low"],"optin":[],"marked":[]}`), []string{"planner"}, []string{"opus/flow-planner@medium", "opus/flow-planner@max", "sonnet/flow-planner@low"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := newPJStub(t, pjJSON("PAIR: "+c.want[0]+"\nREASON: r", ""))
			args := append([]string{c.args[0], pjDigest(t, "a plan")}, c.args[1:]...)
			if r := runGuard("pair-judge", args, pjEnv(t, c.policy, stub)); r.Rc != 0 {
				t.Fatalf("rc=%d out=%q, want 0", r.Rc, r.Out)
			}
			if got := stub.candidates(t); !slices.Equal(got, c.want) {
				t.Errorf("candidates = %q, want %q", got, c.want)
			}
		})
	}

	for pair, want := range map[string]string{
		"opus/flow-low":            "opus low judge r (judge ",
		"opus/flow-planner@medium": "opus medium judge r (judge ",
		"sonnet/Explore@low":       "sonnet low judge r (judge ",
	} {
		t.Run("prints "+pair+" parsed", func(t *testing.T) {
			t.Parallel()
			stub := newPJStub(t, pjJSON("PAIR: "+pair+"\nREASON: r", ""))
			policy := pjPolicy(`"explorer":{"base":["` + pair + `","opus/Explore@high"],"optin":[],"marked":[]}`)
			if r := runGuard("pair-judge", []string{"explorer", pjDigest(t, "a plan")}, pjEnv(t, policy, stub)); r.Rc != 0 || !strings.HasPrefix(r.Stdout, want) {
				t.Errorf("rc=%d stdout=%q, want 0 opening %q", r.Rc, r.Stdout, want)
			}
		})
	}
}

// TestPairJudgeJudgesTheDesigner: a designer dispatch is judged among its role's base pairs, never refused (a small
// adjustment round got the role's first pair every time while the role stood outside the judged set).
func TestPairJudgeJudgesTheDesigner(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjJSON("PAIR: opus/flow-low\nREASON: a small adjustment", ""))
	policy := pjPolicy(`"designer":{"base":["opus/flow-medium","opus/flow-low"],"optin":[],"marked":[]}`)
	r := runGuard("pair-judge", []string{"designer", pjDigest(t, "move one icon")}, pjEnv(t, policy, stub))
	if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "opus low judge ") || !stub.ran() {
		t.Errorf("rc=%d stdout=%q ran=%v, want 0, `opus low judge …` and the judge run", r.Rc, r.Stdout, stub.ran())
	}
}

// TestPairJudgeSingle: a role with one candidate prints it as `single` and
// never runs the judge.
func TestPairJudgeSingle(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjAnswer)
	policy := pjPolicy(`"panel-fix":{"base":["opus/flow-low"],"optin":["opus/flow-high"],"marked":[]}`)
	r := runGuard("pair-judge", []string{"panel-fix", pjDigest(t, "a plan")}, pjEnv(t, policy, stub))
	if r.Rc != 0 || r.Stdout != "opus low single the only candidate\n" {
		t.Fatalf("rc=%d stdout=%q, want 0 and `opus low single the only candidate`", r.Rc, r.Stdout)
	}
	if stub.ran() {
		t.Error("the judge ran for a single candidate")
	}
}

// TestPairJudgeSavesThePickBesideTheDigest: the printed line is saved, byte
// for byte, as <key>.pick beside the <key>.md digest, and a later run under
// the same key overwrites it (decision pair-pick-file).
func TestPairJudgeSavesThePickBesideTheDigest(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "pair-judge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := filepath.Join(dir, "task-1-implementer.md")
	if err := os.WriteFile(digest, []byte("a plan"), 0o644); err != nil {
		t.Fatal(err)
	}
	pick := filepath.Join(dir, "task-1-implementer.pick")
	stub := newPJStub(t, pjAnswer)
	for _, pair := range []string{"opus/flow-low", "sonnet/flow-medium"} {
		policy := pjPolicy(`"panel-fix":{"base":["` + pair + `"],"optin":[],"marked":[]}`)
		r := runGuard("pair-judge", []string{"panel-fix", digest}, pjEnv(t, policy, stub))
		if r.Rc != 0 {
			t.Fatalf("%s: rc=%d out=%q, want 0", pair, r.Rc, r.Out)
		}
		if got := mustRead(t, pick); got != r.Stdout {
			t.Errorf("%s: %s = %q, want the printed line %q", pair, pick, got, r.Stdout)
		}
	}
}

// TestPairJudgeRefusalSavesNoPick: a refused call (exit 2) writes no .pick and
// leaves no earlier run's .pick under the key.
func TestPairJudgeRefusalSavesNoPick(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	digest := filepath.Join(dir, "x.md")
	if err := os.WriteFile(digest, []byte("a plan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.pick"), []byte("opus low judge stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := newPJStub(t, pjAnswer)
	if r := runGuard("pair-judge", []string{"pair-judge", digest}, pjEnv(t, guardtest.TestPolicy, stub)); r.Rc != 2 {
		t.Fatalf("rc=%d out=%q, want 2", r.Rc, r.Out)
	}
	if _, err := os.Stat(filepath.Join(dir, "x.pick")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("x.pick: stat err = %v, want not exist", err)
	}
}

// TestPairJudgeTakesThePick: the judge's answer is printed as `judge`; it
// runs on the pair-judge row's pair with the measured flags, its system
// prompt carries the role, its Does line, every candidate and the answer
// format, and its stdin is the digest.
// smoke: core — the judge's pick reaches the printed line
func TestPairJudgeTakesThePick(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjAnswer)
	policy := pjPolicy(`"implementer":{"base":["opus/flow-low","opus/flow-medium","sonnet/flow-low"],"optin":[],"marked":[]}`)
	const digest = "Task 1: rename foo to bar across 40 Markdown files.\n"
	r := runGuard("pair-judge", []string{"implementer", pjDigest(t, digest)}, pjEnv(t, policy, stub))
	if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "sonnet low judge renames only (judge ") {
		t.Fatalf("rc=%d stdout=%q, want 0 opening `sonnet low judge renames only (judge `", r.Rc, r.Stdout)
	}
	argv := strings.Join(stub.argv(t), "\x00")
	for _, want := range [][]string{
		{"-p"}, {"--model", "sonnet"}, {"--effort", "low"}, {"--tools", ""}, {"--setting-sources", ""},
		{"--strict-mcp-config"}, {"--no-session-persistence"}, {"--output-format", "json"},
	} {
		if !strings.Contains("\x00"+argv+"\x00", "\x00"+strings.Join(want, "\x00")+"\x00") {
			t.Errorf("argv %q lacks %q", stub.argv(t), want)
		}
	}
	prompt := stub.systemPrompt(t)
	for _, want := range []string{
		"implementer", "Writes the code for one task, tests first.",
		"- opus/flow-low\n", "- opus/flow-medium\n", "- sonnet/flow-low",
		"PAIR: <one candidate, verbatim>", "REASON: <one line>",
		"The number in a panel-<round>-<slot>, fix-<k>, test-fix-<k> or minor-fix-<k> key or path is a session-wide counter, never how many fix rounds this work has had.",
		"a prompt carrying broke: or a redo/recommit", "escalated/multi-round fixes",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "fix-2 or higher") {
		t.Errorf("system prompt still lists fix-2 or higher as an escalation marker")
	}
	if got := stub.stdin(t); got != digest {
		t.Errorf("stdin = %q, want the digest %q", got, digest)
	}
}

// TestPairJudgeRunsInEnvDir: the judge runs in the guard's working directory.
func TestPairJudgeRunsInEnvDir(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, "pwd -P > '"+"DIR/pwd'\n"+pjAnswer)
	guardtest.WriteExec(t, stub.cmd(), strings.ReplaceAll(mustRead(t, stub.cmd()), "DIR", stub.dir))
	env := pjEnv(t, pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`), stub)
	env.Dir = t.TempDir()
	if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "a plan")}, env); r.Rc != 0 {
		t.Fatalf("rc=%d stdout=%q", r.Rc, r.Stdout)
	}
	want, _ := filepath.EvalSymlinks(env.Dir)
	if got := strings.TrimSpace(mustRead(t, stub.dir+"/pwd")); got != want {
		t.Errorf("judge ran in %q, want %q", got, want)
	}
}

// TestPairJudgeOrphanHoldingPipes: a judge that exits leaving a child holding
// its stdout returns promptly instead of waiting on the child.
func TestPairJudgeOrphanHoldingPipes(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, "/bin/sleep 15 & echo $! > 'DIR/orphan.pid'\n"+pjAnswer)
	guardtest.WriteExec(t, stub.cmd(), strings.ReplaceAll(mustRead(t, stub.cmd()), "DIR", stub.dir))
	env := pjEnv(t, pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`), stub)
	if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "a plan")}, env); r.Rc != 0 {
		t.Fatalf("rc=%d stdout=%q", r.Rc, r.Stdout)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(mustRead(t, stub.dir+"/orphan.pid")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("the guard waited for the orphan %d to exit: %v", pid, err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPairJudgeFallsBack: every judge failure prints the first candidate as
// `fallback` with its cause and exits 0.
func TestPairJudgeFallsBack(t *testing.T) {
	t.Parallel()
	const row = `"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`
	cases := []struct {
		name    string
		answer  string
		policy  string
		missing bool
		timeout time.Duration
		cause   string
	}{
		{name: "missing command", missing: true, policy: pjPolicy(row), cause: "not runnable"},
		{name: "non-zero exit", answer: "exit 1\n", policy: pjPolicy(row), cause: "exit 1"},
		{name: "timeout", answer: "exec sleep 86400\n", policy: pjPolicy(row), timeout: 200 * time.Millisecond, cause: "timed out after 200ms (judge "},
		{name: "no PAIR line", answer: pjJSON("REASON: r", ""), policy: pjPolicy(row), cause: "no PAIR"},
		{name: "pick outside the candidates", answer: pjJSON("PAIR: opus/flow-high\nREASON: r", ""), policy: pjPolicy(row), cause: "outside the candidates"},
		{name: "no pair-judge row", answer: pjAnswer, policy: "{" + row + "}", cause: "no pair-judge pair"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := newPJStub(t, c.answer)
			env := pjEnv(t, c.policy, stub)
			if c.missing {
				env = guardtest.PolicyFlowEnv(t, c.policy, "FLOW_GUARD_REPO_ROOT="+pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD="+stub.dir+"/absent")
			}
			env.PairJudgeTimeout = c.timeout
			// The timeout stub never exits on its own: only the deadline's kill ends the run,
			// and a missing kill fails the package's -timeout rather than a wall-clock bound.
			r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "a plan")}, env)
			if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "opus low fallback ") || !strings.Contains(r.Stdout, c.cause) || strings.Count(r.Stdout, "\n") != 1 {
				t.Fatalf("rc=%d stdout=%q, want 0 and one `opus low fallback …%s…` line", r.Rc, r.Stdout, c.cause)
			}
			if c.name == "no pair-judge row" && stub.ran() {
				t.Error("the judge ran with no pair-judge pair to run on")
			}
		})
	}
}

// TestPairJudgeAppendsThePlan: a prompt file under a worktree holding a change
// reaches the judge followed by that change's plan summary and tasks.
func TestPairJudgeAppendsThePlan(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	digest := filepath.Join(wt, ".flow", "sdd", "pair-judge", "task-1.md")
	guardtest.WriteFile(t, digest, "Tasks: 1\n")
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "changes", "c", "tasks.md"), "- [ ] 1. add the lock")
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "changes", "c", "plan.md"), "## Summary\n\nthe goal\n\n## Approach\n\nthe detail\n")
	stub := newPJStub(t, pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
	policy := pjPolicy(`"implementer":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`)
	if r := runGuard("pair-judge", []string{"implementer", digest}, pjEnv(t, policy, stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	want := "Tasks: 1\n\n## Summary\n\nthe goal\n\n## Tasks (tasks.md)\n\n- [ ] 1. add the lock\n"
	if got := stub.stdin(t); got != want {
		t.Errorf("stdin = %q, want %q", got, want)
	}
}

// TestPairJudgeCapsTheDigest: a digest over 200 KB reaches the judge as its
// first 204800 bytes and a truncation line; a small one reaches it whole.
func TestPairJudgeCapsTheDigest(t *testing.T) {
	t.Parallel()
	policy := pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`)
	big := strings.Repeat("0123456789abcdef", 300*1024/16)
	small := strings.Repeat("x", 1024)
	for digest, want := range map[string]string{
		big:   big[:204800] + "\n[digest truncated at 200 KB]\n",
		small: small,
	} {
		stub := newPJStub(t, pjAnswer)
		if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, digest)}, pjEnv(t, policy, stub)); r.Rc != 0 {
			t.Fatalf("rc=%d out=%q, want 0", r.Rc, r.Out)
		}
		if got := stub.stdin(t); got != want {
			t.Errorf("a %d-byte digest reached the judge as %d bytes ending %q, want %d ending %q",
				len(digest), len(got), got[max(0, len(got)-40):], len(want), want[max(0, len(want)-40):])
		}
	}
}

// TestPairJudgeRefuses: usage errors, an unjudged role, an unreadable digest
// or policy, and a role left with no candidate exit 2 with nothing on stdout.
func TestPairJudgeRefuses(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjAnswer)
	env := pjEnv(t, guardtest.TestPolicy, stub)
	digest := pjDigest(t, "a plan")
	cases := map[string]struct {
		args []string
		env  core.Env
	}{
		"no arguments":      {nil, env},
		"one argument":      {[]string{"implementer"}, env},
		"a third argument":  {[]string{"implementer", digest, "-opus-only"}, env},
		"unreadable digest": {[]string{"implementer", digest + ".absent"}, env},
		"no policy":         {[]string{"implementer", digest}, guardtest.FakeFlowEnvBare(t, "exit 1\n", "FLOW_PAIR_JUDGE_CMD="+stub.cmd())},
		"no candidates": {[]string{"implementer", digest}, pjEnv(t,
			pjPolicy(`"implementer":{"base":[],"optin":["opus/flow-high"],"marked":[]}`), stub)},
	}
	for _, role := range []string{"pair-judge", "no-such-role"} {
		cases["role "+role] = struct {
			args []string
			env  core.Env
		}{[]string{role, digest}, env}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if r := runGuard("pair-judge", c.args, c.env); r.Rc != 2 || r.Stdout != "" {
				t.Errorf("rc=%d out=%q, want 2 and no stdout", r.Rc, r.Out)
			}
		})
	}
	if stub.ran() {
		t.Error("the judge ran on a refused call")
	}
}

// TestPairJudgeRecordsItsSpend pins kan-1119's self-review F12: a judged
// line's reason ends with the call's time and, when the answer carries it,
// its cost; an answer that is not JSON falls back naming that.
func TestPairJudgeRecordsItsSpend(t *testing.T) {
	t.Parallel()
	policy := pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`)
	cases := []struct {
		name, answer, prefix, suffix string
		has, lacks                   []string
	}{
		{"cost", pjJSON("PAIR: sonnet/flow-low\nREASON: renames only", `,"total_cost_usd":0.0123`),
			"sonnet low judge renames only (judge ", "s, $0.0123)\n", nil, nil},
		{"no cost", pjJSON("PAIR: sonnet/flow-low\nREASON: renames only", ""),
			"sonnet low judge renames only (judge ", "s)\n", nil, []string{"$"}},
		{"not JSON", "printf 'PAIR: sonnet/flow-low\\nREASON: r\\n'\n",
			"opus low fallback ", "\n", []string{"not JSON", "(judge "}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := newPJStub(t, c.answer)
			r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "a plan")}, pjEnv(t, policy, stub))
			if r.Rc != 0 || !strings.HasPrefix(r.Stdout, c.prefix) || !strings.HasSuffix(r.Stdout, c.suffix) {
				t.Fatalf("rc=%d stdout=%q, want 0, opening %q and ending %q", r.Rc, r.Stdout, c.prefix, c.suffix)
			}
			for _, s := range c.has {
				if !strings.Contains(r.Stdout, s) {
					t.Errorf("stdout %q lacks %q", r.Stdout, s)
				}
			}
			for _, s := range c.lacks {
				if strings.Contains(r.Stdout, s) {
					t.Errorf("stdout %q carries %q", r.Stdout, s)
				}
			}
		})
	}
}

// TestPairJudgeRunsWithoutAutoMemory: the judge command runs with
// CLAUDE_CODE_DISABLE_AUTO_MEMORY=1, so the cwd project's memory index never
// reaches it.
func TestPairJudgeRunsWithoutAutoMemory(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, `printf '%s' "$CLAUDE_CODE_DISABLE_AUTO_MEMORY" > "$(dirname "$0")/memory"`+"\n"+pjAnswer)
	policy := pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`)
	if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "Task 1.\n")}, pjEnv(t, policy, stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	if got := mustRead(t, stub.dir+"/memory"); got != "1" {
		t.Errorf("CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q in the judge's environment, want 1", got)
	}
}

// TestPairJudgeRunsWithoutTools: the pair judge runs the runner with no tools.
func TestPairJudgeRunsWithoutTools(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjJSON("x", ""))
	rows := map[string][]core.PolicyRow{"pair-judge": {{Pairs: []string{"sonnet/flow-low"}}}}
	pjAsk(pjEnv(t, "{}", stub), rows, "implementer", []pjCandidate{{pair: "opus/flow-low"}}, []byte("d"))
	a := stub.argv(t)
	if i := slices.Index(a, "--tools"); i < 0 || a[i+1] != "" {
		t.Errorf("argv %q", a)
	}
}

// TestPairJudgeRecordsItsHeadlessCall: the judge's own model call -- role,
// pair, cost and duration -- lands on the run's collector, which flow-guard
// posts with the guard run, so Role costs counts it.
func TestPairJudgeRecordsItsHeadlessCall(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjJSON("PAIR: sonnet/flow-low\nREASON: renames only", `,"total_cost_usd":0.0123`))
	env := pjEnv(t, pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low"],"optin":[],"marked":[]}`), stub)
	env.Reasons = &core.Reasons{}
	if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "a plan")}, env); r.Rc != 0 {
		t.Fatalf("rc=%d stdout=%q", r.Rc, r.Stdout)
	}
	h := env.Reasons.Headless()
	if h == nil || h.Role != "pair-judge" || h.Model != "sonnet" || h.Effort != "low" || h.CostUSD == nil {
		t.Fatalf("headless = %+v, want the pair-judge call on sonnet low with its cost", h)
	}
}

// TestJudgeGetsTheAPIKeyFromItsFile: FLOW_HEADLESS_API_KEY_FILE reaches the
// judge child as ANTHROPIC_API_KEY; an empty file falls back with the cause
// and the child never runs.
func TestJudgeGetsTheAPIKeyFromItsFile(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, content string }{{"key", "sk-test\n"}, {"empty", ""}} {
		stub := newPJStub(t, "printf '%s' \"$ANTHROPIC_API_KEY\" > '"+t.TempDir()+"/unused'\nprintf '%s' \"$ANTHROPIC_API_KEY\" > $(dirname $0)/key\n"+pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
		keyFile := filepath.Join(t.TempDir(), "key")
		guardtest.WriteFile(t, keyFile, c.content)
		env := guardtest.PolicyFlowEnv(t, pjPolicy(`"planner":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]},"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`),
			"FLOW_GUARD_REPO_ROOT="+pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD="+stub.cmd(), "FLOW_HEADLESS_API_KEY_FILE="+keyFile)
		env.Environ = pjChildEnviron("")
		r := runGuard("pair-judge", []string{"planner", pjDigest(t, "d")}, env)
		got, _ := os.ReadFile(stub.dir + "/key")
		switch c.name {
		case "key":
			if r.Rc != 0 || string(got) != "sk-test" {
				t.Errorf("rc=%d key=%q err=%q", r.Rc, got, r.Err)
			}
		default:
			if stub.ran() || !strings.Contains(r.Stdout, "unreadable or empty") {
				t.Errorf("ran=%v stdout=%q", stub.ran(), r.Stdout)
			}
		}
	}
}

// TestJudgeKeyFileOffAndDefault: "off" keeps the child on the subscription,
// and the default ~/.config/flow/headless-api-key is used when present.
func TestJudgeKeyFileOffAndDefault(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "default"} {
		stub := newPJStub(t, "printf '%s' \"$ANTHROPIC_API_KEY\" > $(dirname $0)/key\n"+pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
		home := t.TempDir()
		guardtest.WriteFile(t, home+"/.config/flow/headless-api-key", "sk-home\n")
		extra := "HOME=" + home
		want := "sk-home"
		if mode == "off" {
			extra, want = "FLOW_HEADLESS_API_KEY_FILE=off", ""
		}
		env := guardtest.PolicyFlowEnv(t, pjPolicy(`"planner":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]},"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`),
			"FLOW_GUARD_REPO_ROOT="+pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD="+stub.cmd(), extra, "HOME="+home)
		env.Environ = pjChildEnviron("")
		runGuard("pair-judge", []string{"planner", pjDigest(t, "d")}, env)
		if got, _ := os.ReadFile(stub.dir + "/key"); string(got) != want {
			t.Errorf("%s: key %q, want %q", mode, got, want)
		}
	}
}

// TestImplementerOpusLowStandsAsJudged: the implementer's judged opus low pick
// is printed as the judge answered, never swapped for another admitted pair.
func TestImplementerOpusLowStandsAsJudged(t *testing.T) {
	t.Parallel()
	pol := pjPolicy(`"implementer":{"base":["opus/flow-low","sonnet/flow-low","opus/flow-high"],"optin":[],"marked":[]},"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`)
	stub := newPJStub(t, pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
	env := guardtest.PolicyFlowEnv(t, pol, "FLOW_GUARD_REPO_ROOT="+pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD="+stub.cmd())
	if r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "d")}, env); !strings.HasPrefix(r.Stdout, "opus low judge") {
		t.Fatalf("stdout %q, want the judged opus low", r.Stdout)
	}
}

// TestJudgeKeyOnlyForAnthropicBaseURL: the headless key reaches the judge
// child only when the child's ANTHROPIC_BASE_URL is unset or Anthropic's own
// API host; any other vendor runs on the session's own credentials, so the
// Anthropic key is never sent to it. Hosts compare exactly, never by substring.
func TestJudgeKeyOnlyForAnthropicBaseURL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ base, want string }{
		{"", "sk-dummy"},
		{"https://api.anthropic.com", "sk-dummy"},
		{"https://API.anthropic.com:443/", "sk-dummy"},
		{"https://example.invalid/apps/anthropic", ""},
		{"https://api.anthropic.com.evil.example", ""},
		{"https://evil.example/api.anthropic.com", ""},
		{"not a url", ""},
	} {
		stub := newPJStub(t, "printf '%s' \"$ANTHROPIC_API_KEY\" > $(dirname $0)/key\n"+pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
		keyFile := filepath.Join(t.TempDir(), "key")
		guardtest.WriteFile(t, keyFile, "sk-dummy\n")
		env := guardtest.PolicyFlowEnv(t, pjPolicy(`"planner":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]},"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`),
			"FLOW_GUARD_REPO_ROOT="+pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD="+stub.cmd(), "FLOW_HEADLESS_API_KEY_FILE="+keyFile)
		env.Environ = pjChildEnviron(c.base)
		runGuard("pair-judge", []string{"planner", pjDigest(t, "d")}, env)
		if got, _ := os.ReadFile(stub.dir + "/key"); string(got) != c.want {
			t.Errorf("base %q: key %q, want %q", c.base, got, c.want)
		}
	}
}

// pjChildEnviron is the process environment without any ANTHROPIC_* entry,
// plus ANTHROPIC_BASE_URL=base when base is set: a judge child's environment
// independent of the session running the tests.
func pjChildEnviron(base string) func() []string {
	return func() []string {
		var out []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "ANTHROPIC_") {
				out = append(out, kv)
			}
		}
		if base != "" {
			out = append(out, "ANTHROPIC_BASE_URL="+base)
		}
		return out
	}
}

// TestJudgeArgvGolden pins the whole headless argv both judges -- pair-judge
// (no tools) and plan-check (Read,Grep,Glob) -- hand the runner, which
// pjClaudeArgv alone builds.
func TestJudgeArgvGolden(t *testing.T) {
	t.Parallel()
	for _, tools := range []string{"", "Read,Grep,Glob"} {
		stub := newPJStub(t, pjJSON("x", ""))
		rows := map[string][]core.PolicyRow{"decider": {{Pairs: []string{"opus/flow-medium"}}}}
		pjRun(pjEnv(t, "{}", stub), rows, "decider", "SYS", []byte("d"), tools, time.Minute)
		want := []string{"-p", "--model", "opus", "--effort", "medium", "--tools", tools, "--setting-sources", "",
			"--strict-mcp-config", "--no-session-persistence", "--output-format", "json", "--system-prompt", "SYS"}
		if got := stub.argv(t); !slices.Equal(got, want) {
			t.Errorf("tools %q: argv\n%q\nwant\n%q", tools, got, want)
		}
	}
}

func TestPairJudgeCrossHarnessFiltering(t *testing.T) {
	t.Parallel()
	policy := pjPolicy(`"implementer":{"base":["opus/flow-medium","sonnet/flow-low","agy/flash","agy/pro"],"optin":[],"marked":[]}`)
	sysOf := func(stub pjStub) string {
		a := stub.argv(t)
		if i := slices.Index(a, "--system-prompt"); i >= 0 && i+1 < len(a) {
			return a[i+1]
		}
		return ""
	}

	// Claude harness sees only Claude pairs (never agy/*).
	claudeStub := newPJStub(t, pjJSON("PAIR: sonnet/flow-low\nREASON: simple task", ""))
	r := runGuard("pair-judge", []string{"implementer", pjDigest(t, "rename a flag")}, pjEnv(t, policy, claudeStub))
	if r.Rc != 0 || !strings.HasPrefix(r.Out, "sonnet low judge simple task") {
		t.Fatalf("claude pick: rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	if strings.Contains(sysOf(claudeStub), "agy/") {
		t.Errorf("claude judge saw agy pairs:\n%s", sysOf(claudeStub))
	}

	// Antigravity harness uses Claude's pair-judge to pick only from agy/* tiers (no effort).
	agyStub := newPJStub(t, pjJSON("PAIR: agy/flash\nREASON: routine edit", ""))
	r = runGuard("pair-judge", []string{"--harness", "antigravity", "implementer", pjDigest(t, "update docs")}, pjEnv(t, policy, agyStub))
	if r.Rc != 0 || !strings.HasPrefix(r.Out, "flash default judge routine edit") {
		t.Fatalf("agy pick: rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	sys := sysOf(agyStub)
	if !strings.Contains(sys, "agy/flash") || !strings.Contains(sys, "agy/pro") || strings.Contains(sys, "opus/flow-medium") {
		t.Errorf("agy judge saw wrong candidates:\n%s", sys)
	}

	// Fallback when role has no agy/* pairs: picks from all available agy/* tiers.
	claudeOnly := pjPolicy(`"implementer":{"base":["opus/flow-medium"],"optin":[],"marked":[]}`)
	agyFallbackStub := newPJStub(t, pjJSON("PAIR: agy/pro\nREASON: fallback", ""))
	r = runGuard("pair-judge", []string{"--harness", "antigravity", "implementer", pjDigest(t, "complex change")}, pjEnv(t, claudeOnly, agyFallbackStub))
	if r.Rc != 0 || !strings.HasPrefix(r.Out, "pro default judge fallback") {
		t.Fatalf("agy fallback: rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	if sys := sysOf(agyFallbackStub); !strings.Contains(sys, "agy/flash_lite") || !strings.Contains(sys, "agy/pro") {
		t.Errorf("agy fallback did not offer all tiers:\n%s", sys)
	}

	// Fallback when role has only agy/* pairs on Claude harness: picks from all available Claude pairs.
	agyOnly := pjPolicy(`"implementer":{"base":["agy/flash"],"optin":[],"marked":[]},"fixer":{"base":["sonnet/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`)
	claudeFallbackStub := newPJStub(t, pjJSON("PAIR: sonnet/flow-low\nREASON: fallback", ""))
	r = runGuard("pair-judge", []string{"implementer", pjDigest(t, "simple fix")}, pjEnv(t, agyOnly, claudeFallbackStub))
	if r.Rc != 0 || !strings.HasPrefix(r.Out, "sonnet low judge fallback") {
		t.Fatalf("claude fallback: rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	if sys := sysOf(claudeFallbackStub); !strings.Contains(sys, "sonnet/flow-low") || strings.Contains(sys, "agy/") {
		t.Errorf("claude fallback saw wrong candidates:\n%s", sys)
	}
}

// TestPairJudgePromptCheapAndDearGuidance: the judge's system prompt places
// routine implementation, bounded UI fixes and first-pass visual verification
// at the cheap end, and escalated/multi-round fixes at the dear end.
func TestPairJudgePromptCheapAndDearGuidance(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjAnswer)
	policy := pjPolicy(`"fixer":{"base":["sonnet/flow-low","opus/flow-low"],"optin":[],"marked":[]}`)
	if r := runGuard("pair-judge", []string{"fixer", pjDigest(t, "fix padding")}, pjEnv(t, policy, stub)); r.Rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	sys := stub.systemPrompt(t)
	for _, want := range []string{
		"routine single-task implementation",
		"bounded UI/copy/style fixes",
		"first-pass visual verification",
		"escalated/multi-round fixes",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q:\n%s", want, sys)
		}
	}
}

// TestPairJudgeOperatorOptIn: a digest's single column-0 `Pair: <model> <effort>` line naming one of
// the role's opt-in pairs is dispatched as `operator` with no judge call; any other Pair line is
// ignored, the judge runs, and the printed reason says so.
func TestPairJudgeOperatorOptIn(t *testing.T) {
	t.Parallel()
	const row = `"operator-asked":{"base":["opus/flow-low","opus/flow-medium"],"optin":["fable/flow-high","sonnet/Explore@low"],"marked":[]}`
	cases := []struct {
		name    string
		policy  string
		digest  string
		want    string // stdout prefix
		judged  bool
		reasonY string // text the printed reason must carry
	}{
		{"opt-in pair honored without a judge", row, "work\nPair: fable high\n", "fable high operator ", false, "operator opt-in"},
		{"model case ignored", row, "Pair: Fable high\n", "fable high operator ", false, "operator opt-in"},
		{"effort case ignored", row, "Pair: fable High\n", "fable high operator ", false, "operator opt-in"},
		{"typed opt-in pair honored", row, "Pair: sonnet low\nwork\n", "sonnet low operator ", false, "operator opt-in"},
		{"pair not in the opt-in list ignored", row, "Pair: fable max\n", "opus low judge ", true, "Pair line ignored"},
		{"two Pair lines ignored", row, "Pair: fable high\nPair: fable high\n", "opus low judge ", true, "Pair line ignored"},
		{"extra tokens ignored", row, "Pair: fable high now\n", "opus low judge ", true, "Pair line ignored"},
		{"base pair named ignored", row, "Pair: opus medium\n", "opus low judge ", true, "Pair line ignored"},
		{"indented Pair line is no Pair line", row, "  Pair: fable high\n", "opus low judge ", true, ""},
		{"role with no opt-in", `"operator-asked":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`, "Pair: fable high\n", "opus low judge ", true, "Pair line ignored"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := newPJStub(t, pjJSON("PAIR: opus/flow-low\nREASON: r", ""))
			digest := pjDigest(t, c.digest)
			r := runGuard("pair-judge", []string{"operator-asked", digest}, pjEnv(t, pjPolicy(c.policy), stub))
			if saved := mustRead(t, strings.TrimSuffix(digest, ".md")+".pick"); saved != r.Stdout {
				t.Errorf("saved pick %q, want the printed %q", saved, r.Stdout)
			}
			if r.Rc != 0 || !strings.HasPrefix(r.Stdout, c.want) || !strings.Contains(r.Stdout, c.reasonY) {
				t.Errorf("rc=%d stdout=%q, want 0 opening %q carrying %q", r.Rc, r.Stdout, c.want, c.reasonY)
			}
			if stub.ran() != c.judged {
				t.Errorf("judge ran = %v, want %v", stub.ran(), c.judged)
			}
		})
	}
}

// TestPairJudgeOperatorPairIgnoredOnAntigravity: opt-in pairs are Claude Code pairs, so the Pair
// line is ignored under --harness antigravity and the normal pick runs.
func TestPairJudgeOperatorPairIgnoredOnAntigravity(t *testing.T) {
	t.Parallel()
	stub := newPJStub(t, pjJSON("PAIR: agy/flash\nREASON: r", ""))
	policy := pjPolicy(`"operator-asked":{"base":["opus/flow-low"],"optin":["fable/flow-high"],"marked":[]}`)
	r := runGuard("pair-judge", []string{"--harness", "antigravity", "operator-asked", pjDigest(t, "Pair: fable high\n")}, pjEnv(t, policy, stub))
	if r.Rc != 0 || strings.Contains(r.Stdout, " operator ") || !strings.Contains(r.Stdout, "Pair line ignored") || !stub.ran() {
		t.Errorf("rc=%d stdout=%q ran=%v, want 0, a judged pick naming the ignored Pair line", r.Rc, r.Stdout, stub.ran())
	}
}
