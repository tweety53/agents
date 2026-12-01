package repotest

// TestBlockUnsafeCommands ports the retired shell harness, the
// harness for the block-unsafe-commands hook, run through its shim flow-guard hook block-unsafe-commands.
//
// It builds one bare origin with a clone whose main checkout sits on `main`
// (origin/HEAD set), a linked worktree of it on a feature branch, and one repo
// with no origin at all, then feeds the hook PreToolUse payloads and asserts
// deny/allow on each. The cases share one fixture the test body mutates
// between them (adding worktrees, flipping a file, moving the main checkout
// off main); a hook call never mutates it, so the cases between two mutations
// run concurrently and each mutation waits for them (pmFixture.batch), one
// subtest per harness case; the case numbers are the harness's own. In command templates {ROOT}, {MAIN},
// {SIB} and {WT} stand for the fixture paths;
// every other `$NAME` is literal shell text the hook sees unexpanded.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/smoke"
)

var denyRe = regexp.MustCompile(`"permissionDecision": *"deny"`)

type pmFixture struct {
	t    *testing.T
	home string
	vars map[string]string
	// pending holds the cases check queued since the last flush; a test
	// defers f.flush() so the last ones run before it returns.
	pending []pmCase
}

type pmCase struct {
	name string
	fn   func(t *testing.T)
}

// flush runs the queued cases concurrently, as flat subtests, and returns once
// all have finished: the barrier every fixture mutation sits behind.
func (f *pmFixture) flush() {
	var wg sync.WaitGroup
	for _, c := range f.pending {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.t.Run(c.name, c.fn)
		}()
	}
	wg.Wait()
	f.pending = nil
}

func (f *pmFixture) x(s string) string {
	for k, v := range f.vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

func (f *pmFixture) git(args ...string) string {
	f.t.Helper()
	f.flush()
	return sh(f.t, "", []string{"HOME=" + f.home}, "git",
		append([]string{"-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
}

func (f *pmFixture) write(path, body string) {
	f.t.Helper()
	f.flush()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// run feeds the hook one payload and returns its stdout.
func (f *pmFixture) run(t *testing.T, cwd, tool string, input map[string]string, env ...string) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"tool_name": tool, "tool_input": input, "cwd": cwd}); err != nil {
		t.Fatal(err)
	}
	out, stderr, rc := runHook(t, "block-unsafe-commands", buf.Bytes(), env...)
	if rc != 0 {
		// a crashing hook prints nothing, which would read as allow
		t.Fatalf("hook exited %d: %s", rc, stderr)
	}
	return out
}

func decision(out string) string {
	if denyRe.MatchString(out) {
		return "deny"
	}
	return "allow"
}

// check queues one case, run as a subtest by the next flush.
func (f *pmFixture) check(name string, fn func(t *testing.T)) {
	f.pending = append(f.pending, pmCase{name, fn})
}

func (f *pmFixture) expect(name, want, cwd, tool string, input map[string]string, env ...string) {
	f.t.Helper()
	cwd = f.x(cwd)
	f.check(name, func(t *testing.T) {
		if got := decision(f.run(t, cwd, tool, input, env...)); got != want {
			t.Errorf("wanted %s, got %s", want, got)
		}
	})
}

func (f *pmFixture) bash(name, want, cwd, command string, env ...string) {
	f.t.Helper()
	f.expect(name, want, cwd, "Bash", map[string]string{"command": f.x(command)}, env...)
}

// newPMFixture builds one bare origin with a clone {MAIN} on `main` (origin/HEAD set,
// f.txt tracked) and a linked worktree {WT} of it on `change`.
func newPMFixture(t *testing.T) (f *pmFixture, root, main, wt string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f = &pmFixture{t: t, home: t.TempDir(), vars: map[string]string{"ROOT": root}}
	main = root + "/main"
	wt = main + "/.worktrees/change"
	f.vars["MAIN"], f.vars["WT"] = main, wt

	// origin + main checkout on main
	f.git("init", "-q", "--bare", root+"/origin.git")
	f.git("clone", "-q", root+"/origin.git", main)
	f.write(main+"/f.txt", "a\n")
	f.git("-C", main, "add", "f.txt")
	f.git("-C", main, "commit", "-q", "-m", "init")
	f.git("-C", main, "branch", "-M", "main")
	f.git("-C", main, "push", "-q", "-u", "origin", "main")
	f.git("-C", main, "remote", "set-head", "origin", "main")
	f.git("-C", main, "worktree", "add", wt, "-b", "change")
	return f, root, main, wt
}

// TestBlockUnsafeCommandsDeniesAStashNotMadeOnTheCurrentBranch: the stash list is shared by every
// worktree, so a pop, apply, drop or branch is allowed only for an entry made on the current
// branch and named by its ref; a bare pop/apply (which acts on stash@{0}) is denied whatever it holds.
func TestBlockUnsafeCommandsDeniesAStashNotMadeOnTheCurrentBranch(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	f, _, main, wt := newPMFixture(t)
	other := main + "/.worktrees/other"
	f.git("-C", main, "worktree", "add", other, "-b", "other")
	f.write(wt+"/f.txt", "change wip\n")
	f.git("-C", wt, "stash", "push", "-q", "-m", "mine")
	f.write(other+"/f.txt", "other wip\n")
	f.git("-C", other, "stash", "push", "-q", "-m", "theirs")
	// stash@{0} is the one made on `other`, stash@{1} the one made on `change`.
	defer f.flush()
	for _, c := range []string{"git stash pop", "git stash apply", "git stash drop", "git stash pop --index", "git stash push -- x && git stash pop", "git stash pop stash@{0}", "git stash apply stash@{0}", "git stash drop stash@{0}", "git stash branch nb stash@{0}", "git stash pop stash@{9}", "git stash pop 0"} {
		f.bash("deny "+c, "deny", "{WT}", c)
	}
	for _, c := range []string{"git stash pop stash@{1}", "git stash apply stash@{1}", "git stash drop stash@{1}", "git stash branch nb stash@{1}", "git stash list", "git stash push -- f.txt", "git stash show stash@{0}"} {
		f.bash("allow "+c, "allow", "{WT}", c)
	}
	f.check("the reason tells the agent to report BLOCKED", func(t *testing.T) {
		out := f.run(t, f.x("{WT}"), "Bash", map[string]string{"command": "git stash pop"})
		if !strings.Contains(out, "BLOCKED") || !strings.Contains(out, "git status") {
			t.Errorf("out=%s", out)
		}
	})
}
