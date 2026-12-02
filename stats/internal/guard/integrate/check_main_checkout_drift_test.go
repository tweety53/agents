package integrate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// Every case of scripts/test-check-main-checkout-drift.sh at c4f26c84, the executable
// statement of the KAN-647 grammar, one subtest per harness case. stdout and
// stderr are read apart, never merged: a refusal puts its message on stderr
// and must leave stdout empty.

// newDriftRepo is the harness's new_repo: one commit on main and a bare
// `origin` whose HEAD points back at main, the shape every real clone's
// default-branch resolution depends on. The path is physical, as the guard
// names it.
func newDriftRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := dir + "/repo"
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	guardtest.WriteFile(t, repo+"/base.txt", "base\n")
	guardtest.GitRun(t, repo, "add", "base.txt")
	guardtest.GitRun(t, repo, "commit", "-qm", "base")
	guardtest.GitRun(t, "", "clone", "-q", "--bare", repo, dir+"/origin.git")
	guardtest.GitRun(t, repo, "remote", "add", "origin", dir+"/origin.git")
	guardtest.GitRun(t, repo, "fetch", "-q", "origin")
	guardtest.GitRun(t, repo, "remote", "set-head", "origin", "-a")
	return repo
}

func TestMainCheckoutDrift(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := core.Env{Getenv: os.Getenv}

	refusals := []struct {
		name    string
		args    func(t *testing.T) []string
		wantErr func(args []string) string
	}{
		{"non-git directory", func(t *testing.T) []string {
			d, _ := filepath.EvalSymlinks(t.TempDir())
			return []string{d}
		}, func(a []string) string { return a[0] + " is not a git repository" }},
		{"unreadable path", func(t *testing.T) []string { return []string{t.TempDir() + "/no-such-path"} },
			func(a []string) string { return a[0] + " is not a directory" }},
		// `cd` rejects an existing file differently from a missing path, but
		// both are refusals.
		{"regular file argument", func(t *testing.T) []string {
			f := t.TempDir() + "/file"
			guardtest.WriteFile(t, f, "x\n")
			return []string{f}
		}, func(a []string) string { return a[0] + " is not a directory" }},
		// `symbolic-ref -d` removes the symref itself; `update-ref -d` on a
		// symref dereferences and would delete the branch instead.
		{"no origin/HEAD", func(t *testing.T) []string {
			r := newDriftRepo(t)
			guardtest.GitRun(t, r, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
			return []string{r}
		}, func(a []string) string {
			return a[0] + " has no resolvable refs/remotes/origin/HEAD — the default branch cannot be named"
		}},
		// Deleting the branch a symref points at leaves the symref behind,
		// naming a branch that resolves to nothing.
		{"dangling origin/HEAD", func(t *testing.T) []string {
			r := newDriftRepo(t)
			guardtest.GitRun(t, r, "update-ref", "-d", "refs/remotes/origin/main")
			return []string{r}
		}, func(a []string) string {
			return a[0] + "'s refs/remotes/origin/HEAD dangles — main does not resolve"
		}},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := tc.args(t)
			if d, err := MainCheckoutDrift(env, args[0]); err == nil || err.Error() != tc.wantErr(args) {
				t.Fatalf("want error %q; got %+v, %v", tc.wantErr(args), d, err)
			}
		})
	}

	verdicts := []struct {
		name  string
		setup func(t *testing.T, repo string) string // returns the argument
		want  func(repo string) string
	}{
		{"clean repo", func(_ *testing.T, r string) string { return r },
			func(r string) string { return "DRIFT-CLEAN: " + r + " — main\n" }},
		{"untracked-only repo", func(t *testing.T, r string) string {
			guardtest.WriteFile(t, r+"/stray.txt", "stray\n")
			return r
		}, func(r string) string { return "DRIFT-DIRTY: " + r + " — 1 entries\n" }},
		{"foreign branch", func(t *testing.T, r string) string {
			guardtest.GitRun(t, r, "checkout", "-qb", "feature")
			return r
		}, func(r string) string { return "DRIFT-BRANCH: " + r + " — on feature, not main\n" }},
		{"detached HEAD", func(t *testing.T, r string) string {
			guardtest.GitRun(t, r, "checkout", "-q", "--detach", "HEAD")
			return r
		}, func(r string) string { return "DRIFT-BRANCH: " + r + " — on (detached HEAD), not main\n" }},
		{"unstaged drift", func(t *testing.T, r string) string {
			guardtest.WriteFile(t, r+"/base.txt", "base\nreverted\n")
			return r
		}, func(r string) string { return "DRIFT-DIRTY: " + r + " — 1 entries\n" }},
		{"staged + unstaged mix", func(t *testing.T, r string) string {
			guardtest.WriteFile(t, r+"/staged.txt", "staged\n")
			guardtest.GitRun(t, r, "add", "staged.txt")
			guardtest.WriteFile(t, r+"/base.txt", "base\nreverted\n")
			return r
		}, func(r string) string { return "DRIFT-DIRTY: " + r + " — 2 entries\n" }},
		{"foreign branch + reverted content", func(t *testing.T, r string) string {
			guardtest.GitRun(t, r, "checkout", "-qb", "kan-527")
			guardtest.WriteFile(t, r+"/base.txt", "base\nreverted\n")
			return r
		}, func(r string) string {
			return "DRIFT-BRANCH: " + r + " — on kan-527, not main\nDRIFT-DIRTY: " + r + " — 1 entries\n"
		}},
		// A symlinked argument resolves to the real path in the verdict.
		{"physical path", func(t *testing.T, r string) string {
			guardtest.GitRun(t, r, "checkout", "-qb", "feature")
			link := t.TempDir() + "/via-link"
			if err := os.Symlink(r, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, func(r string) string { return "DRIFT-BRANCH: " + r + " — on feature, not main\n" }},
	}
	for _, tc := range verdicts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := newDriftRepo(t)
			arg := tc.setup(t, repo)
			d, err := MainCheckoutDrift(env, arg)
			var out bytes.Buffer
			d.Print(&out)
			if err != nil || out.String() != tc.want(repo) {
				t.Fatalf("want %q; got %q, %v", tc.want(repo), out.String(), err)
			}
		})
	}
}
