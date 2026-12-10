package visual

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// rfPage is a tiny design page: frame F1 with a light and a dark phone,
// frame L1 with a light phone only, and lazy frame Z1, which sets
// data-mig-filled before filling its panes (light and dark phone), as the
// design pages' _migLazy does; Q1, Q2 and Z2 fill through an observer queue. Every phone draws a band below its status
// line except B1's, which is blank.
const rfPage = `<!doctype html><html><body style="margin:0;background:#888">
<div id="F1" data-frame style="display:flex;gap:40px;padding:20px;width:820px">
<div style="width:390px;height:844px;border-radius:28px;background:#ffffff"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>
<div style="width:390px;height:844px;border-radius:28px;background:#000000"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>
</div>
<div id="L1" data-frame style="padding:20px;width:820px">
<div style="width:390px;height:844px;border-radius:28px;background:#ffffff"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>
</div>
<div id="Z1" data-frame data-mig style="display:flex;gap:40px;padding:20px;width:820px">
<div data-mig-pane></div>
<div data-mig-pane></div>
</div>
<div id="B1" data-frame style="padding:20px;width:820px">
<div style="width:390px;height:844px;border-radius:28px;background:#ffffff"></div>
</div>
<div id="Q1" data-frame data-mig style="height:20px"><div data-mig-pane></div></div>
<div id="Q2" data-frame data-mig style="height:20px"><div data-mig-pane></div></div>
<div id="Z2" data-frame data-mig style="padding:20px;width:820px"><div data-mig-pane></div></div>
<script>
// Q1, Q2 and Z2 fill as _migLazy does: observed frames join one FIFO queue,
// slow enough that Z2 behind Q1 and Q2 would outlast the renderer's wait.
const queue = [];
const pump = () => setTimeout(() => {
  const f = queue[0];
  f.firstElementChild.innerHTML = '<div style="width:390px;height:844px;border-radius:28px;background:#ffffff"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>';
  queue.shift();
  if (queue.length) pump();
}, 4500);
const io = new IntersectionObserver(es => es.forEach(e => {
  if (!e.isIntersecting || e.target.dataset.migFilled) return;
  e.target.dataset.migFilled = '1';
  if (queue.push(e.target) === 1) pump();
}), { rootMargin: '10000px 0px' });
['Q1', 'Q2', 'Z2'].forEach(id => io.observe(document.getElementById(id)));
document.getElementById('Z1').dataset.migFilled = '1';
setTimeout(() => {
  const ps = document.querySelectorAll('#Z1 [data-mig-pane]');
  ps[0].innerHTML = '<div style="width:390px;height:844px;border-radius:28px;background:#ffffff"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>';
  ps[1].innerHTML = '<div style="width:390px;height:844px;border-radius:28px;background:#000000"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>';
}, 1500);
</script>
</body></html>
`

// rfFixture is a design repo tagged `t1` carrying rfPage (plus a generator
// copy of it under _gen/, which must not count against uniqueness), and a
// project root, itself a git repo, whose `## visual verification` names
// that repo, docs/design/mockups and checkout as the regression checkout.
func rfFixture(t *testing.T, checkout string) (design, root string) {
	t.Helper()
	base := t.TempDir()
	design, root = filepath.Join(base, "design"), filepath.Join(base, "project")
	guardtest.Mkdir(t, design)
	guardtest.FixtureRepo(t, design, guardtest.RepoShape{})
	guardtest.WriteFile(t, filepath.Join(design, "Page.dc.html"), rfPage)
	guardtest.WriteFile(t, filepath.Join(design, "_gen", "Page.dc.html"), rfPage)
	guardtest.GitRun(t, design, "add", "-A")
	guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "page")
	guardtest.GitRun(t, design, "tag", "t1")
	guardtest.Mkdir(t, filepath.Join(root, ".flow"))
	guardtest.FixtureRepo(t, root, guardtest.RepoShape{})
	guardtest.WriteFile(t, filepath.Join(root, ".flow", "project.md"), "## visual verification\n\n| Setting | Value |\n|---------|-------|\n"+
		"| `regression checkout` | `"+checkout+"` |\n| `mockups` | `docs/design/mockups` |\n"+
		"| `design repo` | `"+design+" "+design+"` |\n")
	return design, root
}

func rfRun(t *testing.T, env core.Env, args ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	rc := core.Registry["render-frames"](args, env, &out, &out)
	return out.String(), rc
}

func rfCite(t *testing.T, root, body string) string {
	t.Helper()
	p := filepath.Join(root, "design.md")
	guardtest.WriteFile(t, p, body)
	return p
}

func TestRenderFramesCannotAnswer(t *testing.T) {
	t.Parallel()
	env := vvEnv("/")
	t.Run("no design repo row", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		f := rfCite(t, root, "x")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "`design repo`") {
			t.Errorf("rc=%d out=%q, want 2 naming `design repo`", rc, out)
		}
	})
	t.Run("clone missing", func(t *testing.T) {
		t.Parallel()
		design, root := rfFixture(t, "/nowhere")
		os.RemoveAll(design)
		f := rfCite(t, root, "docs/design/mockups/t1/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "missing or not a git checkout") {
			t.Errorf("rc=%d out=%q, want 2", rc, out)
		}
	})
	t.Run("tag names a committed sub-directory", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		guardtest.WriteFile(t, filepath.Join(root, "docs/design/mockups/t1/F1.png"), "png")
		guardtest.GitRun(t, root, "add", "-A")
		f := rfCite(t, root, "docs/design/mockups/t1/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "committed sub-directory") {
			t.Errorf("rc=%d out=%q, want 2 naming the committed sub-directory", rc, out)
		}
	})
	t.Run("committed sub-directory of a tag the design repo lacks stands", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		guardtest.WriteFile(t, filepath.Join(root, "docs/design/mockups/t9/F1.png"), "png")
		guardtest.GitRun(t, root, "add", "-A")
		f := rfCite(t, root, "docs/design/mockups/t9/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 0 {
			t.Errorf("rc=%d out=%q, want 0: the committed frames are the only source", rc, out)
		}
		f = rfCite(t, root, "docs/design/mockups/t9/F2.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "missing from it") {
			t.Errorf("rc=%d out=%q, want 2 naming the missing frame", rc, out)
		}
	})
	t.Run("tag unfetchable", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		f := rfCite(t, root, "docs/design/mockups/t9/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "cannot be fetched") {
			t.Errorf("rc=%d out=%q, want 2", rc, out)
		}
	})
	t.Run("frame map unreadable", func(t *testing.T) {
		t.Parallel()
		design, root := rfFixture(t, "/nowhere")
		guardtest.WriteFile(t, filepath.Join(design, "flows", "frame-map.json"), "{")
		guardtest.GitRun(t, design, "add", "-A")
		guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "bad map")
		guardtest.GitRun(t, design, "tag", "t6")
		f := rfCite(t, root, "docs/design/mockups/t6/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "cannot parse flows/frame-map.json") {
			t.Errorf("rc=%d out=%q, want 2 naming the frame map", rc, out)
		}
	})
	t.Run("node absent", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		f := rfCite(t, root, "docs/design/mockups/t1/F1.png")
		gitDir := filepath.Dir(must(exec.LookPath("git")))
		noNode := core.Env{Getenv: func(k string) string {
			if k == "PATH" {
				return gitDir
			}
			return os.Getenv(k)
		}, Dir: "/"}
		if _, ok := core.LookPath(noNode, "node"); ok {
			t.Skip("node sits beside git on PATH, so PATH cannot drop it")
		}
		if out, rc := rfRun(t, noNode, root, f); rc != 2 || !strings.Contains(out, "node is not on PATH") {
			t.Errorf("rc=%d out=%q, want 2", rc, out)
		}
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestRenderFramesFindings(t *testing.T) {
	t.Parallel()
	env := vvEnv("/")
	t.Run("an id not at its tag, from a sidecar, fetching the tag once", func(t *testing.T) {
		t.Parallel()
		design, root := rfFixture(t, "/nowhere")
		// The clone lacks t1; the declared remote (the fixture repo) has it.
		clone := filepath.Join(filepath.Dir(design), "clone")
		guardtest.GitRun(t, filepath.Dir(design), "clone", "-q", "--no-tags", design, clone)
		cfg := filepath.Join(root, ".flow", "project.md")
		body, _ := os.ReadFile(cfg)
		guardtest.WriteFile(t, cfg, strings.Replace(string(body), "`"+design+" ", "`"+clone+" ", 1))
		sidecar := filepath.Join(root, "x.spec.ts.mockups")
		guardtest.WriteFile(t, sidecar, "# comment\nframe scale=2 status=26 border=1 bare\na.png t1/NOPE\n")
		out, rc := rfRun(t, env, root, sidecar)
		if rc != 1 || !strings.Contains(out, "RENDER-FINDING: t1/NOPE — no frame `NOPE` at the tag") || !strings.Contains(out, "FRAMES-MISSING: 1") {
			t.Errorf("rc=%d out=%q, want 1 naming t1/NOPE", rc, out)
		}
		if exec.Command("git", "-C", clone, "rev-parse", "-q", "--verify", "refs/tags/t1").Run() != nil {
			t.Error("the tag was not fetched into the clone")
		}
	})
	t.Run("an id not unique at its tag", func(t *testing.T) {
		t.Parallel()
		design, root := rfFixture(t, "/nowhere")
		guardtest.WriteFile(t, filepath.Join(design, "Copy.dc.html"), rfPage)
		guardtest.GitRun(t, design, "add", "-A")
		guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "copy")
		guardtest.GitRun(t, design, "tag", "t2")
		f := rfCite(t, root, "see docs/design/mockups/t2/F1.png.")
		if out, rc := rfRun(t, env, root, f); rc != 1 || !strings.Contains(out, "is not unique at the tag (2 in Copy.dc.html, Page.dc.html)") {
			t.Errorf("rc=%d out=%q, want 1", rc, out)
		}
	})
	t.Run("a review page redrawing a canonical frame is not ambiguous", func(t *testing.T) {
		t.Parallel()
		design, root := rfFixture(t, "/nowhere")
		guardtest.WriteFile(t, filepath.Join(design, "X Changes.dc.html"), rfPage)
		guardtest.GitRun(t, design, "add", "-A")
		guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "review")
		guardtest.GitRun(t, design, "tag", "t3")
		f := rfCite(t, root, "see docs/design/mockups/t3/F1.png.")
		if out, _ := rfRun(t, env, root, f); strings.Contains(out, "not unique") {
			t.Errorf("out=%q, want the canonical page chosen", out)
		}
	})
	t.Run("already rendered references render nothing", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		rfWritePNG(t, filepath.Join(root, "docs/design/mockups/t1/F1.png"), true)
		f := rfCite(t, root, "docs/design/mockups/t1/F1.png and other/docs/design/mockups/t1/NOPE.png")
		if out, rc := rfRun(t, env, root, f); rc != 0 || out != "FRAMES-RENDERED: 0 rendered, 1 already present\n" {
			t.Errorf("rc=%d out=%q, want 0 with one present", rc, out)
		}
	})
}

// TestRenderFramesRenders runs the real renderer on stats/web's own
// @playwright/test: each phone of the fixture frame at 780×1688 (390×844 at
// DPR 2), the light one as <id>.png and the dark one as dk-<id>.png, a
// light-only frame with no dk-, and the directory ignoring itself.
func TestRenderFramesRenders(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	_, root := rfFixture(t, rfPlaywright(t))
	f := rfCite(t, root, "docs/design/mockups/t1/F1.png docs/design/mockups/t1/dk-F1.png docs/design/mockups/t1/L1.png")
	out, rc := rfRun(t, vvEnv("/"), root, f)
	if rc != 0 || out != "FRAMES-RENDERED: 3 rendered, 0 already present\n" {
		t.Fatalf("rc=%d out=%q, want 0 with three rendered", rc, out)
	}
	dir := filepath.Join(root, "docs/design/mockups/t1")
	for name, wantLight := range map[string]bool{"F1.png": true, "dk-F1.png": false, "L1.png": true} {
		fh, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(fh)
		fh.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b := img.Bounds(); b.Dx() != 780 || b.Dy() != 1688 {
			t.Errorf("%s is %dx%d, want 780x1688", name, b.Dx(), b.Dy())
		}
		r, _, _, _ := img.At(390, 844).RGBA()
		if light := r > 0x8000; light != wantLight {
			t.Errorf("%s centre red=%#x, want light=%v", name, r, wantLight)
		}
	}
	if core.IsFile(filepath.Join(dir, "dk-L1.png")) {
		t.Error("a light-only frame got a dk- render")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); string(b) != "*\n" {
		t.Errorf(".gitignore = %q, want \"*\\n\"", b)
	}
	if st, _ := core.Capture(exec.Command("git", "-C", root, "status", "--porcelain", "--", "docs")); st != "" {
		t.Errorf("rendered frames show in git status: %q", st)
	}
}

// rfPlaywright returns stats/web, skipping the test when node, @playwright/test
// or its Chromium does not resolve from it.
func rfPlaywright(t *testing.T) string {
	t.Helper()
	web, err := filepath.Abs("../../../web")
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("SKIPPED, not run: node is not on PATH, so the renderer cannot be exercised")
	}
	probe := "const p=require(require.resolve('@playwright/test',{paths:[process.argv[1]]}));if(!require('fs').existsSync(p.chromium.executablePath()))throw new Error('no chromium')"
	if b, err := exec.Command(node, "-e", probe, web).CombinedOutput(); err != nil {
		t.Skipf("SKIPPED, not run: @playwright/test or its Chromium does not resolve from %s (run `make -s web-dist` and `npx playwright install chromium` there): %s", web, strings.TrimSpace(string(b)))
	}
	return web
}

// TestRenderFramesWaitsForLazyPanes: a lazy frame whose panes fill after its
// data-mig-filled flag still renders both phones (KAN-1087).
func TestRenderFramesWaitsForLazyPanes(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	_, root := rfFixture(t, rfPlaywright(t))
	f := rfCite(t, root, "docs/design/mockups/t1/Z1.png docs/design/mockups/t1/dk-Z1.png")
	out, rc := rfRun(t, vvEnv("/"), root, f)
	if rc != 0 || out != "FRAMES-RENDERED: 2 rendered, 0 already present\n" {
		t.Fatalf("rc=%d out=%q, want 0 with two rendered", rc, out)
	}
}

// TestRenderFramesSkipsTheLazyQueue: a lazy frame far down a page renders
// without waiting for the frames queued ahead of it.
func TestRenderFramesSkipsTheLazyQueue(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	_, root := rfFixture(t, rfPlaywright(t))
	f := rfCite(t, root, "docs/design/mockups/t1/Z2.png")
	out, rc := rfRun(t, vvEnv("/"), root, f)
	if rc != 0 || out != "FRAMES-RENDERED: 1 rendered, 0 already present\n" {
		t.Fatalf("rc=%d out=%q, want 0 with one rendered", rc, out)
	}
}

// rfViewer is a tiny new-layout viewer (gymie-design's index.html): it reads
// ?flow=<slug>, loads flows/<slug>.json and styles.css, builds each frame's
// light and dark pane slots, and mounts a frame's panes when it is the URL
// hash or scrolls near the viewport. Mounting starts the paused sheet
// animation, so an early screenshot catches the sheet half open.
const rfViewer = `<!doctype html><html><head><link rel="stylesheet" href="styles.css"></head><body style="margin:0;background:#888"><div id="app"></div>
<script>
(async () => {
  const slug = new URLSearchParams(location.search).get('flow');
  const flow = await (await fetch('flows/' + slug + '.json')).json();
  const app = document.getElementById('app');
  const mount = f => {
    if (f.dataset.mounted) return;
    f.dataset.mounted = '1';
    f.querySelectorAll('[data-mig-pane]').forEach(s => { s.innerHTML = f._panes[Number(s.dataset.migPane)] || f._panes[0]; });
    f.querySelectorAll('[data-anim]').forEach(n => { n.style.animationPlayState = 'running'; });
  };
  const io = new IntersectionObserver(es => es.forEach(e => e.isIntersecting && mount(e.target)), { rootMargin: '1200px 0px' });
  for (const sec of flow.sections) for (const fr of sec.frames) {
    const el = document.createElement('section');
    el.id = fr.id;
    el.setAttribute('data-frame', '');
    el.style.cssText = 'display:flex;gap:40px;padding:20px;width:820px;margin-bottom:400px';
    el.innerHTML = '<div data-mig-pane="0"></div><div data-mig-pane="1"></div>';
    el._panes = fr.panes;
    app.appendChild(el);
    io.observe(el);
  }
  const t = location.hash && document.getElementById(decodeURIComponent(location.hash.slice(1)));
  if (t) mount(t);
})();
</script></body></html>
`

// rfSheetPane is a phone whose blue sheet slides up from below over 4s once
// mounted: fully open, the phone's bottom is blue.
func rfSheetPane(bg string) string {
	return `<div style="width:390px;height:844px;border-radius:28px;background:` + bg + `;position:relative;overflow:hidden"><div style="height:150px"></div><div data-anim style="position:absolute;left:0;right:0;bottom:0;height:500px;background:#4080c0;animation:rfSheet 4s linear both paused"></div></div>`
}

// rfNewLayout commits gymie-design's new layout to design and tags it t5:
// index.html, styles.css, flows/frame-map.json naming N1 and N2 in flow
// `main` and L1 in an invalid slug, and flows/main.json holding N1 alone
// (map/flow drift for N2). The tree keeps Page.dc.html, so F1 (not in the
// map) and L1 (invalid slug) are found in that page.
func rfNewLayout(t *testing.T, design string) {
	t.Helper()
	guardtest.WriteFile(t, filepath.Join(design, "index.html"), rfViewer)
	guardtest.WriteFile(t, filepath.Join(design, "styles.css"), "@keyframes rfSheet { from { transform: translateY(100%) } to { transform: none } }\n")
	guardtest.WriteFile(t, filepath.Join(design, "flows", "frame-map.json"), `{"frames":{"N1":{"flow":"main","title":"n1"},"N2":{"flow":"main","title":"n2"},"L1":{"flow":"../x","title":"l1"}}}`)
	flow, _ := json.Marshal(map[string]any{"slug": "main", "sections": []any{map[string]any{"id": "s", "frames": []any{
		map[string]any{"id": "N1", "title": "n1", "panes": []string{rfSheetPane("#ffffff"), rfSheetPane("#000000")}},
	}}}})
	guardtest.WriteFile(t, filepath.Join(design, "flows", "main.json"), string(flow))
	guardtest.GitRun(t, design, "add", "-A")
	guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "flows")
	guardtest.GitRun(t, design, "tag", "t5")
}

// TestRenderFramesNewLayout: in a tree with flows/frame-map.json, a mapped
// frame renders through index.html?flow=<slug> with its sheet settled open
// in both panes; an id missing from the map, or mapped to an invalid slug,
// still renders from its page; an id found nowhere, or mapped to a flow file
// that does not draw it and in no page, is a finding, never a stall.
func TestRenderFramesNewLayout(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	design, root := rfFixture(t, rfPlaywright(t))
	rfNewLayout(t, design)
	f := rfCite(t, root, "docs/design/mockups/t5/N1.png docs/design/mockups/t5/dk-N1.png docs/design/mockups/t5/F1.png docs/design/mockups/t5/L1.png docs/design/mockups/t5/NOPE.png docs/design/mockups/t5/N2.png")
	start := time.Now()
	out, rc := rfRun(t, vvEnv("/"), root, f)
	if rc != 1 || out != "RENDER-FINDING: t5/NOPE — no frame `NOPE` at the tag\nRENDER-FINDING: t5/N2 — no frame `N2` at the tag\nFRAMES-MISSING: 2 reference(s) not rendered\n" {
		t.Fatalf("rc=%d out=%q, want 1 naming t5/NOPE and t5/N2", rc, out)
	}
	if d := time.Since(start); d > 25*time.Second {
		t.Errorf("render took %v: an unresolvable frame stalled the renderer", d)
	}
	dir := filepath.Join(root, "docs/design/mockups/t5")
	for name, wantLight := range map[string]bool{"N1.png": true, "dk-N1.png": false, "F1.png": true, "L1.png": true} {
		fh, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(fh)
		fh.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b := img.Bounds(); b.Dx() != 780 || b.Dy() != 1688 {
			t.Errorf("%s is %dx%d, want 780x1688", name, b.Dx(), b.Dy())
		}
		if r, _, _, _ := img.At(390, 100).RGBA(); (r > 0x8000) != wantLight {
			t.Errorf("%s top red=%#x, want light=%v", name, r, wantLight)
		}
		if name == "N1.png" || name == "dk-N1.png" {
			// The sheet's top edge settles at css y 344 (px 688): just below
			// it is blue, just above it the phone.
			if r, g, b, _ := img.At(390, 700).RGBA(); r>>8 != 0x40 || g>>8 != 0x80 || b>>8 != 0xc0 {
				t.Errorf("%s below the sheet edge is %02x%02x%02x, want the sheet open (4080c0)", name, r>>8, g>>8, b>>8)
			}
			if r, _, _, _ := img.At(390, 670).RGBA(); (r > 0x8000) != wantLight {
				t.Errorf("%s above the sheet edge red=%#x, want the phone (light=%v): the sheet overshoots", name, r, wantLight)
			}
		}
	}
}

// rfWritePNG writes a 780x1688 white PNG at p, with a blue band below its
// status line when drawn.
func rfWritePNG(t *testing.T, p string, drawn bool) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 780, 1688))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	if drawn {
		draw.Draw(img, image.Rect(0, 300, 780, 700), &image.Uniform{color.RGBA{64, 128, 192, 255}}, image.Point{}, draw.Src)
	}
	guardtest.Mkdir(t, filepath.Dir(p))
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, p, b.String())
}

// TestRenderFramesBlank: a blank PNG already present is re-rendered, not
// counted present, and a frame that renders blank is a finding with no file
// left behind.
func TestRenderFramesBlank(t *testing.T) {
	t.Parallel()
	_, root := rfFixture(t, rfPlaywright(t))
	dir := filepath.Join(root, "docs/design/mockups/t1")
	rfWritePNG(t, filepath.Join(dir, "F1.png"), false)
	f := rfCite(t, root, "docs/design/mockups/t1/F1.png docs/design/mockups/t1/B1.png")
	out, rc := rfRun(t, vvEnv("/"), root, f)
	if rc != 1 || out != "RENDER-FINDING: t1/B1 — renders blank: its panes never painted\nFRAMES-MISSING: 1 reference(s) not rendered\n" {
		t.Fatalf("rc=%d out=%q, want 1 naming t1/B1 blank", rc, out)
	}
	if rfBlank(filepath.Join(dir, "F1.png")) {
		t.Error("the blank F1.png was not re-rendered")
	}
	if core.IsFile(filepath.Join(dir, "B1.png")) {
		t.Error("a blank render was left behind")
	}
}

// TestRfBlankFaintSkeleton: a light loading skeleton — a #F5F5F7 card on a
// white phone, #EEEEF1 bars inside it, the centre on the card — is a painted
// frame, not a blank one (kan-1165 TF26b), while a uniform phone still is.
func TestRfBlankFaintSkeleton(t *testing.T) {
	t.Parallel()
	img := image.NewRGBA(image.Rect(0, 0, 780, 1688))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(32, 228, 748, 856), &image.Uniform{color.RGBA{0xF5, 0xF5, 0xF7, 255}}, image.Point{}, draw.Src)
	for y := 260; y < 820; y += 76 {
		draw.Draw(img, image.Rect(64, y, 480, y+40), &image.Uniform{color.RGBA{0xEE, 0xEE, 0xF1, 255}}, image.Point{}, draw.Src)
	}
	p := filepath.Join(t.TempDir(), "S.png")
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, p, b.String())
	if rfBlank(p) {
		t.Error("a faint light skeleton was judged blank")
	}
	u := filepath.Join(t.TempDir(), "U.png")
	rfWritePNG(t, u, false)
	if !rfBlank(u) {
		t.Error("a uniform phone was not judged blank")
	}
}

func vvEnv(dir string) core.Env {
	return core.Env{Getenv: os.Getenv, LookupEnv: os.LookupEnv, Dir: dir}
}

// rfStickyViewer is gymie-design's viewer shape: a sticky toolbar over
// frames that skip layout off screen (content-visibility: auto with a 960px
// guess), each frame padded by a column of its own height, and the hash
// target scrolled to on the next animation frame. A frame with `cover`
// draws a sibling over the lower half of both its phones.
const rfStickyViewer = `<!doctype html><html><head><style>
[data-frame] { content-visibility: auto; contain-intrinsic-size: auto 960px; }
.v-nav { position: sticky; top: 0; z-index: 50; height: 120px; background: #ff0000; }
@keyframes rfDrift { from { transform: none } to { transform: translateY(100000px) } }
</style></head><body style="margin:0;background:#888"><div class="v-nav">GYMIE V2 &gt; flow</div><div id="app"></div>
<script>
(async () => {
  const slug = new URLSearchParams(location.search).get('flow');
  const flow = await (await fetch('flows/' + slug + '.json')).json();
  const app = document.getElementById('app');
  for (const sec of flow.sections) for (const fr of sec.frames) {
    const el = document.createElement('section');
    el.id = fr.id;
    el.setAttribute('data-frame', '');
    el.style.cssText = 'position:relative;display:flex;gap:40px;padding:20px;width:1200px;margin-bottom:60px';
    el.innerHTML = '<div data-mig-pane="0">' + fr.panes[0] + '</div><div data-mig-pane="1">' + fr.panes[1] + '</div><div style="width:10px;height:' + fr.h + 'px"></div>' +
      (fr.cover ? '<div style="position:absolute;left:20px;top:500px;width:820px;height:300px;background:#00ff00"></div>' : '');
    app.appendChild(el);
  }
  if (location.hash) {
    const t = document.getElementById(decodeURIComponent(location.hash.slice(1)));
    if (t) requestAnimationFrame(() => t.scrollIntoView({ block: 'start' }));
  }
})();
</script></body></html>
`

// rfBandPane is a phone of colour bg with a blue band below its status line;
// drift slides it down for as long as the page runs.
func rfBandPane(bg string, drift bool) string {
	anim := ""
	if drift {
		anim = ";animation:rfDrift 1000s linear infinite"
	}
	return `<div style="width:390px;height:844px;border-radius:28px;background:` + bg + anim + `"><div style="height:150px"></div><div style="height:200px;background:#4080c0"></div></div>`
}

// TestRenderFramesStickyViewer: in a viewer whose frames skip layout off
// screen and whose toolbar sticks to the top, frames of different heights
// rendered in one call each come out as their own phone alone, light
// and dark: never shifted, never under the toolbar. A phone something in
// the page covers, or one that moves during its capture, is a finding, its
// PNG deleted.
func TestRenderFramesStickyViewer(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	design, root := rfFixture(t, rfPlaywright(t))
	colours := map[string][2]string{}
	var frames []any
	fm := map[string]any{}
	cite := ""
	add := func(id string, f map[string]any, cited ...string) {
		f["id"] = id
		frames = append(frames, f)
		fm[id] = map[string]string{"flow": "main"}
		for _, c := range cited {
			cite += " docs/design/mockups/t6/" + c + ".png"
		}
	}
	for i, h := range []int{2600, 300, 1900, 120, 3400, 700} {
		id := "V" + string(rune('1'+i))
		c := [2]string{"#f" + string(rune('0'+i)) + "f0f0", "#1" + string(rune('0'+i)) + "1010"}
		colours[id] = c
		add(id, map[string]any{"h": h, "panes": []string{rfBandPane(c[0], false), rfBandPane(c[1], false)}}, id, "dk-"+id)
	}
	add("VC", map[string]any{"h": 900, "cover": true, "panes": []string{rfBandPane("#ffffff", false), rfBandPane("#000000", false)}}, "VC", "dk-VC")
	add("VM", map[string]any{"h": 900, "panes": []string{rfBandPane("#ffffff", true), rfBandPane("#000000", false)}}, "VM")
	flow, _ := json.Marshal(map[string]any{"slug": "main", "sections": []any{map[string]any{"id": "s", "frames": frames}}})
	mp, _ := json.Marshal(map[string]any{"frames": fm})
	guardtest.WriteFile(t, filepath.Join(design, "index.html"), rfStickyViewer)
	guardtest.WriteFile(t, filepath.Join(design, "flows", "frame-map.json"), string(mp))
	guardtest.WriteFile(t, filepath.Join(design, "flows", "main.json"), string(flow))
	guardtest.GitRun(t, design, "add", "-A")
	guardtest.GitRun(t, design, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "viewer")
	guardtest.GitRun(t, design, "tag", "t6")

	out, rc := rfRun(t, vvEnv("/"), root, rfCite(t, root, cite))
	if rc != 1 || strings.Count(out, "RENDER-FINDING") != 3 || !strings.HasSuffix(out, "FRAMES-MISSING: 3 reference(s) not rendered\n") ||
		!strings.Contains(out, "RENDER-FINDING: t6/VC — the shot is not its phone alone, so it was deleted: something other than the phone is on top") ||
		!strings.Contains(out, "RENDER-FINDING: t6/dk-VC — the shot is not its phone alone, so it was deleted: something other than the phone is on top") ||
		!strings.Contains(out, "RENDER-FINDING: t6/VM — the shot is not its phone alone, so it was deleted: the phone moved from") {
		t.Errorf("rc=%d out=%q, want 1 with three findings: t6/VC and t6/dk-VC covered, t6/VM moved", rc, out)
	}
	dir := filepath.Join(root, "docs/design/mockups/t6")
	for _, name := range []string{"VC.png", "dk-VC.png", "VM.png"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s left behind for a refused shot: %v", name, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(left) > 0 {
		t.Errorf("temporary shots left behind: %v", left)
	}
	for id, c := range colours {
		for k, name := range []string{id + ".png", "dk-" + id + ".png"} {
			fh, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				t.Error(err)
				continue
			}
			img, err := png.Decode(fh)
			fh.Close()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if b := img.Bounds(); b.Dx() != 780 || b.Dy() != 1688 {
				t.Errorf("%s is %dx%d, want 780x1688", name, b.Dx(), b.Dy())
				continue
			}
			want := rfHex(c[k])
			bad, first := 0, ""
			// Every 8th device row, from the very top (the toolbar's place)
			// down, skipping the band's anti-aliased edges and the corners.
			for y := 2; y < 1688-2; y += 8 {
				if (y > 296 && y < 304) || (y > 696 && y < 704) {
					continue
				}
				for x := 60; x < 780-60; x += 40 {
					r, g, b, _ := img.At(x, y).RGBA()
					px := color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
					band := y >= 300 && y < 700
					if (band && px != (color.RGBA{0x40, 0x80, 0xc0, 255})) || (!band && px != want) {
						if bad == 0 {
							first = fmt.Sprintf("(%d,%d)=%02x%02x%02x", x, y, px.R, px.G, px.B)
						}
						bad++
					}
				}
			}
			if bad > 0 {
				t.Errorf("%s: %d sampled pixels are not its own phone (%s with the band at css y 150–350), first %s: shifted or covered", name, bad, c[k], first)
			}
		}
	}
}

// rfHex parses #rrggbb (either case).
func rfHex(s string) color.RGBA {
	var v [3]uint8
	for i := range v {
		n, err := strconv.ParseUint(s[1+2*i:3+2*i], 16, 8)
		if err != nil {
			panic(s)
		}
		v[i] = uint8(n)
	}
	return color.RGBA{v[0], v[1], v[2], 255}
}

// rfAbsFixture is rfFixture whose `mockups` row is an absolute directory
// outside the project repo; asRepo makes that directory a git checkout.
func rfAbsFixture(t *testing.T, checkout string, asRepo bool) (root, abs string) {
	t.Helper()
	_, root = rfFixture(t, checkout)
	abs = filepath.Join(t.TempDir(), "gymie-design")
	guardtest.Mkdir(t, abs)
	if asRepo {
		guardtest.FixtureRepo(t, abs, guardtest.RepoShape{})
	}
	p := filepath.Join(root, ".flow", "project.md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, p, strings.Replace(string(b), "docs/design/mockups", abs, 1))
	return root, abs
}

func TestRenderFramesAbsoluteMockupsRoot(t *testing.T) {
	t.Parallel()
	env := vvEnv("/")
	for name, asRepo := range map[string]bool{"git checkout": true, "not a repo": false} {
		t.Run("present frame, "+name, func(t *testing.T) {
			t.Parallel()
			root, abs := rfAbsFixture(t, "/nowhere", asRepo)
			if !asRepo && exec.Command("git", "-C", abs, "rev-parse").Run() == nil {
				t.Skip("TMPDIR sits inside a git repository")
			}
			rfWritePNG(t, filepath.Join(abs, "t1", "F1.png"), true)
			f := rfCite(t, root, abs+"/t1/F1.png")
			out, rc := rfRun(t, env, root, f)
			if rc != 0 || out != "FRAMES-RENDERED: 0 rendered, 1 already present\n" {
				t.Errorf("rc=%d out=%q, want 0 with one already present", rc, out)
			}
		})
	}
	t.Run("missing resolved root proceeds", func(t *testing.T) {
		t.Parallel()
		root, abs := rfAbsFixture(t, "/nowhere", false)
		if err := os.RemoveAll(abs); err != nil {
			t.Fatal(err)
		}
		f := rfCite(t, root, abs+"/t9/F1.png")
		out, rc := rfRun(t, env, root, f)
		if rc != 2 || strings.Contains(out, "cannot tell whether") || !strings.Contains(out, "cannot be fetched") {
			t.Errorf("rc=%d out=%q, want to proceed past the committed check", rc, out)
		}
	})
	t.Run("relative root in a project that is not a repo proceeds", func(t *testing.T) {
		t.Parallel()
		_, root := rfFixture(t, "/nowhere")
		if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		if exec.Command("git", "-C", root, "rev-parse").Run() == nil {
			t.Skip("TMPDIR sits inside a git repository")
		}
		guardtest.WriteFile(t, filepath.Join(root, "docs/design/mockups/t1/F1.png"), "x")
		rfWritePNG(t, filepath.Join(root, "docs/design/mockups/t1/F1.png"), true)
		f := rfCite(t, root, "docs/design/mockups/t1/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 0 || out != "FRAMES-RENDERED: 0 rendered, 1 already present\n" {
			t.Errorf("rc=%d out=%q, want 0 with one already present", rc, out)
		}
	})
	t.Run("committed dir in an absolute checkout still refuses", func(t *testing.T) {
		t.Parallel()
		root, abs := rfAbsFixture(t, "/nowhere", true)
		guardtest.WriteFile(t, filepath.Join(abs, "t1", "F1.png"), "png")
		guardtest.GitRun(t, abs, "add", "-A")
		f := rfCite(t, root, abs+"/t1/F1.png")
		if out, rc := rfRun(t, env, root, f); rc != 2 || !strings.Contains(out, "committed sub-directory") {
			t.Errorf("rc=%d out=%q, want 2 naming the committed sub-directory", rc, out)
		}
	})
}

func TestRenderFramesAbsoluteRootStaysClean(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	root, abs := rfAbsFixture(t, rfPlaywright(t), true)
	f := rfCite(t, root, abs+"/t1/F1.png")
	if out, rc := rfRun(t, vvEnv("/"), root, f); rc != 0 || out != "FRAMES-RENDERED: 1 rendered, 0 already present\n" {
		t.Fatalf("rc=%d out=%q, want 0 with one rendered", rc, out)
	}
	if !core.IsFile(filepath.Join(abs, "t1", "F1.png")) {
		t.Error("frame not rendered at <abs root>/<tag>/")
	}
	if st, _ := core.Capture(exec.Command("git", "-C", abs, "status", "--porcelain")); st != "" {
		t.Errorf("design checkout not clean: %q", st)
	}
}
