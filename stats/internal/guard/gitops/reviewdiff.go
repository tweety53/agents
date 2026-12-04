package gitops

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard review-diff — write a combined panel review diff across one or
// more worktree:base pairs, applying each worktree's `## panel diff exclude`
// globs from `.flow/project.md`.
//
// Usage: flow-guard review-diff <out-file> <worktree>:<base>...
func init() { core.Registry["review-diff"] = reviewDiff }

func reviewDiff(args []string, env core.Env, stdout, stderr io.Writer) int {
	const usage = "usage: flow-guard review-diff <out-file> <worktree>:<base>...\n"
	if len(args) < 2 || args[0] == "" {
		fmt.Fprint(stderr, usage)
		core.Reason(env, "usage")
		return 2
	}
	outPath := core.Abs(env, args[0])
	git, ok := core.ResolveGit(env, "review-diff", stderr)
	if !ok {
		core.Reason(env, "git-unresolved")
		return 2
	}
	var combined bytes.Buffer
	for _, spec := range args[1:] {
		idx := strings.LastIndex(spec, ":")
		if idx <= 0 || idx == len(spec)-1 {
			fmt.Fprintf(stderr, "review-diff: expected <worktree>:<base>, got %q\n", spec)
			core.Reason(env, "usage")
			return 2
		}
		wt, base := core.Abs(env, spec[:idx]), spec[idx+1:]
		excludes := reviewDiffExcludes(env, wt)
		diffArgs := []string{"-C", wt, "-c", "core.quotePath=false", "diff", "--irreversible-delete", base, "--", "."}
		diffArgs = append(diffArgs, excludes...)
		rc, out := Stdout(env, "", git, diffArgs...)
		if rc != 0 {
			fmt.Fprintf(stderr, "DIFF-FAILED: %s: %s\n", wt, strings.TrimSpace(out))
			core.Reason(env, "diff-failed")
			return 1
		}
		fmt.Fprintf(&combined, "# worktree: %s — merge base %s\n", wt, base)
		combined.WriteString(out)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		fmt.Fprintf(stderr, "review-diff: mkdir %s: %v\n", filepath.Dir(outPath), err)
		core.Reason(env, "write-failed")
		return 1
	}
	if err := os.WriteFile(outPath, combined.Bytes(), 0o644); err != nil {
		fmt.Fprintf(stderr, "review-diff: write %s: %v\n", outPath, err)
		core.Reason(env, "write-failed")
		return 1
	}
	fmt.Fprintln(stdout, outPath)
	return 0
}

func reviewDiffExcludes(env core.Env, wt string) []string {
	cmd := core.RunSibling(env, "project-get", wt, "panel diff exclude")
	cmd.Env = core.ChildEnv(env)
	raw, err := cmd.Output()
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range Fenced(string(raw)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, ":(glob,exclude)"+line)
	}
	return out
}
