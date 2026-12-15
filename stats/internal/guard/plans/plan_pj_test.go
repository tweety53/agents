package plans

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// pjJudgeRow is the pair-judge role's seeded row, as 0065 seeds it.
const pjJudgeRow = `"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}`

// pjPolicy is a `flow policy get` answer carrying the pair-judge row beside
// the given role rows.
func pjPolicy(rows ...string) string {
	return "{" + strings.Join(append(rows, pjJudgeRow), ",") + "}"
}

// pjStub is a fake judge command: each run records its call and stdin and
// takes the next answer, the last one repeating.
type pjStub struct {
	mu      sync.Mutex
	answers []core.Result
	runs    []core.Call
	stdins  []string
}

// pjJudgeCmd is the judge's path, FLOW_PAIR_JUDGE_CMD in every pjEnv.
const pjJudgeCmd = "/fake/judge"

func newPJStub(t *testing.T, answers ...core.Result) *pjStub {
	t.Helper()
	return &pjStub{answers: answers}
}

func (s *pjStub) cmd() string { return pjJudgeCmd }

func (s *pjStub) run(c core.Call) core.Result {
	var in []byte
	if c.Stdin != nil {
		in, _ = io.ReadAll(c.Stdin)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, c)
	s.stdins = append(s.stdins, string(in))
	r := s.answers[min(len(s.runs), len(s.answers))-1]
	return r
}

// ran is whether the stub was invoked at all.
func (s *pjStub) ran() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs) > 0
}

// calls is how many times the stub ran.
func (s *pjStub) calls() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strconv.Itoa(len(s.runs))
}

// last is the stub's latest call and its stdin.
func (s *pjStub) last(t *testing.T) (core.Call, string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.runs) == 0 {
		t.Fatal("the judge was never run")
	}
	return s.runs[len(s.runs)-1], s.stdins[len(s.stdins)-1]
}

func (s *pjStub) argv(t *testing.T) []string {
	t.Helper()
	c, _ := s.last(t)
	return c.Args
}

func (s *pjStub) stdin(t *testing.T) string {
	t.Helper()
	_, in := s.last(t)
	return in
}

// envVal is NAME's value in the latest call's environment, the last entry
// winning as it does for a child process; "" when unset.
func (s *pjStub) envVal(t *testing.T, name string) string {
	t.Helper()
	c, _ := s.last(t)
	v := ""
	for _, kv := range c.Env {
		if k, val, _ := strings.Cut(kv, "="); k == name {
			v = val
		}
	}
	return v
}

// systemPrompt is the value the stub was given after --system-prompt.
func (s *pjStub) systemPrompt(t *testing.T) string {
	t.Helper()
	a := s.argv(t)
	i := slices.Index(a, "--system-prompt")
	if i < 0 || i+1 >= len(a) {
		t.Fatalf("argv %q carries no --system-prompt value", a)
	}
	return a[i+1]
}

// pjRepoRoot is the agents checkout these tests run in, whose roles table
// the guard reads the Does line from.
func pjRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// pjFlow answers `flow policy get` with policy and `flow state get …` with
// state ("" fails it); every other flow call exits 1.
func pjFlow(policy, state string) func(args []string) core.Result {
	return func(args []string) core.Result {
		switch {
		case len(args) >= 2 && args[0] == "policy" && args[1] == "get" && policy != "":
			return core.Result{Stdout: []byte(policy + "\n")}
		case len(args) >= 2 && args[0] == "state" && args[1] == "get" && state != "":
			return core.Result{Stdout: []byte(state + "\n")}
		}
		return core.Result{Code: 1}
	}
}

// pjEnv is an env whose `flow` answers policy with policy, whose judge
// command is stub, and whose repository root is this checkout.
func pjEnv(t *testing.T, policy string, stub *pjStub, over ...string) core.Env {
	t.Helper()
	return pjEnvWith(t, pjFlow(policy, ""), stub, over...)
}

// pjEnvWith is pjEnv with flow answering as flow does, and NAME=value
// pairs in over laid on the variables. Nothing reads the process
// environment, and no command runs: flow and the judge are fakes, and any
// other command never starts.
func pjEnvWith(t *testing.T, flow func(args []string) core.Result, stub *pjStub, over ...string) core.Env {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "flow"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"PATH": bin, "FLOW_GUARD_REPO_ROOT": pjRepoRoot(t), "FLOW_PAIR_JUDGE_CMD": stub.cmd()}
	for _, kv := range over {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	return core.Env{
		Getenv:    func(k string) string { return vars[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Environ:   func() []string { return []string{"PATH=" + bin} },
		Exec: func(c core.Call) core.Result {
			switch c.Name {
			case filepath.Join(bin, "flow"):
				return flow(c.Args)
			case stub.cmd():
				return stub.run(c)
			}
			return core.Result{Code: 126, Err: errors.New("fork/exec " + c.Name + ": no such file or directory")}
		},
	}
}

// pjDigest writes body to a digest file and returns its path.
func pjDigest(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "digest.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// pjJSON is the judge's text as `claude -p --output-format json` prints
// it, with extra JSON fields (a cost) appended.
func pjJSON(text, extra string) core.Result {
	b, _ := json.Marshal(text)
	return core.Result{Stdout: []byte(`{"type":"result","result":` + string(b) + extra + "}\n")}
}
