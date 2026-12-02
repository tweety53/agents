package plans

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// wpdWT is one fixture worktree: mb its merge base, held a later sha a slot
// last read, and a tip, a staged and an unstaged edit on top of that.
type wpdWT struct{ path, mb, held string }

func wpdNewWT(t *testing.T, g *guardtest.FxGit, path string) wpdWT {
	t.Helper()
	g.CopyShape(path, guardtest.RepoShape{Branch: "work"})
	g.Write(path+"/a.txt", "base")
	g.Write(path+"/gone.txt", "gone")
	g.Git(path, "add", ".")
	g.Git(path, "commit", "-qm", "base")
	w := wpdWT{path: path, mb: g.Git(path, "rev-parse", "HEAD")}
	g.Write(path+"/a.txt", "held")
	g.Write(path+"/b.txt", "new")
	g.Git(path, "add", ".")
	g.Git(path, "commit", "-qm", "held")
	w.held = g.Git(path, "rev-parse", "HEAD")
	g.Git(path, "rm", "-q", "gone.txt")
	g.Git(path, "commit", "-qm", "tip")
	g.Write(path+"/c.txt", "staged")
	g.Git(path, "add", "c.txt")
	g.Write(path+"/a.txt", "unstaged")
	return w
}

// wpdRecipe is the prose's hand recipe: `printf` headers and `git -C <wt>
// diff` sections appended to one file, run by bash under the process
// environment, as the parent ran it. $1 the output file, $2 the semantics
// line ("" for none), $3 the diff flags (--irreversible-delete or
// --name-status), $4 the range shape, then <wt> <header-sha> <from> triples.
const wpdRecipe = `set -e
out=$1 sem=$2 flags=$3 shape=$4; shift 4
: > "$out"
[ -z "$sem" ] || printf '%s\n' "$sem" >> "$out"
while [ $# -gt 0 ]; do
  printf '# worktree: %s — merge base %s\n' "$1" "$2" >> "$out"
  case $shape in
    to-tree) git -C "$1" diff $flags "$3" >> "$out" ;;
    dotdot) git -C "$1" diff $flags "$3"..HEAD >> "$out" ;;
  esac
  shift 3
done`

func wpdHand(t *testing.T, out, sem, flags, shape string, triples []string) string {
	t.Helper()
	cmd := exec.Command("bash", append([]string{"-c", wpdRecipe, "recipe", out, sem, flags, shape}, triples...)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hand recipe: %v\n%s", err, b)
	}
	return guardtest.ReadString(out)
}

func TestWritePanelDiffParity(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	const finalSem = "# final-review.diff — working tree vs merge-base, unstaged changes included"
	for _, n := range []int{1, 2} {
		dir := t.TempDir()
		var g guardtest.FxGit
		var wts []wpdWT
		for i := 0; i < n; i++ {
			wts = append(wts, wpdNewWT(t, &g, dir+"/wt"+string(rune('1'+i))))
		}
		if g.Err != nil {
			t.Fatal(g.Err)
		}
		canon := wts[0].path
		// pairs builds the guard's per-worktree arguments; triples the
		// recipe's <wt> <header-sha> <from>.
		pairs := func(f func(w wpdWT) []string) []string {
			var a []string
			for _, w := range wts {
				a = append(a, f(w)...)
			}
			return a
		}
		for _, tc := range []struct {
			label, file, sem, shape string
			args                    []string
			triples                 []string
		}{
			{"final", "final-review.diff", finalSem, "to-tree",
				append([]string{"final", canon}, pairs(func(w wpdWT) []string { return []string{w.path, w.mb} })...),
				pairs(func(w wpdWT) []string { return []string{w.path, w.mb, w.mb} })},
			{"late-fix", "late-fix.diff", "", "to-tree",
				append([]string{"late-fix", canon}, pairs(func(w wpdWT) []string { return []string{w.path, w.held} })...),
				pairs(func(w wpdWT) []string { return []string{w.path, w.held, w.held} })},
			{"fix-round", "fix-round-3.diff", "", "dotdot",
				append([]string{"fix-round", "3", canon}, pairs(func(w wpdWT) []string { return []string{w.path, w.held} })...),
				pairs(func(w wpdWT) []string { return []string{w.path, w.held, w.held} })},
		} {
			t.Run(tc.label+" over "+string(rune('0'+n))+" worktree(s)", func(t *testing.T) {
				// Subtests share the worktrees and write into canon, so
				// they run in order.
				var want string
				scratch := t.TempDir()
				for i := 0; i < len(tc.triples); i += 3 {
					sem := ""
					if i == 0 {
						sem = tc.sem
					}
					want += wpdHand(t, scratch+"/d", sem, "--irreversible-delete", tc.shape, tc.triples[i:i+3])
				}
				r := runGuard("write-panel-diff", tc.args, core.Env{Dir: dir, Getenv: os.Getenv})
				if r.Rc != 0 {
					t.Fatalf("exit %d, want 0\n%s", r.Rc, r.Out)
				}
				path := canon + "/.superpowers/sdd/" + tc.file
				if r.Stdout != path+"\n" {
					t.Errorf("stdout %q, want the diff's path", r.Stdout)
				}
				if got := guardtest.ReadString(path); got != want {
					t.Errorf("%s differs from the hand recipe\n got %q\nwant %q", tc.file, got, want)
				}
				if _, err := os.Stat(path + ".touched"); !os.IsNotExist(err) {
					t.Errorf("%s.touched was written; nothing reads it (err %v)", tc.file, err)
				}
			})
		}
	}
}

func TestWritePanelDiffFinalRemovesStaleLateFix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var g guardtest.FxGit
	w := wpdNewWT(t, &g, dir+"/wt1")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	for _, args := range [][]string{{"late-fix", w.path, w.path, w.held}, {"final", w.path, w.path, w.mb}} {
		if r := runGuard("write-panel-diff", args, core.Env{Dir: dir, Getenv: os.Getenv}); r.Rc != 0 {
			t.Fatalf("%s: exit %d\n%s", args[0], r.Rc, r.Out)
		}
	}
	if _, err := os.Stat(w.path + "/.superpowers/sdd/late-fix.diff"); !os.IsNotExist(err) {
		t.Errorf("late-fix.diff survived a final write (err %v)", err)
	}
}

func TestWritePanelDiffRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var g guardtest.FxGit
	w := wpdNewWT(t, &g, dir+"/wt")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	stub := t.TempDir()
	guardtest.StubGit(t, stub, `has --irreversible-delete "$@"`, "diff refused")
	for _, tc := range []struct {
		label string
		args  []string
		env   core.Env
		err   string
	}{
		{"no arguments", nil, core.Env{}, "usage: flow-guard write-panel-diff"},
		{"unknown kind", []string{"whole", w.path, w.path, w.mb}, core.Env{}, "usage: flow-guard write-panel-diff"},
		{"a worktree without its sha", []string{"final", w.path, w.path}, core.Env{}, "usage: flow-guard write-panel-diff"},
		{"a round that is not a number", []string{"fix-round", "x", w.path, w.path, w.mb}, core.Env{}, "usage: flow-guard write-panel-diff"},
		{"a worktree that is no directory", []string{"final", w.path, dir + "/absent", w.mb}, core.Env{}, "is not a directory"},
		{"a sha that does not resolve", []string{"final", w.path, w.path, "deadbeef"}, core.Env{}, "does not resolve"},
		{"a git failure", []string{"final", w.path, w.path, w.mb}, core.Env{Getenv: guardtest.PathEnv(stub)}, "write-panel-diff: git diff"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			env := tc.env
			env.Dir = dir
			if env.Getenv == nil {
				env.Getenv = os.Getenv
			}
			r := runGuard("write-panel-diff", tc.args, env)
			if r.Rc != 2 || !strings.Contains(r.Err, tc.err) || r.Stdout != "" {
				t.Errorf("exit %d stdout %q stderr %q; want 2, nothing on stdout, stderr naming %q", r.Rc, r.Stdout, r.Err, tc.err)
			}
			if entries, _ := os.ReadDir(w.path + "/.superpowers/sdd"); len(entries) != 0 {
				t.Errorf("wrote %d file(s) on a refusal", len(entries))
			}
		})
	}
}

// A deleted file shows in a panel diff as its header alone: its body is
// never sent to a reviewer.
func TestWritePanelDiffOmitsDeletedBodies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var g guardtest.FxGit
	w := wpdNewWT(t, &g, dir+"/wt")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	r := runGuard("write-panel-diff", []string{"final", w.path, w.path, w.mb}, core.Env{Dir: dir, Getenv: os.Getenv})
	if r.Rc != 0 {
		t.Fatalf("exit %d, want 0\n%s", r.Rc, r.Out)
	}
	diff := guardtest.ReadString(w.path + "/.superpowers/sdd/final-review.diff")
	if !strings.Contains(diff, "diff --git a/gone.txt b/gone.txt") || !strings.Contains(diff, "deleted file mode") {
		t.Errorf("diff lacks gone.txt's deletion header:\n%s", diff)
	}
	for _, l := range strings.Split(diff, "\n") {
		if l == "-gone" {
			t.Errorf("diff carries the deleted body line -gone:\n%s", diff)
		}
	}
}

// A worktree's `## panel diff exclude` globs leave matching paths out of
// the diff; every other path stays (kan-1012: the
// vendored handoff_* directories were a third of final-review.diff).
func TestWritePanelDiffHonoursProjectExcludes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var g guardtest.FxGit
	w := wpdNewWT(t, &g, dir+"/wt")
	for _, d := range []string{"/.flow", "/handoff_x"} {
		if err := os.MkdirAll(w.path+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g.Write(w.path+"/.flow/project.md", "# p\n\n## panel diff exclude\n\n```text\nhandoff_*/**\n```\n")
	g.Write(w.path+"/handoff_x/screen.html", "vendored")
	g.Git(w.path, "add", ".flow/project.md", "handoff_x/screen.html")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	r := runGuard("write-panel-diff", []string{"final", w.path, w.path, w.mb}, core.Env{Dir: dir, Getenv: os.Getenv})
	if r.Rc != 0 {
		t.Fatalf("exit %d, want 0\n%s", r.Rc, r.Out)
	}
	body := guardtest.ReadString(w.path + "/.superpowers/sdd/final-review.diff")
	if strings.Contains(body, "handoff_x/") {
		t.Errorf("final-review.diff carries the excluded handoff_x/:\n%s", body)
	}
	if !strings.Contains(body, "b.txt") || !strings.Contains(body, ".flow/project.md") {
		t.Errorf("final-review.diff lost a path no glob matches:\n%s", body)
	}
}
