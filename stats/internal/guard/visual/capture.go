package visual

import (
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

	"github.com/tweety53/agents/stats/internal/guard/core"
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
//	1  capture command failed or produced no PNG screenshots
//	2  usage error, missing `.flow/project.md`, or missing `capture`/`screenshots` row
func init() { core.Registry["visual-capture"] = visualCapture }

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
	cells := parseVisualCells(string(raw))
	captureCmd := cells["capture"]
	shotsRel := cells["screenshots"]
	if captureCmd == "" || shotsRel == "" {
		core.Reason(env, "config-incomplete")
		fmt.Fprintf(stderr, "visual-capture: %s must declare both `capture` and `screenshots` in `## visual verification`\n", cfgPath)
		return 2
	}

	captureRoot := wt
	if reg := cells["regression checkout"]; reg != "" {
		captureRoot = reg
	}
	cmdStr := strings.ReplaceAll(captureCmd, "<spec>", spec)
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = captureRoot
	if env.Environ != nil {
		cmd.Env = env.Environ()
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		core.Reason(env, "capture-failed")
		fmt.Fprintf(stderr, "visual-capture: capture command failed: %v\n%s\n", err, tailLines(string(out), 30))
		return 1
	}

	shotsDir := shotsRel
	if !filepath.IsAbs(shotsDir) {
		shotsDir = filepath.Join(captureRoot, shotsRel)
	}
	shots, err := findPNGs(shotsDir)
	if err != nil || len(shots) == 0 {
		core.Reason(env, "no-screenshots")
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
	mockupsDir := mockupsRel
	if !filepath.IsAbs(mockupsDir) {
		mockupsDir = filepath.Join(wt, mockupsRel)
	}
	mockupByStem := indexPNGsByStem(mockupsDir)
	if len(mockupByStem) == 0 {
		return 0
	}
	if outDir == "" {
		outDir = filepath.Join(wt, ".superpowers", "sdd", "visual-pairs")
	}
	for _, s := range shots {
		stem := strings.TrimSuffix(filepath.Base(s), filepath.Ext(s))
		mockupPath, ok := mockupByStem[stem]
		if !ok {
			continue
		}
		pairPath := filepath.Join(outDir, stem+".png")
		if err := writeSideBySidePNG(mockupPath, s, pairPath); err != nil {
			core.Reason(env, "pair-write-failed")
			fmt.Fprintf(stderr, "visual-capture: pair %s: %v\n", stem, err)
			return 1
		}
		fmt.Fprintf(stdout, "PAIR: %s %s (mockup=%s actual=%s)\n", stem, pairPath, mockupPath, s)
	}
	return 0
}

func parseVisualCells(text string) map[string]string {
	out := map[string]string{}
	for _, l := range core.SectionLines(text) {
		if cells := core.SplitCells(l.Text); len(cells) == 2 {
			k := core.FoldCell(cells[0])
			if k != "" && k != "setting" && k != "command" {
				if _, exists := out[k]; !exists {
					out[k] = core.TrimCell(cells[1])
				}
			}
		}
	}
	return out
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

func indexPNGsByStem(root string) map[string]string {
	paths, err := findPNGs(root)
	if err != nil {
		return nil
	}
	idx := make(map[string]string, len(paths))
	for _, p := range paths {
		stem := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		if _, exists := idx[stem]; !exists {
			idx[stem] = p
		}
	}
	return idx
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
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	if err := png.Encode(f, dst); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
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
