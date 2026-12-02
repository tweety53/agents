package visual

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard visual-verdict — minimal HEAD-stamped pass/fail gate recording
// that visual verification ran at the worktree's current HEAD.
//
// Usage:
//
//	flow-guard visual-verdict <worktree> pass
//	flow-guard visual-verdict <worktree> fail <screen>...
//	flow-guard visual-verdict <worktree> [check]
//
// Exit codes:
//
//	0  verdict is PASS at current HEAD
//	1  verdict is FAIL, MISSING, or STALE (HEAD moved since verdict was recorded),
//	   or `pass` over a FAIL recorded at the same HEAD
//	2  usage error or git error
func init() { core.Registry["visual-verdict"] = visualVerdict }

type verdictRecord struct {
	Head    string   `json:"head"`
	Verdict string   `json:"verdict"`
	Failing []string `json:"failing,omitempty"`
}

func visualVerdict(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		core.Reason(env, "usage")
		fmt.Fprintln(stderr, "usage: flow-guard visual-verdict <worktree> [pass | fail <screen>... | check]")
		return 2
	}
	wt := core.CleanAbs(env, args[0])
	action := "check"
	if len(args) >= 2 {
		action = args[1]
	}
	if action != "check" && action != "pass" && action != "fail" {
		core.Reason(env, "usage")
		fmt.Fprintf(stderr, "usage: visual-verdict: unknown action %q\n", action)
		return 2
	}
	if action == "fail" && len(args) < 3 {
		core.Reason(env, "usage")
		fmt.Fprintln(stderr, "usage: visual-verdict <worktree> fail <screen>...")
		return 2
	}

	git := core.EnvGit(env)
	headOut, ok := core.Capture(git("-C", wt, "rev-parse", "HEAD"))
	if !ok {
		core.Reason(env, "git-failed")
		fmt.Fprintf(stderr, "visual-verdict: cannot resolve HEAD in %s\n", wt)
		return 2
	}
	head := strings.TrimSpace(headOut)

	pathOut, ok := core.Capture(git("-C", wt, "rev-parse", "--git-path", "flow-visual-verdict"))
	if !ok {
		core.Reason(env, "git-failed")
		fmt.Fprintf(stderr, "visual-verdict: cannot resolve git-path in %s\n", wt)
		return 2
	}
	stampPath := strings.TrimSpace(pathOut)
	if !filepath.IsAbs(stampPath) {
		stampPath = filepath.Join(wt, stampPath)
	}

	switch action {
	case "pass":
		// A FAIL stands for the HEAD it was recorded at: only a new commit
		// (the fix, or the visual-verification.md entry) clears it.
		if raw, err := os.ReadFile(stampPath); err == nil {
			var prev verdictRecord
			if json.Unmarshal(raw, &prev) == nil && prev.Head == head && prev.Verdict == "FAIL" {
				core.Reason(env, "fail-standing")
				fmt.Fprintf(stderr, "visual-verdict: a FAIL (%s) is recorded at %s — commit the fix first; pass is refused at the same HEAD\n", strings.Join(prev.Failing, ", "), head)
				return 1
			}
		}
		rec := verdictRecord{Head: head, Verdict: "PASS"}
		if err := writeVerdictRecord(stampPath, rec); err != nil {
			core.Reason(env, "write-failed")
			fmt.Fprintf(stderr, "visual-verdict: write %s: %v\n", stampPath, err)
			return 2
		}
		fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS %s\n", head)
		return 0

	case "fail":
		screens := args[2:]
		rec := verdictRecord{Head: head, Verdict: "FAIL", Failing: screens}
		if err := writeVerdictRecord(stampPath, rec); err != nil {
			core.Reason(env, "write-failed")
			fmt.Fprintf(stderr, "visual-verdict: write %s: %v\n", stampPath, err)
			return 2
		}
		core.Reason(env, "visual-fail")
		fmt.Fprintf(stdout, "VISUAL-VERDICT: FAIL %s (%s)\n", head, strings.Join(screens, ", "))
		return 1

	default: // check
		raw, err := os.ReadFile(stampPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				core.Reason(env, "verdict-missing")
				fmt.Fprintf(stderr, "VISUAL-VERDICT: MISSING — no visual verdict recorded for %s\n", wt)
				return 1
			}
			core.Reason(env, "verdict-unreadable")
			fmt.Fprintf(stderr, "VISUAL-VERDICT: UNREADABLE — %s: %v\n", stampPath, err)
			return 1
		}
		var rec verdictRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			core.Reason(env, "verdict-unreadable")
			fmt.Fprintf(stderr, "VISUAL-VERDICT: UNREADABLE — parse %s: %v\n", stampPath, err)
			return 1
		}
		if rec.Head != head {
			core.Reason(env, "verdict-stale")
			fmt.Fprintf(stderr, "VISUAL-VERDICT: STALE — recorded at %s, HEAD is %s\n", rec.Head, head)
			return 1
		}
		if rec.Verdict != "PASS" {
			core.Reason(env, "visual-fail")
			fmt.Fprintf(stderr, "VISUAL-VERDICT: FAIL (%s)\n", strings.Join(rec.Failing, ", "))
			return 1
		}
		fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS %s\n", head)
		return 0
	}
}

func writeVerdictRecord(path string, rec verdictRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".flow-visual-verdict-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
