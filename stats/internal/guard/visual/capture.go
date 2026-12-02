package visual

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// flow-guard visual-capture — run the project's declared `## visual verification`
// capture command, locate output screenshots, and pair each with its mockup PNG
// as a simple side-by-side `mockup | actual` image for multimodal inspection.
//
// Usage: flow-guard visual-capture <worktree> [--spec <spec>] [--out <dir>]
//
// With --spec, only screenshots under a path segment starting with a spec's
// basename (Playwright's `<spec>-snapshots/`) are listed: the other specs'
// baselines were not captured by this run.
//
// Pairing: a screenshot pairs with the mockup whose file stem is the
// screenshot's stem less a trailing `-darwin`/`-linux`/`-win32`, then, when
// that names no frame, less one more `-<project>` segment. Of mockups sharing
// a stem the most recently written wins. Prints `SCREENSHOT:` per capture,
// `PAIR:` per pair and `UNPAIRED:` per capture no frame matches.
//
// Exit codes:
//
//	0  capture ran cleanly and screenshots were located (and paired if mockups exist)
//	1  capture command failed/timed out, no PNG screenshots found, mockups unreadable, or pair write failed
//	2  usage error, missing/ambiguous config, missing `--spec`, invalid FLOW_VISUAL_CAPTURE_TIMEOUT,
//	   unlistable or missing regression checkout worktree, or a failing prepare-workspace
func init() { core.Registry["visual-capture"] = visualCapture }

const defaultCaptureTimeout = 10 * time.Minute

func visualCapture(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		core.Reason(env, "usage")
		fmt.Fprintln(stderr, "usage: flow-guard visual-capture <worktree> [--spec <spec>] [--out <dir>]")
		return 2
	}
	wt := core.CleanAbs(env, args[0])
	var spec, outDir string
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--spec":
			if i+1 >= len(args) {
				core.Reason(env, "usage")
				fmt.Fprintln(stderr, "usage: visual-capture: --spec requires an argument")
				return 2
			}
			i++
			spec = args[i]
		case "--out":
			if i+1 >= len(args) {
				core.Reason(env, "usage")
				fmt.Fprintln(stderr, "usage: visual-capture: --out requires an argument")
				return 2
			}
			i++
			outDir = core.CleanAbs(env, args[i])
		default:
			core.Reason(env, "usage")
			fmt.Fprintf(stderr, "usage: visual-capture: unknown argument %q\n", args[i])
			return 2
		}
	}

	cfgPath := filepath.Join(wt, ".flow", "project.md")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		core.Reason(env, "config-missing")
		fmt.Fprintf(stderr, "visual-capture: cannot read %s: %v\n", cfgPath, err)
		return 2
	}
	cfgText := string(raw)
	if n := core.HeadingCount(cfgText); n != 1 {
		core.Reason(env, "config-invalid")
		fmt.Fprintf(stderr, "visual-capture: %s has %d `## visual verification` sections, want 1\n", cfgPath, n)
		return 2
	}
	cells := core.Cells(cfgText)
	captureCmd := cells["capture"]
	shotsRel := cells["screenshots"]
	if captureCmd == "" || shotsRel == "" {
		core.Reason(env, "config-incomplete")
		fmt.Fprintf(stderr, "visual-capture: %s must declare both `capture` and `screenshots` in `## visual verification`\n", cfgPath)
		return 2
	}
	if strings.Contains(captureCmd, "<spec>") && spec == "" {
		core.Reason(env, "spec-missing")
		fmt.Fprintln(stderr, "visual-capture: `capture` command contains `<spec>` — pass `--spec <spec>`")
		return 2
	}

	captureRoot := wt
	if reg := cells["regression checkout"]; reg != "" {
		regMain := cellPath(wt, reg)
		git := core.EnvGit(env)
		branchOut, ok := core.Capture(git("-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"))
		branch := strings.TrimSpace(branchOut)
		if !ok || branch == "" {
			core.Reason(env, "regression-worktree-missing")
			fmt.Fprintf(stderr, "visual-capture: regression checkout %s requires a branch worktree, but %s has no branch\n", regMain, wt)
			return 2
		}
		listOut, err := git("-C", regMain, "worktree", "list", "--porcelain").CombinedOutput()
		if err != nil {
			core.Reason(env, "regression-worktree-unlisted")
			fmt.Fprintf(stderr, "visual-capture: cannot list the worktrees of regression checkout %s: %v\n%s", regMain, err, listOut)
			return 2
		}
		regWt := worktreeOn(string(listOut), branch)
		if regWt == "" {
			core.Reason(env, "regression-worktree-missing")
			fmt.Fprintf(stderr, "visual-capture: regression checkout %s has no worktree on branch %q — refusing to run in main checkout\n", regMain, branch)
			return 2
		}
		captureRoot = regWt
	}

	timeout := defaultCaptureTimeout
	if rawTimeout := env.Getenv("FLOW_VISUAL_CAPTURE_TIMEOUT"); rawTimeout != "" {
		d, err := time.ParseDuration(rawTimeout)
		if err != nil || d <= 0 {
			core.Reason(env, "timeout-invalid")
			fmt.Fprintf(stderr, "visual-capture: FLOW_VISUAL_CAPTURE_TIMEOUT=%q is not a positive duration (e.g. 10m)\n", rawTimeout)
			return 2
		}
		timeout = d
	}
	childEnv, prepErr := buildCaptureEnv(env, wt)
	if prepErr != "" {
		core.Reason(env, "prepare-workspace-failed")
		fmt.Fprintf(stderr, "visual-capture: flow-guard prepare-workspace failed on %s — no capture ran:\n%s", wt, prepErr)
		return 2
	}

	cmdStr := strings.ReplaceAll(captureCmd, "<spec>", spec)
	out, timedOut, err := runWithTimeout(cmdStr, captureRoot, childEnv, timeout, outFileDir(wt))
	if timedOut {
		core.Reason(env, "capture-timeout-failed")
		fmt.Fprintf(stderr, "visual-capture: capture command timed out after %s\n%s\n", timeout, tailLines(out, 30))
		return 1
	}
	if err != nil {
		core.Reason(env, "capture-failed")
		fmt.Fprintf(stderr, "visual-capture: capture command failed: %v\n%s\n", err, tailLines(out, 30))
		return 1
	}

	shotsDir := cellPath(captureRoot, shotsRel)
	shots, err := findPNGs(shotsDir)
	if err != nil {
		core.Reason(env, "screenshots-unreadable")
		fmt.Fprintf(stderr, "visual-capture: scan %s: %v\n", shotsDir, err)
		return 1
	}
	if spec != "" {
		shots = shotsOfSpecs(shotsDir, shots, spec)
	}
	if len(shots) == 0 {
		core.Reason(env, "screenshots-missing")
		fmt.Fprintf(stderr, "visual-capture: no PNG screenshots found under %s%s\n", shotsDir, map[bool]string{true: " for --spec " + spec}[spec != ""])
		return 1
	}
	for _, s := range shots {
		fmt.Fprintf(stdout, "SCREENSHOT: %s\n", s)
	}

	mockupsRel := cells["mockups"]
	if mockupsRel == "" {
		return 0
	}
	mockupsDir := cellPath(wt, mockupsRel)
	mockupByStem, err := indexPNGsByStem(mockupsDir)
	if err != nil {
		core.Reason(env, "mockups-unreadable")
		fmt.Fprintf(stderr, "visual-capture: mockups %s: %v\n", mockupsDir, err)
		return 1
	}
	if len(mockupByStem) == 0 {
		return 0
	}
	if outDir == "" {
		outDir = filepath.Join(wt, ".superpowers", "sdd", "visual-pairs")
	}
	usedOut := map[string]bool{}
	for _, s := range shots {
		stem, mockupPath, ok := pairStem(strings.TrimSuffix(filepath.Base(s), filepath.Ext(s)), mockupByStem)
		if !ok {
			fmt.Fprintf(stdout, "UNPAIRED: %s\n", s)
			continue
		}
		pairName := stem
		pairPath := filepath.Join(outDir, pairName+".png")
		if usedOut[pairPath] {
			rel, rerr := filepath.Rel(shotsDir, s)
			if rerr == nil {
				pairName = strings.ReplaceAll(strings.TrimSuffix(rel, filepath.Ext(rel)), string(filepath.Separator), "__")
				pairPath = filepath.Join(outDir, pairName+".png")
			}
			for n := 2; usedOut[pairPath]; n++ {
				pairPath = filepath.Join(outDir, fmt.Sprintf("%s-%d.png", pairName, n))
			}
		}
		usedOut[pairPath] = true
		if err := writeSideBySidePNG(mockupPath, s, pairPath); err != nil {
			core.Reason(env, "pair-write-failed")
			fmt.Fprintf(stderr, "visual-capture: pair %s: %v\n", stem, err)
			return 1
		}
		fmt.Fprintf(stdout, "PAIR: %s %s (mockup=%s actual=%s)\n", stem, pairPath, mockupPath, s)
	}
	return 0
}

// buildCaptureEnv is the capture's environment: the worktree's workspace
// (prepare-workspace's KEY=value lines, a variable the caller sets winning)
// on a change branch or a detached HEAD, as run-verify-list builds it. A
// failing prepare-workspace returns its output, never the defaults, which
// name the dev workspace's own store.
func buildCaptureEnv(env core.Env, wt string) ([]string, string) {
	childEnv := core.ChildEnv(env)
	branch, _ := core.Capture(core.EnvGit(env)("-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"))
	branch = strings.TrimSpace(branch)
	if _, isChange := gitops.ChangeName(branch); !isChange && branch != "" {
		return childEnv, ""
	}
	var out, errb bytes.Buffer
	if core.Registry["prepare-workspace"]([]string{wt}, env, &out, &errb) != 0 {
		return nil, out.String() + errb.String()
	}
	for _, kv := range core.ReadLines(out.String()) {
		if k, _, ok := strings.Cut(kv, "="); ok && core.Exportable.MatchString(kv) && env.Getenv(k) == "" {
			childEnv = append(childEnv, kv)
		}
	}
	return childEnv, ""
}

// outFileDir is where the capture's combined output is written: a file, not
// a pipe, so a child the capture leaves running never holds the guard open.
func outFileDir(wt string) string { return filepath.Join(wt, ".superpowers", "sdd") }

// runWithTimeout runs cmdStr in its own process group, its output in a file.
// On timeout the group gets SIGTERM (Playwright stops its browsers) and Wait
// gives up WaitDelay later, as run-verify-list's rgtRun does; then the group
// gets SIGKILL, since Go kills only the leader and a child ignoring SIGTERM
// would keep running and hold its port.
func runWithTimeout(cmdStr, dir string, env []string, timeout time.Duration, outDir string) (output string, timedOut bool, err error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", false, err
	}
	f, err := os.CreateTemp(outDir, ".visual-capture-*.out")
	if err != nil {
		return "", false, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdStr)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	timedOut = ctx.Err() == context.DeadlineExceeded
	if timedOut {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH: the group is already gone
	}
	out, _ := os.ReadFile(f.Name())
	return string(out), timedOut, err
}

// shotsOfSpecs keeps the screenshots under a path segment (relative to root)
// starting with one of spec's basenames, a `:line` suffix and flags ignored.
func shotsOfSpecs(root string, shots []string, spec string) []string {
	var names []string
	for _, f := range strings.Fields(spec) {
		if strings.HasPrefix(f, "-") {
			continue
		}
		f, _, _ = strings.Cut(f, ":")
		names = append(names, filepath.Base(f))
	}
	var kept []string
	for _, s := range shots {
		rel, err := filepath.Rel(root, s)
		if err != nil {
			continue
		}
	segments:
		for _, seg := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
			for _, n := range names {
				if strings.HasPrefix(seg, n) {
					kept = append(kept, s)
					break segments
				}
			}
		}
	}
	return kept
}

// pairStem is the frame stem a screenshot stem pairs with: less its platform
// suffix, then less one `-<project>` segment (Playwright's
// `<name>-<project>-<platform>.png`).
func pairStem(stem string, mockups map[string]string) (string, string, bool) {
	stem = stripPlatformSuffix(stem)
	if p, ok := mockups[stem]; ok {
		return stem, p, true
	}
	if i := strings.LastIndex(stem, "-"); i > 0 {
		if p, ok := mockups[stem[:i]]; ok {
			return stem[:i], p, true
		}
	}
	return stem, "", false
}

func stripPlatformSuffix(stem string) string {
	for _, suf := range []string{"-darwin", "-linux", "-win32"} {
		if strings.HasSuffix(stem, suf) {
			return strings.TrimSuffix(stem, suf)
		}
	}
	return stem
}

func findPNGs(root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".png") {
			paths = append(paths, p)
		}
		return nil
	})
	sort.Strings(paths)
	return paths, err
}

// indexPNGsByStem indexes mockup PNGs under root by stem. Of frames sharing a
// stem across tag directories the most recently written wins — tag names do
// not sort by age (designer-10 sorts before designer-9).
func indexPNGsByStem(root string) (map[string]string, error) {
	paths, err := findPNGs(root)
	if err != nil {
		return nil, err
	}
	idx := make(map[string]string, len(paths))
	newest := make(map[string]time.Time, len(paths))
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		if prev, ok := newest[stem]; !ok || !fi.ModTime().Before(prev) {
			idx[stem], newest[stem] = p, fi.ModTime()
		}
	}
	return idx, nil
}

func writeSideBySidePNG(leftPath, rightPath, outPath string) error {
	left, err := decodePNG(leftPath)
	if err != nil {
		return err
	}
	right, err := decodePNG(rightPath)
	if err != nil {
		return err
	}
	const divider = 2
	lw, lh := left.Bounds().Dx(), left.Bounds().Dy()
	rw, rh := right.Bounds().Dx(), right.Bounds().Dy()
	h := max(lh, rh)
	dst := image.NewRGBA(image.Rect(0, 0, lw+divider+rw, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.RGBA{R: 128, G: 128, B: 128, A: 255}}, image.Point{}, draw.Src)
	draw.Draw(dst, image.Rect(0, 0, lw, lh), left, left.Bounds().Min, draw.Src)
	draw.Draw(dst, image.Rect(lw+divider, 0, lw+divider+rw, rh), right, right.Bounds().Min, draw.Src)
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pair-*.png")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := png.Encode(tmp, dst); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func decodePNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}
