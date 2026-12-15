package gitops

import (
	"os"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestIgnoreScratch(t *testing.T) {
	const (
		scratchPrefix = "ignore-scratch: committed abc123def456"
		gitignore     = ".gitignore"
	)
	steps := func(wt string) map[string]core.Result {
		k := func(a ...string) string { return "git -C " + wt + " " + strings.Join(a, " ") }
		return map[string]core.Result{
			k("check-ignore", "-q", "--no-index", ".flow/sdd/"):                                     code(1),
			k("check-ignore", "-q", "--no-index", ".flow/changes/"):                                 code(1),
			k("diff", "--cached", "--quiet"):                                                        ok(""),
			k("add", ".gitignore"):                                                                  ok(""),
			k("rm", "-r", "-q", "--cached", "--ignore-unmatch", ".flow/sdd", ".flow/changes"):       ok(""),
			k("commit", "-q", "-m", "chore: ignore .flow/ scratch", "-m", "Flow-Key: flow.kickoff"): ok(""),
			k("rev-parse", "--short=12", "HEAD"):                                                    ok("abc123def456\n"),
		}
	}
	gitignoreOf := func(t *testing.T, wt string) string {
		b, _ := os.ReadFile(wt + "/" + gitignore)
		return string(b)
	}

	for _, tc := range []struct {
		name     string
		existing string // .gitignore on disk, "" for none
		over     func(wt string) map[string]core.Result
		wantRc   int
		wantOut  string
		wantErr  string
		wantFile string // .gitignore afterwards, "" to skip the check
		reason   string
		noCommit bool
	}{
		{name: "creates the ignore file and commits", wantRc: 0, wantOut: scratchPrefix,
			wantFile: ".flow/sdd/\n.flow/changes/\n"},
		{name: "appends after a missing trailing newline", existing: "node_modules", wantRc: 0, wantOut: scratchPrefix,
			wantFile: "node_modules\n.flow/sdd/\n.flow/changes/\n"},
		{name: "only the missing entry is appended", existing: ".flow/sdd/\n", wantRc: 0, wantOut: scratchPrefix,
			wantFile: ".flow/sdd/\n.flow/changes/\n",
			over: func(wt string) map[string]core.Result {
				return map[string]core.Result{"git -C " + wt + " check-ignore -q --no-index .flow/sdd/": ok("")}
			}},
		{name: "already ignored writes nothing", wantRc: 0, noCommit: true,
			over: func(wt string) map[string]core.Result {
				return map[string]core.Result{
					"git -C " + wt + " check-ignore -q --no-index .flow/sdd/":     ok(""),
					"git -C " + wt + " check-ignore -q --no-index .flow/changes/": ok(""),
				}
			}},
		{name: "staged index is refused", wantRc: 1, wantErr: "staged index", reason: "staged-index-not-empty", noCommit: true,
			over: func(wt string) map[string]core.Result {
				return map[string]core.Result{"git -C " + wt + " diff --cached --quiet": code(1)}
			}},
		{name: "a failing git step is named", wantRc: 1, wantErr: "git commit failed", reason: "git-step-failed",
			over: func(wt string) map[string]core.Result {
				return map[string]core.Result{"git -C " + wt + " commit -q -m chore: ignore .flow/ scratch -m Flow-Key: flow.kickoff": failMsg(1, "hook said no\n")}
			}},
		{name: "an unreadable HEAD after the commit fails", wantRc: 1, wantErr: "git rev-parse failed", reason: "git-step-failed",
			over: func(wt string) map[string]core.Result {
				return map[string]core.Result{"git -C " + wt + " rev-parse --short=12 HEAD": code(128)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt := t.TempDir()
			if tc.existing != "" {
				guardtest.WriteFile(t, wt+"/"+gitignore, tc.existing)
			}
			var over map[string]core.Result
			if tc.over != nil {
				over = tc.over(wt)
			}
			f := newFx("", merge(steps(wt), over), nil)
			rc, stdout, stderr := f.run(ignoreScratch, wt)
			if rc != tc.wantRc || !strings.HasPrefix(stdout, tc.wantOut) || !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want rc %d, out %q, err %q", rc, stdout, stderr, tc.wantRc, tc.wantOut, tc.wantErr)
			}
			if tc.wantFile != "" && gitignoreOf(t, wt) != tc.wantFile {
				t.Fatalf(".gitignore = %q, want %q", gitignoreOf(t, wt), tc.wantFile)
			}
			if tc.noCommit && f.calledPrefix("git -C "+wt+" commit") {
				t.Fatal("committed")
			}
			f.wantReason(t, tc.reason)
		})
	}

	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{nil, {"a", "b"}} {
			f := newFx("", nil, nil)
			if rc, _, _ := f.run(ignoreScratch, args...); rc != 2 {
				t.Fatalf("args %v: rc=%d, want 2", args, rc)
			}
			f.wantReason(t, "usage")
		}
	})
	t.Run("not a directory", func(t *testing.T) {
		f := newFx("", nil, nil)
		if rc, _, e := f.run(ignoreScratch, t.TempDir()+"/missing"); rc != 2 || !strings.Contains(e, "is not a directory") {
			t.Fatalf("rc=%d stderr=%q", rc, e)
		}
		f.wantReason(t, "not-a-directory")
	})
}
