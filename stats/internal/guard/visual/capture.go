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
// Exit codes:
//
//	0  capture ran cleanly and screenshots were located (and paired if mockups exist)
//	1  capture command failed/timed out, no PNG screenshots found, mockups unreadable, or pair write failed
//	2  usage error, missing/ambiguous config, missing `--spec`, or missing regression checkout worktree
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
		regWt := rvsWorktreeOn(git("-C", regMain, "worktree", "list", "--porcelain"), branch)
		if regWt == "" {
			core.Reason(env, "regression-worktree-missing")
			fmt.Fprintf(stderr, "visual-capture: regression checkout %s has no worktree on branch %q — refusing to run in main checkout\n", regMain, branch)
			return 2
		}
		captureRoot = regWt
	}

	childEnv := buildCaptureEnv(env, wt, cfgText)
	timeout := defaultCaptureTimeout
	if rawTimeout := env.Getenv("FLOW_VISUAL_CAPTURE_TIMEOUT"); rawTimeout != "" {
		if d, err := time.ParseDuration(rawTimeout); err == nil && d > 0 {
			timeout = d
		}
	}

	cmdStr := strings.ReplaceAll(captureCmd, "<spec>", spec)
	out, timedOut, err := runWithTimeout(cmdStr, captureRoot, childEnv, timeout)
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
	if len(shots) == 0 {
		core.Reason(env, "screenshots-missing")
		fmt.Fprintf(stderr, "visual-capture: no PNG screenshots found under %s\n", shotsDir)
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
		stem := stripPlatformSuffix(strings.TrimSuffix(filepath.Base(s), filepath.Ext(s)))
		mockupPath, ok := mockupByStem[stem]
		if !ok {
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

func buildCaptureEnv(env core.Env, wt, cfgText string) []string {
	childEnv := core.ChildEnv(env)
	if !strings.Contains(cfgText, "## workspace isolation") {
		return childEnv
	}
	branch, _ := core.Capture(core.EnvGit(env)("-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"))
	if _, isChange := gitops.ChangeName(strings.TrimSpace(branch)); !isChange && strings.TrimSpace(branch) != "" {
		return childEnv
	}
	prepFn := core.Registry["prepare-workspace"]
	if prepFn == nil {
		return childEnv
	}
	var out, errb bytes.Buffer
	if prepFn([]string{wt}, env, &out, &errb) == 0 {
		for _, kv := range core.ReadLines(out.String()) {
			if k, _, ok := strings.Cut(kv, "="); ok && core.Exportable.MatchString(kv) && env.Getenv(k) == "" {
				childEnv = append(childEnv, kv)
			}
		}
	}
	return childEnv
}

func runWithTimeout(cmdStr, dir string, env []string, timeout time.Duration) (output string, timedOut bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdStr)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		return "", false, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return buf.String(), false, err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return buf.String(), true, ctx.Err()
	}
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

// indexPNGsByStem indexes mockup PNGs under root. Paths are sorted so a newer
// tag directory (e.g. v2 over v1) wins over an older one for the same stem.
func indexPNGsByStem(root string) (map[string]string, error) {
	paths, err := findPNGs(root)
	if err != nil {
		return nil, err
	}
	idx := make(map[string]string, len(paths))
	for _, p := range paths {
		stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		idx[stem] = p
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
