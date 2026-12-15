package gitops

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestReviewDiff(t *testing.T) {
	const base = "abc123"
	small := "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n"
	big := "diff --git a/big.json b/big.json\n+++ b/big.json\n" + strings.Repeat("+0123456789abcdef0123456789abcdef\n", 4000)

	for _, tc := range []struct {
		name     string
		excludes string // project-get's stdout; "" and exclRc 1 when none declared
		exclRc   int
		diff     core.Result
		args     func(wt, out string) []string
		wantRc   int
		wantFile func(wt string) []string // substrings of the output file
		lacks    string                   // a substring the file must not hold
		wantErr  string
		reason   string
	}{
		{name: "writes the combined diff under a header", diff: ok(small), exclRc: 1,
			wantFile: func(wt string) []string { return []string{"# worktree: " + wt + " — merge base " + base, "+two"} }},
		{name: "an oversized file diff is replaced by a pointer", diff: ok(small + big), exclRc: 1,
			wantFile: func(wt string) []string {
				return []string{"+two", "big.json: diff omitted (132 KB) — see git -C " + wt + " diff -U0 --word-diff=porcelain " + base + " -- big.json\n"}
			}, lacks: "0123456789abcdef"},
		{name: "declared excludes become exclude pathspecs", diff: ok(small), exclRc: 0, excludes: "```\n# a comment\nvendor/**\n\n```\n",
			wantFile: func(string) []string { return []string{"+two"} }},
		{name: "a failing diff is exit 1", diff: failMsg(128, "bad revision\n"), exclRc: 1, wantRc: 1, wantErr: "DIFF-FAILED", reason: "diff-failed"},
		{name: "usage: no pair", diff: ok(""), args: func(_, out string) []string { return []string{out} }, wantRc: 2, wantErr: "usage: flow-guard review-diff", reason: "usage"},
		{name: "usage: a malformed pair", diff: ok(""), args: func(_, out string) []string { return []string{out, "no-base-here"} }, wantRc: 2, wantErr: "expected <worktree>:<base>", reason: "usage"},
		{name: "an unwritable output is exit 1", diff: ok(small), exclRc: 1, wantRc: 1, wantErr: "review-diff: mkdir", reason: "write-failed",
			args: func(wt, out string) []string { return []string{wt + "/file/out.diff", wt + ":" + base} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			wt, bin, out := tmp+"/wt", tmp+"/bin", tmp+"/sub/final-review.diff"
			guardtest.Mkdir(t, wt)
			guardtest.WriteFile(t, wt+"/file", "x")
			guardtest.WriteFile(t, bin+"/git", "")
			if err := os.Chmod(bin+"/git", 0o755); err != nil {
				t.Fatal(err)
			}
			diffKey := bin + "/git -C " + wt + " -c core.quotePath=false diff --irreversible-delete " + base + " -- ."
			if strings.Contains(tc.excludes, "vendor") {
				diffKey += " :(glob,exclude)vendor/**"
			}
			f := newFx(tmp, map[string]core.Result{diffKey: tc.diff}, map[string]string{"PATH": bin})
			f.env.Nest = func(name string, _ core.Func, args []string, _ core.Env, stdout, _ io.Writer) int {
				if name != "project-get" || len(args) != 2 || args[1] != "panel diff exclude" {
					return 99
				}
				io.WriteString(stdout, tc.excludes)
				return tc.exclRc
			}
			args := []string{out, wt + ":" + base}
			if tc.args != nil {
				args = tc.args(wt, out)
			}
			rc, stdout, stderr := f.run(reviewDiff, args...)
			if rc != tc.wantRc || !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want rc %d, stderr containing %q", rc, stdout, stderr, tc.wantRc, tc.wantErr)
			}
			if tc.wantRc == 0 {
				if stdout != out+"\n" {
					t.Fatalf("stdout = %q, want the output path", stdout)
				}
				got, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range tc.wantFile(wt) {
					if !strings.Contains(string(got), want) {
						t.Errorf("output lacks %q:\n%.400s", want, got)
					}
				}
				if tc.lacks != "" && strings.Contains(string(got), tc.lacks) {
					t.Errorf("output still holds %q", tc.lacks)
				}
				if len(got) > 2*maxFileDiffBytes {
					t.Errorf("output is %d bytes: an oversized diff was inlined", len(got))
				}
			}
			f.wantReason(t, tc.reason)
		})
	}

	t.Run("git absent from PATH", func(t *testing.T) {
		f := newFx(t.TempDir(), nil, map[string]string{"PATH": filepath.Join(t.TempDir(), "none")})
		if rc, _, e := f.run(reviewDiff, "/tmp/out", "/w:abc"); rc != 2 || !strings.Contains(e, "no git binary found on PATH") {
			t.Fatalf("rc=%d stderr=%q", rc, e)
		}
		f.wantReason(t, "git-unresolved")
	})
}

func TestSplitFileDiffs(t *testing.T) {
	d := "diff --git a/x b/x\n+1\ndiff --git a/y b/y\n+2\n"
	parts := splitFileDiffs(d)
	if len(parts) != 2 || strings.Join(parts, "") != d || !strings.HasPrefix(parts[1], "diff --git a/y") {
		t.Fatalf("parts = %q", parts)
	}
}
