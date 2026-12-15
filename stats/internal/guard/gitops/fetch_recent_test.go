package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestFetchedRecently: a fresh, non-empty FETCH_HEAD (the repository's or a
// linked worktree's) counts only when a fetch of origin's every branch wrote
// it; a stale or empty one, a single-ref fetch or another remote's fetch
// leaves origin's other refs as old as they were.
func TestFetchedRecently(t *testing.T) {
	const url = "git@example.com:team/x.git"
	full := "0000\tnot-for-merge\tbranch 'main' of example.com:team/x\n0000\tnot-for-merge\tbranch 'b2' of example.com:team/x\n"
	for _, tc := range []struct {
		name    string
		body    string
		age     time.Duration
		linked  bool // the file sits in a linked worktree's git dir
		refs    string
		answers map[string]core.Result
		want    bool
	}{
		{name: "full fetch of origin counts", body: full, age: 10 * time.Second, want: true},
		{name: "a linked worktree's fetch counts", body: full, age: 10 * time.Second, linked: true, want: true},
		{name: "stale fetch does not", body: full, age: 2 * time.Minute},
		{name: "failed (empty) fetch does not", body: "", age: 10 * time.Second},
		{name: "single-ref fetch does not", body: "0000\t\tbranch 'main' of example.com:team/x\n", age: 10 * time.Second},
		{name: "another remote's fetch does not", body: strings.ReplaceAll(full, "team/x", "other/y"), age: 10 * time.Second},
		{name: "a malformed line does not", body: "garbage\n", age: 10 * time.Second},
		{name: "a stale remote-tracking branch does not", body: full, age: 10 * time.Second, refs: "main\nb2\ngone\n"},
		{name: "unreadable common dir", body: full, age: 10 * time.Second,
			answers: map[string]core.Result{"rev-parse --path-format=absolute --git-common-dir": code(128)}},
		{name: "unreadable remote url", body: full, age: 10 * time.Second,
			answers: map[string]core.Result{"remote get-url origin": code(2)}},
		{name: "unreadable origin refs", body: full, age: 10 * time.Second,
			answers: map[string]core.Result{"for-each-ref --format=%(refname:lstrip=3) refs/remotes/origin": code(1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			common := t.TempDir()
			path := filepath.Join(common, "FETCH_HEAD")
			if tc.linked {
				path = filepath.Join(common, "worktrees", "other", "FETCH_HEAD")
			}
			guardtest.WriteFile(t, path, tc.body)
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			refs := tc.refs
			if refs == "" {
				refs = "HEAD\nmain\nb2\n"
			}
			answers := map[string]core.Result{
				"rev-parse --path-format=absolute --git-common-dir":             ok(common + "\n"),
				"remote get-url origin":                                         ok(url + "\n"),
				"for-each-ref --format=%(refname:lstrip=3) refs/remotes/origin": ok(refs),
			}
			for k, v := range tc.answers {
				answers[k] = v
			}
			keyed := map[string]core.Result{}
			for k, v := range answers {
				keyed["git -C /repo "+k] = v
			}
			f := newFx("", keyed, nil)
			if got := fetchedRecently(core.Git(f.env, 0), "/repo"); got != tc.want {
				t.Fatalf("fetchedRecently = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestResolveBaseBranchFetchPolicy: a recent full fetch stands in for the
// guard's own; an older one fetches, and --fetch always does.
func TestResolveBaseBranchFetchPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      func(dir string) []string
		age       time.Duration
		wantFetch bool
	}{
		{"fresh skips", func(d string) []string { return []string{d} }, 10 * time.Second, false},
		{"stale fetches", func(d string) []string { return []string{d} }, 2 * time.Minute, true},
		{"forced fetches", func(d string) []string { return []string{"--fetch", d} }, 10 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, common := t.TempDir(), t.TempDir()
			path := filepath.Join(common, "FETCH_HEAD")
			guardtest.WriteFile(t, path, "0000\t\tbranch 'main' of example.com:team/x\n")
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			k := func(a ...string) string { return "git -C " + dir + " " + strings.Join(a, " ") }
			f := newFx(t.TempDir(), map[string]core.Result{
				k("rev-parse", "--git-dir"):                                              ok(".git\n"),
				k("remote", "get-url", "origin"):                                         ok("git@example.com:team/x.git\n"),
				k("rev-parse", "--path-format=absolute", "--git-common-dir"):             ok(common + "\n"),
				k("for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes/origin"): ok("main\n"),
				k("-c", "core.askpass=true", "fetch", "--quiet", "origin"):               ok(""),
				k("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"):      ok("origin/main\n"),
				k("branch", "--show-current"):                                            ok("feat\n"),
			}, nil)
			if rc, out, e := f.run(ResolveBaseBranch, tc.args(dir)...); rc != 0 || out != "main\n" {
				t.Fatalf("rc=%d out=%q err=%q", rc, out, e)
			}
			if got := f.called(k("-c", "core.askpass=true", "fetch", "--quiet", "origin")); got != tc.wantFetch {
				t.Fatalf("fetched %v, want %v", got, tc.wantFetch)
			}
		})
	}
}

func TestFetchURL(t *testing.T) {
	for in, want := range map[string]string{
		"git@host:x.git":            "host:x",
		"https://user@host/x.git/":  "https://host/x",
		"ssh://git@host/team/x.git": "ssh://host/team/x",
		"/srv/origin.git":           "/srv/origin",
	} {
		if got := fetchURL(in); got != want {
			t.Errorf("fetchURL(%q) = %q, want %q", in, got, want)
		}
	}
}
