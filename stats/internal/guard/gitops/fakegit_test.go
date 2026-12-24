package gitops

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// ok answers a command with stdout and exit 0; code with only an exit code.
func ok(out string) core.Result { return core.Result{Stdout: []byte(out)} }
func code(n int) core.Result    { return core.Result{Code: n} }

// timedOut is a call DefaultExec killed at its deadline, with what it printed first.
func timedOut(out string) core.Result {
	return core.Result{Stdout: []byte(out), Code: 137, Err: context.DeadlineExceeded}
}
func failMsg(n int, msg string) core.Result {
	return core.Result{Code: n, Stderr: []byte(msg)}
}

// fx is one case's fake environment: every command goes to FakeExec, and the
// guard's reasons are collected.
type fx struct {
	fe      *guardtest.FakeExec
	reasons *core.Reasons
	env     core.Env
}

// newFx builds an Env over answers (keyed by the command's argument list
// joined with spaces) rooted at dir, with vars as the environment.
func newFx(dir string, answers map[string]core.Result, vars map[string]string) *fx {
	f := &fx{fe: &guardtest.FakeExec{Answers: answers}, reasons: &core.Reasons{}}
	f.env = core.Env{
		Dir:       dir,
		Getenv:    func(k string) string { return vars[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Exec:      f.fe.Run,
		Flow:      f.fe.Flow,
		Reasons:   f.reasons,
	}
	return f
}

// run runs fn and returns its exit code, stdout and stderr.
func (f *fx) run(fn core.Func, args ...string) (int, string, string) {
	var o, e bytes.Buffer
	rc := fn(args, f.env, &o, &e)
	return rc, o.String(), e.String()
}

// called reports whether a command with exactly this argument list ran.
func (f *fx) called(key string) bool {
	for _, c := range f.fe.Calls {
		if strings.Join(append([]string{c.Name}, c.Args...), " ") == key {
			return true
		}
	}
	return false
}

// calledPrefix reports whether any command's argument list starts with prefix.
func (f *fx) calledPrefix(prefix string) bool {
	for _, c := range f.fe.Calls {
		if strings.HasPrefix(strings.Join(append([]string{c.Name}, c.Args...), " "), prefix) {
			return true
		}
	}
	return false
}

// wantReason fails the test unless ids (comma-separated, in order; "" for
// none) are exactly the run's reasons.
func (f *fx) wantReason(t *testing.T, ids string) {
	t.Helper()
	var want []string
	if ids != "" {
		want = strings.Split(ids, ",")
	}
	if got := f.reasons.IDs(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("reasons = %v, want %v", got, want)
	}
}

// brokenSettings are the settings files every reader refuses: the file under
// .flow, its content and what the message must say.
var brokenSettings = []struct{ name, file, body, want string }{
	{"invalid", "project.yaml", "\"no\\epe\": 1\n", "line 1: unknown key `no\\x1bpe`"},
	{"outdated", "project.md", "## lint\n", ".flow/project.md is no longer read — merge the base branch"},
}

// headSettings answers the git calls that read root's settings from HEAD.
func headSettings(root, body string) map[string]core.Result {
	return map[string]core.Result{
		"git -C " + root + " ls-tree HEAD .flow/project.yaml .flow/project.md": ok("100644 blob abc\t.flow/project.yaml\n"),
		"git -C " + root + " cat-file blob abc":                                ok(body),
	}
}

// merge returns base with over laid on top.
func merge(base, over map[string]core.Result) map[string]core.Result {
	m := map[string]core.Result{}
	for k, v := range base {
		m[k] = v
	}
	for k, v := range over {
		m[k] = v
	}
	return m
}
