package visual

import (
	"bytes"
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
// that visual verification ran at the HEAD of every worktree it covers.
//
// Usage:
//
//	flow-guard visual-verdict [-change <name>] <worktree> pass
//	flow-guard visual-verdict [-change <name>] <worktree> fail <screen>...
//	flow-guard visual-verdict [-change <name>] <worktree> [check]
//
// <worktree> is the change's canonical worktree. When its project declares
// no `## visual verification` section, it alone is covered, always. Otherwise
// every worktree of the change -- <worktree> and the ones run-verify-list
// resolves (rvlKickoffBases: the `flow state` record for <change>, else the
// named siblings) -- is covered when its diff from its base touches the
// canonical `ui paths` (a sibling's paths as `<its repository name>/<path>`)
// or that cannot be answered: an unanswered question is never a pass.
// pass stamps every covered worktree at its own HEAD; fail stamps them, or
// <worktree> when none is covered. check passes when every covered worktree
// holds a PASS at its current HEAD -- trivially when none is covered.
//
// Exit codes:
//
//	0  verdict is PASS at current HEAD in every covered worktree
//	1  a covered worktree's verdict is FAIL, MISSING, UNREADABLE, or STALE
//	2  usage error or git error
func init() { core.Registry["visual-verdict"] = visualVerdict }

type verdictRecord struct {
	Head    string   `json:"head"`
	Verdict string   `json:"verdict"`
	Failing []string `json:"failing,omitempty"`
}

func visualVerdict(args []string, env core.Env, stdout, stderr io.Writer) int {
	usage := func(why string) int {
		core.Reason(env, "usage")
		fmt.Fprintf(stderr, "usage: flow-guard visual-verdict [-change <name>] <worktree> [pass | fail <screen>... | check]%s\n", why)
		return 2
	}
	change := ""
	if len(args) > 0 && args[0] == "-change" {
		if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") {
			return usage(" — -change needs a change name")
		}
		change, args = args[1], args[2:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage("")
	}
	action := "check"
	if len(args) >= 2 {
		action = args[1]
	}
	switch {
	case action != "check" && action != "pass" && action != "fail":
		return usage(fmt.Sprintf(" — unknown action %q", action))
	case action == "fail" && len(args) < 3:
		return usage(" — fail needs at least one <screen>")
	case action != "fail" && len(args) > 2:
		return usage(fmt.Sprintf(" — %s takes no further arguments", action))
	}
	wt := core.CleanAbs(env, args[0])

	type stamp struct{ wt, head, path string }
	var stamps []stamp
	git := core.EnvGit(env)
	covered := verdictWorktrees(env, change, wt, stdout)
	if len(covered) == 0 && action == "fail" {
		covered = []string{wt}
	}
	if len(covered) == 0 {
		fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS — no change worktree's diff touches `ui paths`\n")
		return 0
	}
	for _, w := range covered {
		headOut, ok := core.Capture(git("-C", w, "rev-parse", "HEAD"))
		if !ok {
			core.Reason(env, "git-failed")
			fmt.Fprintf(stderr, "visual-verdict: cannot resolve HEAD in %s — a change worktree that is gone or not a git worktree; restore it, or drop it from the change's `flow state` worktrees record, then re-run\n", w)
			return 2
		}
		pathOut, ok := core.Capture(git("-C", w, "rev-parse", "--git-path", "flow-visual-verdict"))
		if !ok {
			core.Reason(env, "git-failed")
			fmt.Fprintf(stderr, "visual-verdict: cannot resolve git-path in %s\n", w)
			return 2
		}
		p := strings.TrimSpace(pathOut)
		if !filepath.IsAbs(p) {
			p = filepath.Join(w, p)
		}
		stamps = append(stamps, stamp{w, strings.TrimSpace(headOut), p})
	}

	switch action {
	case "pass", "fail":
		rec := verdictRecord{Verdict: "PASS"}
		if action == "fail" {
			rec = verdictRecord{Verdict: "FAIL", Failing: args[2:]}
		}
		for _, s := range stamps {
			rec.Head = s.head
			if err := writeVerdictRecord(s.path, rec); err != nil {
				core.Reason(env, "write-failed")
				fmt.Fprintf(stderr, "visual-verdict: write %s: %v\n", s.path, err)
				return 2
			}
			if action == "pass" {
				fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS %s %s\n", s.head, s.wt)
			} else {
				fmt.Fprintf(stdout, "VISUAL-VERDICT: FAIL %s %s (%s)\n", s.head, s.wt, strings.Join(rec.Failing, ", "))
			}
		}
		if action == "fail" {
			core.Reason(env, "visual-fail")
			return 1
		}
		return 0

	default: // check
		rc := 0
		for _, s := range stamps {
			if reason, msg := checkVerdict(s.wt, s.head, s.path); reason != "" {
				if rc == 0 {
					core.Reason(env, reason)
				}
				rc = 1
				fmt.Fprintln(stderr, msg)
				continue
			}
			fmt.Fprintf(stdout, "VISUAL-VERDICT: PASS %s %s\n", s.head, s.wt)
		}
		return rc
	}
}

// checkVerdict is one worktree's check: the reason id and message when its
// stamp is not a PASS at head, "" when it is.
func checkVerdict(wt, head, stampPath string) (reason, msg string) {
	raw, err := os.ReadFile(stampPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "verdict-missing", fmt.Sprintf("VISUAL-VERDICT: MISSING — no visual verdict recorded for %s", wt)
		}
		return "verdict-unreadable", fmt.Sprintf("VISUAL-VERDICT: UNREADABLE — %s: %v", stampPath, err)
	}
	var rec verdictRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "verdict-unreadable", fmt.Sprintf("VISUAL-VERDICT: UNREADABLE — parse %s: %v", stampPath, err)
	}
	if rec.Head != head {
		return "verdict-stale", fmt.Sprintf("VISUAL-VERDICT: STALE — %s recorded at %s, HEAD is %s", wt, rec.Head, head)
	}
	if rec.Verdict != "PASS" {
		return "visual-fail", fmt.Sprintf("VISUAL-VERDICT: FAIL %s (%s)", wt, strings.Join(rec.Failing, ", "))
	}
	return "", ""
}

// verdictWorktrees is the worktrees the verdict covers (see the usage
// comment): canon alone when its project declares no visual section.
func verdictWorktrees(env core.Env, change, canon string, stdout io.Writer) []string {
	var probe bytes.Buffer
	none := func() ([]string, error) { return nil, nil }
	if visualTrigger(core.QuietReasons(env), canon, none, io.Discard, &probe) == 2 && strings.Contains(probe.String(), vtNotConfigured) {
		return []string{canon}
	}
	worktrees, bases := rvlKickoffBases(env, change, canon)
	var out []string
	if mb, _ := rvlOwnBase(env, canon, bases, stdout); rvlUIDiff(env, canon, canon, mb) != 1 {
		out = append(out, canon)
	}
	rc := canon
	if r, err := filepath.EvalSymlinks(canon); err == nil {
		rc = r
	}
	for _, s := range worktrees {
		rs := s
		if r, err := filepath.EvalSymlinks(s); err == nil {
			rs = r
		}
		if s != canon && rs != rc && rvlUIDiff(env, canon, s, bases[s]) != 1 {
			out = append(out, s)
		}
	}
	return out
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
