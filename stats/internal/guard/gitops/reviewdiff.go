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
// more worktree:base pairs, applying each worktree's committed
// `panel_diff_exclude` globs from `.flow/project.yaml`. Settings that cannot be
// read are exit 2: the diff would hold what the project excludes.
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
		excludes, err := reviewDiffExcludes(env, wt, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "review-diff: %s\n", core.Sanitize(err.Error()))
			core.Reason(env, "project-settings-refused")
			return 2
		}
		diffArgs := []string{"-C", wt, "-c", "core.quotePath=false", "diff", "--irreversible-delete", base, "--", "."}
		diffArgs = append(diffArgs, excludes...)
		rc, out := Stdout(env, "", git, diffArgs...)
		if rc != 0 {
			fmt.Fprintf(stderr, "DIFF-FAILED: %s: %s\n", wt, strings.TrimSpace(out))
			core.Reason(env, "diff-failed")
			return 1
		}
		fmt.Fprintf(&combined, "# worktree: %s — merge base %s\n", wt, base)
		combined.WriteString(capFileDiffs(out, wt, base))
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

func reviewDiffExcludes(env core.Env, wt string, stderr io.Writer) ([]string, error) {
	p, err := CommittedSettings(env, wt, "panel_diff_exclude", "review-diff", stderr)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, glob := range p.PanelDiffExclude {
		// An empty pathspec would exclude every file.
		if strings.TrimSpace(glob) != "" {
			out = append(out, ":(glob,exclude)"+glob)
		}
	}
	return out, nil
}

// maxFileDiffBytes is the largest single-file diff review-diff inlines.
const maxFileDiffBytes = 100 * 1024

// capFileDiffs replaces each per-file diff larger than maxFileDiffBytes with a
// one-line pointer to the git command that shows it.
func capFileDiffs(diff, wt, base string) string {
	var sb strings.Builder
	for _, part := range splitFileDiffs(diff) {
		if len(part) <= maxFileDiffBytes || !strings.HasPrefix(part, "diff --git ") {
			sb.WriteString(part)
			continue
		}
		header, _, _ := strings.Cut(part, "\n")
		path := header[strings.LastIndex(header, " b/")+3:]
		fmt.Fprintf(&sb, "%s: diff omitted (%d KB) — see git -C %s diff -U0 --word-diff=porcelain %s -- %s\n",
			path, len(part)/1024, wt, base, path)
	}
	return sb.String()
}

// splitFileDiffs cuts a diff before each "diff --git" line, keeping the bytes.
func splitFileDiffs(diff string) []string {
	var parts []string
	for {
		i := -1
		if len(diff) > 0 {
			i = strings.Index(diff[1:], "\ndiff --git ")
		}
		if i < 0 {
			return append(parts, diff)
		}
		parts = append(parts, diff[:i+2])
		diff = diff[i+2:]
	}
}
