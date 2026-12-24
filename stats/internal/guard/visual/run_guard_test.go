package visual

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// fakeEnv is an Env running in dir whose every command fx answers. vars are
// its whole environment as NAME=value pairs; with no PATH among them git
// runs by its bare name, which is the name fx's answers are keyed by.
func fakeEnv(dir string, fx *guardtest.FakeExec, vars ...string) core.Env {
	get := func(k string) string {
		for _, kv := range vars {
			if n, v, _ := strings.Cut(kv, "="); n == k {
				return v
			}
		}
		return ""
	}
	return core.Env{Getenv: get, Dir: dir, Environ: func() []string { return vars }, Exec: fx.Run}
}

// fakeBin is a PATH directory holding an executable file per name, so
// core.LookPath finds it; nothing ever runs it.
func fakeBin(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// ok and fail are canned results.
func ok(stdout string) core.Result { return core.Result{Stdout: []byte(stdout)} }
func fail(code int, stderr string) core.Result {
	return core.Result{Code: code, Stderr: []byte(stderr)}
}

// runGuard runs registered guard name in process.
func runGuard(name string, args []string, env core.Env) (rc int, stdout, stderr string) {
	var o, e bytes.Buffer
	rc = core.Registry[name](args, env, &o, &e)
	return rc, o.String(), e.String()
}

// brokenSettings are the settings files every reader refuses: the file under
// .flow, its content and what the message must say.
var brokenSettings = []struct{ name, file, body, want string }{
	{"invalid", "project.yaml", "\"no\\epe\": 1\n", "line 1: unknown key `no\\x1bpe`"},
	{"outdated", "project.md", "## lint\n", ".flow/project.md is no longer read — merge the base branch"},
}

// breakSettings puts root's broken settings file in place of the one it has.
func breakSettings(t *testing.T, root, file, body string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(root, ".flow", "project.yaml")); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(root, ".flow", file), body)
}
