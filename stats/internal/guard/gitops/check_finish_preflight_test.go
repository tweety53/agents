package gitops

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestFinishPreflight(t *testing.T) {
	const (
		head     = "aaa111"
		recorded = "bbb222"
	)
	wt := t.TempDir()
	k := func(args ...string) string { return "git -C " + wt + " " + strings.Join(args, " ") }
	commit := func(ref string) string { return k("rev-parse", "--verify", "--end-of-options", ref+"^{commit}") }
	// merged is every answer of a merged, clean branch whose base is main.
	merged := map[string]core.Result{
		k("rev-parse", "--git-dir"): ok(".git\n"),
		commit("HEAD"):              ok(head + "\n"),
		commit("bbb"):               ok(recorded + "\n"),
		commit("main"):              ok("ccc333\n"),
		k("merge-base", "--is-ancestor", "--end-of-options", head, "main"): ok(""),
		k("status", "--porcelain", "--untracked-files=normal"):             ok(""),
	}

	for _, tc := range []struct {
		name     string
		over     map[string]core.Result
		dir      string // worktree argument; wt when empty
		recorded string // "bbb" when empty
		base     string // "main" when empty
		wantRc   int
		wantKind string
		wantLine string // substring of the verdict line
		wantErr  string // substring of stderr
		reason   string
	}{
		{name: "merged and clean", wantKind: "RUN2", wantLine: "RUN2: HEAD is an ancestor of main"},
		{name: "merged but dirty", over: map[string]core.Result{k("status", "--porcelain", "--untracked-files=normal"): ok(" M a\n?? b\n")},
			wantKind: "REFUSE", wantLine: "has 2 uncommitted entries"},
		{name: "not an ancestor", over: map[string]core.Result{k("merge-base", "--is-ancestor", "--end-of-options", head, "main"): code(1)},
			wantKind: "RUN1", wantLine: "not an ancestor of main"},
		{name: "head is the recorded merge base", over: map[string]core.Result{commit("bbb"): ok(head + "\n")},
			wantKind: "RUN1", wantLine: "no commits of its own"},
		{name: "recorded merge base answers before an unresolvable base", over: map[string]core.Result{commit("bbb"): ok(head + "\n"), commit("main"): code(128)},
			wantKind: "RUN1", wantLine: "no commits of its own"},
		{name: "no recorded merge base", recorded: "-", wantKind: "REFUSE", wantLine: "no merge base recorded"},
		{name: "recorded merge base does not resolve", over: map[string]core.Result{commit("bbb"): code(128)},
			wantKind: "REFUSE", wantLine: "recorded merge base 'bbb' does not resolve"},
		{name: "base ref does not resolve", over: map[string]core.Result{commit("main"): code(128)},
			wantKind: "REFUSE", wantLine: "base ref 'main' does not resolve"},
		{name: "remote-tracking base preferred", over: map[string]core.Result{
			commit("refs/remotes/origin/main"): ok("ddd444\n"),
			commit("origin/main"):              ok("ddd444\n"),
			k("merge-base", "--is-ancestor", "--end-of-options", head, "origin/main"): ok(""),
		}, wantKind: "RUN2", wantLine: "ancestor of origin/main"},
		{name: "origin-prefixed base passes through", base: "origin/main", over: map[string]core.Result{
			commit("origin/main"): ok("ddd444\n"),
			k("merge-base", "--is-ancestor", "--end-of-options", head, "origin/main"): ok(""),
		}, wantKind: "RUN2", wantLine: "ancestor of origin/main"},
		{name: "HEAD does not resolve", over: map[string]core.Result{commit("HEAD"): code(128)},
			wantRc: 2, wantErr: "cannot resolve HEAD", reason: "head-unresolved"},
		{name: "merge-base fails rather than answering 1", over: map[string]core.Result{k("merge-base", "--is-ancestor", "--end-of-options", head, "main"): code(128)},
			wantRc: 2, wantErr: "merge-base failed", reason: "merge-base-failed"},
		{name: "status unreadable", over: map[string]core.Result{k("status", "--porcelain", "--untracked-files=normal"): code(128)},
			wantRc: 2, wantErr: "cannot read the worktree status", reason: "cannot-read-the-worktree-status"},
		{name: "not a worktree", over: map[string]core.Result{k("rev-parse", "--git-dir"): code(128)},
			wantRc: 2, wantErr: "is not a git worktree", reason: "not-a-worktree"},
		{name: "not a directory", dir: "/no/such/dir", wantRc: 2, wantErr: "is not a directory", reason: "not-a-directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFx(t.TempDir(), merge(merged, tc.over), nil)
			dir, rec, base := tc.dir, tc.recorded, tc.base
			if dir == "" {
				dir = wt
			}
			if rec == "" {
				rec = "bbb"
			}
			if base == "" {
				base = "main"
			}
			var stderr bytes.Buffer
			p, rc := FinishPreflight(f.env, dir, base, rec, &stderr)
			if rc != tc.wantRc || p.Kind != tc.wantKind {
				t.Fatalf("FinishPreflight = %+v, %d; want kind %q rc %d", p, rc, tc.wantKind, tc.wantRc)
			}
			if !strings.Contains(p.Line, tc.wantLine) {
				t.Fatalf("line %q lacks %q", p.Line, tc.wantLine)
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("stderr %q lacks %q", stderr.String(), tc.wantErr)
			}
			f.wantReason(t, tc.reason)
		})
	}

	t.Run("a relative worktree resolves against the working directory", func(t *testing.T) {
		parent := t.TempDir()
		rel := "main-worktrees/demo"
		abs := parent + "/" + rel
		guardtest.Mkdir(t, abs)
		answers := map[string]core.Result{}
		for key, v := range merged {
			answers[strings.Replace(key, "-C "+wt, "-C "+rel, 1)] = v
		}
		f := newFx(parent, answers, nil)
		p, rc := FinishPreflight(f.env, rel, "main", "bbb", &bytes.Buffer{})
		if rc != 0 || p.Kind != "RUN2" {
			t.Fatalf("FinishPreflight = %+v, %d; want RUN2", p, rc)
		}
	})
}

// TestResolveRemoteBase pins that a ref beginning with `-` is read as a ref
// (--end-of-options carries the lookup) and that a base with no
// remote-tracking counterpart passes through unchanged.
func TestResolveRemoteBase(t *testing.T) {
	const key = "git -C /w rev-parse --verify --end-of-options refs/remotes/origin/-weird^{commit}"
	f := newFx("", map[string]core.Result{key: ok("abc\n")}, nil)
	git := core.Git(f.env, 0)
	if got := resolveRemoteBase(git, "/w", "-weird"); got != "origin/-weird" {
		t.Fatalf("with a counterpart: %q, want origin/-weird", got)
	}
	if got := resolveRemoteBase(git, "/w", "-no-such-ref"); got != "-no-such-ref" {
		t.Fatalf("without a counterpart: %q, want the base unchanged", got)
	}
}
