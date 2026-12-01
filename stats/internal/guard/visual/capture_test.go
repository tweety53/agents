package visual

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func writeTestPNG(t *testing.T, path string, w, h int, c color.RGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestVisualCaptureRunsCommandAndPairsMockups(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	// Prepare a mockup PNG and a capture script that writes an actual PNG.
	writeTestPNG(t, filepath.Join(wt, "mockups", "home.png"), 10, 20, color.RGBA{R: 255, A: 255})
	writeTestPNG(t, filepath.Join(wt, "seed", "home.png"), 12, 24, color.RGBA{B: 255, A: 255})

	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`ui paths`"+` | `+"`web/**`"+` |
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`mockups`"+` | `+"`mockups`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`mkdir -p shots && cp seed/home.png shots/home.png`"+` |
`)

	env := core.Env{Getenv: os.Getenv, Dir: wt}
	r := runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 0 {
		t.Fatalf("visual-capture rc=%d, want 0\nout=%s\nerr=%s", r.Rc, r.Stdout, r.Err)
	}
	if !strings.Contains(r.Stdout, "SCREENSHOT: "+filepath.Join(wt, "shots", "home.png")) {
		t.Errorf("stdout missing SCREENSHOT line:\n%s", r.Stdout)
	}
	if !strings.Contains(r.Stdout, "PAIR: home ") {
		t.Errorf("stdout missing PAIR line:\n%s", r.Stdout)
	}
	pairPath := filepath.Join(wt, ".superpowers", "sdd", "visual-pairs", "home.png")
	f, err := os.Open(pairPath)
	if err != nil {
		t.Fatalf("open pair png: %v", err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode pair png: %v", err)
	}
	// Side-by-side width: mockup(10) + divider(2) + actual(12) = 24, height: max(20, 24) = 24.
	if b := img.Bounds(); b.Dx() != 24 || b.Dy() != 24 {
		t.Errorf("pair dimensions = %dx%d, want 24x24", b.Dx(), b.Dy())
	}
}

func TestVisualCaptureErrors(t *testing.T) {
	t.Parallel()
	env := core.Env{Getenv: os.Getenv, Dir: t.TempDir()}

	if r := runGuard("visual-capture", nil, env); r.Rc != 2 || !strings.Contains(r.Err, "usage:") {
		t.Errorf("no args: rc=%d err=%q, want 2 and usage", r.Rc, r.Err)
	}

	wtNoCfg := t.TempDir()
	if r := runGuard("visual-capture", []string{wtNoCfg}, env); r.Rc != 2 {
		t.Errorf("missing config: rc=%d, want 2", r.Rc)
	}

	wtFail := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wtFail, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`exit 1`"+` |
`)
	if r := runGuard("visual-capture", []string{wtFail}, env); r.Rc != 1 {
		t.Errorf("failing capture: rc=%d, want 1", r.Rc)
	}
}
