package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestGitResolvesOverEnvPATHUnderChildEnv: every git call is git found on
// env's PATH (bare git when it has none), run in env.Dir under
// ChildEnv(env) plus extra, with the builder's timeout.
func TestGitResolvesOverEnvPATHUnderChildEnv(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(bin, "git")
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		git + " rev-parse HEAD": {Stdout: []byte("abc\n\n")},
		"git status":            {Code: 1},
	}}
	path := bin
	env := core.Env{
		Dir:     "/wd",
		Exec:    fx.Run,
		Getenv:  func(k string) string { return map[string]string{"PATH": path}[k] },
		Environ: func() []string { return []string{"A=1"} },
	}
	r := core.Git(env, time.Second, "LC_ALL=C")("rev-parse", "HEAD")
	if out, ok := core.Trimmed(r); !ok || out != "abc" {
		t.Fatalf("Trimmed = %q %v, want abc true", out, ok)
	}
	c := fx.Calls[0]
	if c.Name != git || c.Dir != "/wd" || c.Timeout != time.Second || !slices.Equal(c.Env, []string{"A=1", "LC_ALL=C"}) {
		t.Errorf("call = %q in %q, timeout %v, env %q; want %q in /wd, 1s, [A=1 LC_ALL=C]", c.Name, c.Dir, c.Timeout, c.Env, git)
	}
	path = ""
	if err := core.ResultErr(core.Git(env, 0)("status")); err == nil || err.Error() != "exit status 1" {
		t.Errorf("ResultErr = %v, want exit status 1", err)
	}
	if c := fx.Calls[1]; c.Name != "git" || !slices.Equal(c.Env, []string{"A=1"}) {
		t.Errorf("no git on PATH: ran %q under %q, want bare git under [A=1]", c.Name, c.Env)
	}
	start := errors.New("start")
	if err := core.ResultErr(core.Result{Code: 126, Err: start}); err != start {
		t.Errorf("ResultErr = %v, want the start error", err)
	}
	if err := core.ResultErr(core.Result{}); err != nil {
		t.Errorf("ResultErr = %v, want nil", err)
	}
}
