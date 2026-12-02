package visual

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if b := img.Bounds(); b.Dx() != 24 || b.Dy() != 24 {
		t.Errorf("pair dimensions = %dx%d, want 24x24", b.Dx(), b.Dy())
	}
	// Mockup (red, 10 wide) on the left, a 2px divider, the actual (blue) on the right.
	if r, _, b, _ := img.At(0, 0).RGBA(); r>>8 != 255 || b>>8 != 0 {
		t.Errorf("pair left pixel = r%d b%d, want the red mockup", r>>8, b>>8)
	}
	if r, _, b, _ := img.At(12, 0).RGBA(); r>>8 != 0 || b>>8 != 255 {
		t.Errorf("pair right pixel = r%d b%d, want the blue capture", r>>8, b>>8)
	}
}

func TestVisualCaptureMissingSpecRefused(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`echo <spec> && mkdir -p shots`"+` |
`)
	env := core.Env{Getenv: os.Getenv, Dir: wt}
	r := runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 2 || !strings.Contains(r.Err, "--spec") {
		t.Fatalf("missing --spec with <spec> placeholder: rc=%d err=%q, want 2 naming --spec", r.Rc, r.Err)
	}
}

func TestVisualCapturePlatformSuffixTagAndCollision(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	// Older tag v1 (width 8) and newer tag v2 (width 14): v2 should win.
	writeTestPNG(t, filepath.Join(wt, "mockups", "v1", "home.png"), 8, 10, color.RGBA{R: 100, A: 255})
	writeTestPNG(t, filepath.Join(wt, "mockups", "v2", "home.png"), 14, 10, color.RGBA{R: 255, A: 255})
	// Two specs produce screenshots with the same basename and platform suffixes.
	writeTestPNG(t, filepath.Join(wt, "seed", "a", "home-darwin.png"), 10, 10, color.RGBA{B: 255, A: 255})
	writeTestPNG(t, filepath.Join(wt, "seed", "b", "home-linux.png"), 12, 10, color.RGBA{G: 255, A: 255})

	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`mockups`"+` | `+"`mockups`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`mkdir -p shots/a shots/b && cp seed/a/home-darwin.png shots/a/home-darwin.png && cp seed/b/home-linux.png shots/b/home-linux.png`"+` |
`)
	outDir := filepath.Join(wt, "pairs-out")
	env := core.Env{Getenv: os.Getenv, Dir: wt}
	r := runGuard("visual-capture", []string{wt, "--out", outDir}, env)
	if r.Rc != 0 {
		t.Fatalf("rc=%d want 0\nout=%s\nerr=%s", r.Rc, r.Stdout, r.Err)
	}
	var pairs []string
	for _, l := range strings.Split(r.Stdout, "\n") {
		if strings.HasPrefix(l, "PAIR: ") {
			pairs = append(pairs, l)
		}
	}
	if len(pairs) != 2 {
		t.Fatalf("got %d PAIR lines, want 2:\n%s", len(pairs), r.Stdout)
	}
	// Both pairs should use v2/home.png (width 14) and write to distinct files under outDir.
	seen := map[string]bool{}
	for _, p := range pairs {
		if !strings.Contains(p, filepath.Join("v2", "home.png")) {
			t.Errorf("pair did not pick newest tag v2: %s", p)
		}
		fields := strings.Fields(p)
		if len(fields) < 3 {
			t.Fatalf("malformed PAIR line: %s", p)
		}
		if seen[fields[2]] {
			t.Errorf("collision on pair output path %s:\n%s", fields[2], r.Stdout)
		}
		seen[fields[2]] = true
	}
}

func TestVisualCaptureRegressionCheckoutWorktree(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	mainRepo := filepath.Join(base, "app")
	regMain := filepath.Join(base, "reg")
	var g guardtest.FxGit
	g.CopyShape(mainRepo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	g.CopyShape(regMain, guardtest.RepoShape{Branch: "main", Commit: "base"})
	wt := filepath.Join(base, "app-worktrees", "feat")
	g.Git(mainRepo, "worktree", "add", "-q", "-b", "feat", wt)
	if g.Err != nil {
		t.Fatal(g.Err)
	}

	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`regression checkout`"+` | `+"`"+regMain+"`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`pwd > ran.txt && mkdir -p shots`"+` |
`)
	env := core.Env{Getenv: os.Getenv, Dir: wt}
	// Without a reg worktree on branch "feat", must refuse exit 2 and never run in regMain.
	r := runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 2 || !strings.Contains(r.Err, "regression checkout") {
		t.Fatalf("missing reg worktree: rc=%d err=%q, want 2 naming regression checkout", r.Rc, r.Err)
	}
	if _, err := os.Stat(filepath.Join(regMain, "ran.txt")); err == nil {
		t.Fatalf("capture ran in regMain instead of refusing")
	}

	// Add a reg worktree on branch "feat" and verify capture runs there.
	regWt := filepath.Join(base, "reg-worktrees", "feat")
	g.Git(regMain, "worktree", "add", "-q", "-b", "feat", regWt)
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	writeTestPNG(t, filepath.Join(regWt, "seed.png"), 4, 4, color.RGBA{R: 1, A: 255})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`regression checkout`"+` | `+"`"+regMain+"`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`mkdir -p shots && cp seed.png shots/ok.png`"+` |
`)
	r = runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 0 || !strings.Contains(r.Stdout, filepath.Join(regWt, "shots", "ok.png")) {
		t.Fatalf("with reg worktree: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
}

func TestVisualCaptureMockupsUnreadableAndCorruptPNG(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	writeTestPNG(t, filepath.Join(wt, "seed", "home.png"), 4, 4, color.RGBA{R: 1, A: 255})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`mockups`"+` | `+"`does-not-exist`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`mkdir -p shots && cp seed/home.png shots/home.png`"+` |
`)
	env := core.Env{Getenv: os.Getenv, Dir: wt}
	r := runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 1 || !strings.Contains(r.Err, "mockups") {
		t.Fatalf("missing mockups dir: rc=%d err=%q, want 1 naming mockups", r.Rc, r.Err)
	}

	// Corrupt PNG in mockups fails pairing with exit 1.
	guardtest.WriteFile(t, filepath.Join(wt, "bad-mockups", "home.png"), "not-a-png")
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |
| `+"`mockups`"+` | `+"`bad-mockups`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`mkdir -p shots && cp seed/home.png shots/home.png`"+` |
`)
	r = runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 1 || !strings.Contains(r.Err, "pair home") {
		t.Fatalf("corrupt mockup png: rc=%d err=%q, want 1 naming pair home", r.Rc, r.Err)
	}
}

func TestVisualCaptureTimeoutKillsProcessGroup(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), `# test
## visual verification

| Setting | Value |
|---|---|
| `+"`screenshots`"+` | `+"`shots`"+` |

| Command | Runs |
|---|---|
| `+"`capture`"+` | `+"`sleep 30 & wait`"+` |
`)
	getenv := func(k string) string {
		if k == "FLOW_VISUAL_CAPTURE_TIMEOUT" {
			return "100ms"
		}
		return os.Getenv(k)
	}
	env := core.Env{Getenv: getenv, Dir: wt}
	start := time.Now()
	r := runGuard("visual-capture", []string{wt}, env)
	if r.Rc != 1 || !strings.Contains(r.Err, "timed out") {
		t.Fatalf("timeout: rc=%d err=%q, want 1 and timed out", r.Rc, r.Err)
	}
	// Killing only the shell leaves its `sleep 30` child holding the output
	// pipe, so the guard would block its full 30s; the group kill returns at once.
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("timeout returned after %s: the capture's child process outlived the kill", d)
	}
}

func TestVisualCaptureErrors(t *testing.T) {
	t.Parallel()
	env := core.Env{Getenv: os.Getenv, Dir: t.TempDir()}

	if r := runGuard("visual-capture", nil, env); r.Rc != 2 || !strings.Contains(r.Err, "usage:") {
		t.Errorf("no args: rc=%d err=%q, want 2 and usage", r.Rc, r.Err)
	}
	if r := runGuard("visual-capture", []string{t.TempDir(), "--spec"}, env); r.Rc != 2 {
		t.Errorf("--spec missing value: rc=%d, want 2", r.Rc)
	}
	if r := runGuard("visual-capture", []string{t.TempDir(), "--out"}, env); r.Rc != 2 {
		t.Errorf("--out missing value: rc=%d, want 2", r.Rc)
	}
	if r := runGuard("visual-capture", []string{t.TempDir(), "--bogus"}, env); r.Rc != 2 {
		t.Errorf("unknown flag: rc=%d, want 2", r.Rc)
	}

	wtNoCfg := t.TempDir()
	if r := runGuard("visual-capture", []string{wtNoCfg}, env); r.Rc != 2 {
		t.Errorf("missing config: rc=%d, want 2", r.Rc)
	}

	// Duplicate ## visual verification heading refused exit 2.
	wtDup := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wtDup, ".flow", "project.md"), "## visual verification\n\n## visual verification\n")
	if r := runGuard("visual-capture", []string{wtDup}, env); r.Rc != 2 {
		t.Errorf("duplicate heading: rc=%d, want 2", r.Rc)
	}

	// A section missing `capture` or `screenshots` is refused before anything runs.
	wtIncomplete := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wtIncomplete, ".flow", "project.md"), "## visual verification\n\n| Setting | Value |\n|---|---|\n| `ui paths` | `web/**` |\n")
	if r := runGuard("visual-capture", []string{wtIncomplete}, env); r.Rc != 2 || !strings.Contains(r.Err, "must declare") {
		t.Errorf("incomplete section: rc=%d err=%q, want 2 naming must declare", r.Rc, r.Err)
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

// captureCfg is a `## visual verification` section with screenshots under
// shots (frames under mockups when the worktree has that directory) and
// capture as its command, plus extra.
func captureCfg(wt, capture, extra string) string {
	mockups := ""
	if _, err := os.Stat(filepath.Join(wt, "mockups")); err == nil {
		mockups = "| `mockups` | `mockups` |\n"
	}
	return "# test\n## visual verification\n\n| Setting | Value |\n|---|---|\n" +
		"| `screenshots` | `shots` |\n" + mockups + "\n" +
		"| Command | Runs |\n|---|---|\n| `capture` | `" + capture + "` |\n" + extra
}

func captureEnv(wt, timeout string) core.Env {
	return core.Env{Dir: wt, Getenv: func(k string) string {
		if k == "FLOW_VISUAL_CAPTURE_TIMEOUT" {
			return timeout
		}
		return os.Getenv(k)
	}}
}

// A child the capture leaves running must not hold the guard open: neither a
// backgrounded one nor one in its own session, which the group kill misses.
func TestVisualCaptureLeftoverChildDoesNotBlock(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	writeTestPNG(t, filepath.Join(wt, "seed.png"), 4, 4, color.RGBA{R: 1, A: 255})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"),
		captureCfg(wt, "mkdir -p shots && cp seed.png shots/ok.png && (sleep 8 &) && echo started", ""))
	start := time.Now()
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, "30s"))
	if r.Rc != 0 {
		t.Fatalf("backgrounded child: rc=%d out=%q err=%q, want 0", r.Rc, r.Stdout, r.Err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("backgrounded child: returned after %s, want at once", d)
	}

	wt2 := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wt2, ".flow", "project.md"),
		captureCfg(wt2, `perl -MPOSIX -e 'setsid(); exec qw(sleep 15)' & wait`, ""))
	start = time.Now()
	r = runGuard("visual-capture", []string{wt2}, captureEnv(wt2, "300ms"))
	if r.Rc != 1 || !strings.Contains(r.Err, "timed out") {
		t.Fatalf("setsid child: rc=%d err=%q, want 1 timed out", r.Rc, r.Err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("setsid child: returned after %s, want at the timeout", d)
	}
}

func TestVisualCaptureInvalidTimeoutRefused(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), captureCfg(wt, "touch ran", ""))
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, "10 minutes"))
	if r.Rc != 2 || !strings.Contains(r.Err, "FLOW_VISUAL_CAPTURE_TIMEOUT") {
		t.Fatalf("invalid timeout: rc=%d err=%q, want 2 naming FLOW_VISUAL_CAPTURE_TIMEOUT", r.Rc, r.Err)
	}
	if _, err := os.Stat(filepath.Join(wt, "ran")); err == nil {
		t.Fatal("capture ran despite the invalid timeout")
	}
}

// A failing prepare-workspace must stop the capture: its defaults name the
// dev workspace's own store.
func TestVisualCapturePrepareWorkspaceFailureRefused(t *testing.T) {
	t.Parallel()
	wt := t.TempDir() // no git: detached-like, so prepare-workspace runs and cannot name a change
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), captureCfg(wt, "touch ran", "\n"+
		"## workspace isolation\n\n| Resource | Variable | Default | In a workspace |\n|----------|----------|---------|----------------|\n"+
		"| `port` | `API_PORT` | `8080` | `+<offset>` |\n"+guardtest.ProjectCommands))
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, ""))
	if r.Rc != 2 || !strings.Contains(r.Err, "prepare-workspace failed") {
		t.Fatalf("failing prepare-workspace: rc=%d err=%q, want 2 naming prepare-workspace", r.Rc, r.Err)
	}
	if _, err := os.Stat(filepath.Join(wt, "ran")); err == nil {
		t.Fatal("capture ran with the default workspace")
	}
}

// --spec lists only that spec's snapshot directory; another spec's stale
// baselines are not this run's captures.
func TestVisualCaptureSpecFiltersScreenshots(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	writeTestPNG(t, filepath.Join(wt, "shots", "home.spec.ts-snapshots", "home.png"), 4, 4, color.RGBA{R: 1, A: 255})
	writeTestPNG(t, filepath.Join(wt, "shots", "other.spec.ts-snapshots", "old.png"), 4, 4, color.RGBA{G: 1, A: 255})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), captureCfg(wt, "echo <spec>", ""))
	r := runGuard("visual-capture", []string{wt, "--spec", "e2e/home.spec.ts"}, captureEnv(wt, ""))
	if r.Rc != 0 || !strings.Contains(r.Stdout, "home.png") {
		t.Fatalf("--spec: rc=%d out=%q err=%q, want 0 listing home.png", r.Rc, r.Stdout, r.Err)
	}
	if strings.Contains(r.Stdout, "old.png") {
		t.Fatalf("--spec listed another spec's screenshot:\n%s", r.Stdout)
	}
}

// Of frames sharing a stem the newest wins — designer-10 sorts before
// designer-9 — and a Playwright `-<project>` suffix still pairs; a capture
// with no frame is named UNPAIRED.
func TestVisualCapturePairsNewestFrameAndProjectSuffix(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	old := filepath.Join(wt, "mockups", "designer-9", "home.png")
	writeTestPNG(t, old, 4, 4, color.RGBA{R: 255, A: 255})
	writeTestPNG(t, filepath.Join(wt, "mockups", "designer-10", "home.png"), 4, 4, color.RGBA{G: 255, A: 255})
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	writeTestPNG(t, filepath.Join(wt, "shots", "home-chromium-darwin.png"), 4, 4, color.RGBA{B: 255, A: 255})
	writeTestPNG(t, filepath.Join(wt, "shots", "extra-chromium-darwin.png"), 4, 4, color.RGBA{B: 255, A: 255})
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), captureCfg(wt, "true", ""))
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, ""))
	if r.Rc != 0 || !strings.Contains(r.Stdout, "PAIR: home ") {
		t.Fatalf("project suffix: rc=%d out=%q err=%q, want PAIR: home", r.Rc, r.Stdout, r.Err)
	}
	if !strings.Contains(r.Stdout, "UNPAIRED: "+filepath.Join(wt, "shots", "extra-chromium-darwin.png")) {
		t.Errorf("no UNPAIRED line for extra:\n%s", r.Stdout)
	}
	f, err := os.Open(filepath.Join(wt, ".superpowers", "sdd", "visual-pairs", "home.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if r, g, _, _ := img.At(0, 0).RGBA(); g == 0 || r != 0 {
		t.Errorf("paired the older designer-9 frame, want designer-10's")
	}
}

func TestVisualCaptureRegressionWorktreeListFailure(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	wt := filepath.Join(base, "app")
	var g guardtest.FxGit
	g.CopyShape(wt, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	notARepo := filepath.Join(base, "reg")
	if err := os.MkdirAll(notARepo, 0o755); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"), "# test\n## visual verification\n\n| Setting | Value |\n|---|---|\n"+
		"| `screenshots` | `shots` |\n| `regression checkout` | `"+notARepo+"` |\n\n| Command | Runs |\n|---|---|\n| `capture` | `true` |\n")
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, ""))
	if r.Rc != 2 || !strings.Contains(r.Err, "cannot list the worktrees") {
		t.Fatalf("unlistable regression checkout: rc=%d err=%q, want 2 naming the listing failure", r.Rc, r.Err)
	}
}

// A child ignoring SIGTERM survives the group's SIGTERM; a timed-out capture
// must not leave it running.
func TestVisualCaptureTimeoutKillsSIGTERMIgnoringChild(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	guardtest.WriteFile(t, filepath.Join(wt, ".flow", "project.md"),
		captureCfg(wt, `(trap '' TERM; exec sleep 30) & echo $! > child.pid; wait`, ""))
	r := runGuard("visual-capture", []string{wt}, captureEnv(wt, "300ms"))
	if r.Rc != 1 || !strings.Contains(r.Err, "timed out") {
		t.Fatalf("rc=%d err=%q, want 1 timed out", r.Rc, r.Err)
	}
	raw, err := os.ReadFile(filepath.Join(wt, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	// An orphan is reaped by init after its kill lands; give it a bounded moment.
	for deadline := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d ignoring SIGTERM outlived the timed-out capture", pid)
		}
	}
}
