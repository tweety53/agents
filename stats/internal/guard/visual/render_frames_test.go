package visual

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

const rfMockups = "docs/design/mockups"

// rfSettings lacks only the regression checkout.
const rfSettings = "visual_verification:\n  mockups: " + rfMockups + "\n  design_repo: {path: /design, remote: origin}\n"

// rfTar is `git archive --format=tar` of files.
func rfTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for name, body := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// rfPNG writes a phone shot to p: uniform white, or with a painted band.
func rfPNG(t *testing.T, p string, drawn bool) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 78, 168))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	if drawn {
		draw.Draw(img, image.Rect(0, 30, 78, 70), &image.Uniform{color.RGBA{64, 128, 192, 255}}, image.Point{}, draw.Src)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, p, b.String())
}

// rfJob is one renderer job as the guard hands it to node.
type rfJob struct {
	Page, ID string
	Viewer   bool
	Want     []int
}

// rfWorld is a project whose `design repo` clone /design holds tag t1 with
// tree, and the renderer node answers by render: it gets the jobs and the
// output directory and returns node's result.
type rfWorld struct {
	root string
	fx   *guardtest.FakeExec
	env  core.Env
	jobs []rfJob
}

func rfSetup(t *testing.T, tree map[string]string, render func(jobs []rfJob, out string) core.Result) *rfWorld {
	t.Helper()
	w := &rfWorld{root: t.TempDir(), fx: &guardtest.FakeExec{Answers: map[string]core.Result{
		"git -C /design rev-parse --git-dir":                       ok(".git\n"),
		"git -C /design rev-parse -q --verify refs/tags/t1":        ok("abc\n"),
		"git -C /design archive --format=tar refs/tags/t1":         ok(string(rfTar(t, tree))),
		"git -C /design fetch -q origin refs/tags/t9:refs/tags/t9": fail(128, "fatal: couldn't find remote ref refs/tags/t9\n"),
	}}}
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "project.yaml"), rfSettings+"  regression_checkout: /co\n")
	bin := fakeBin(t, "node")
	w.env = fakeEnv("/", w.fx, "PATH="+bin)
	w.env.Exec = func(c core.Call) core.Result {
		if c.Name != bin+"/node" {
			return w.fx.Run(c)
		}
		// node -e <program> <checkout> <tree> <out> <jobs>
		if len(c.Args) != 6 || c.Args[0] != "-e" || c.Args[1] != rfProgram || c.Args[2] != "/co" {
			t.Fatalf("node args %q", c.Args[2:])
		}
		if err := json.Unmarshal([]byte(c.Args[5]), &w.jobs); err != nil {
			t.Fatal(err)
		}
		return render(w.jobs, c.Args[4])
	}
	return w
}

// run cites body from design.md and runs the guard.
func (w *rfWorld) run(t *testing.T, body string) (int, string) {
	t.Helper()
	f := filepath.Join(w.root, "design.md")
	guardtest.WriteFile(t, f, body)
	rc, out, errOut := runRender([]string{w.root, f}, w.env)
	return rc, out + errOut
}

// rfPaint is a renderer that paints every wanted phone and reports phones.
func rfPaint(t *testing.T, phones int) func([]rfJob, string) core.Result {
	return func(jobs []rfJob, out string) core.Result {
		var s strings.Builder
		for _, j := range jobs {
			for _, k := range j.Want {
				name := j.ID
				if k == 1 {
					name = "dk-" + j.ID
				}
				if k < phones {
					rfPNG(t, filepath.Join(out, name+".png"), true)
				}
			}
			s.WriteString("PHONES " + j.ID + " " + string(rune('0'+phones)) + "\n")
		}
		return ok(s.String())
	}
}

var rfPage = map[string]string{"Page.dc.html": `<div id="F1" data-frame></div><div id="F2" data-frame></div>`}

func TestRenderFramesRenders(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 2))
	// A relative `design_repo.path` is resolved against the project root.
	clone, err := filepath.Rel(w.root, "/design")
	if err != nil {
		t.Fatal(err)
	}
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "project.yaml"),
		strings.Replace(rfSettings, "path: /design", "path: "+clone, 1)+"  regression_checkout: /co\n")
	rc, out := w.run(t, rfMockups+"/t1/F1.png and "+rfMockups+"/t1/dk-F1.png")
	if rc != 0 || out != "FRAMES-RENDERED: 2 rendered, 0 already present\n" {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	if len(w.jobs) != 1 || w.jobs[0].Page != "Page.dc.html" || w.jobs[0].Viewer || len(w.jobs[0].Want) != 2 {
		t.Errorf("jobs %+v, want one Page.dc.html job wanting both phones", w.jobs)
	}
	dir := filepath.Join(w.root, rfMockups, "t1")
	if guardtest.ReadString(filepath.Join(dir, ".gitignore")) != "*\n" {
		t.Error("the tag directory has no `*` .gitignore")
	}
	// A second run, the mockups root now present outside any repository,
	// finds both present and renders nothing.
	w.fx.Answers["git -C "+filepath.Join(w.root, rfMockups)+" rev-parse --show-toplevel"] = fail(128, "fatal: not a git repository (or any of the parent directories): .git\n")
	w.jobs = nil
	if rc, out := w.run(t, rfMockups+"/t1/F1.png "+rfMockups+"/t1/dk-F1.png"); rc != 0 || out != "FRAMES-RENDERED: 0 rendered, 2 already present\n" || w.jobs != nil {
		t.Fatalf("rerun: rc=%d out=%q jobs=%v", rc, out, w.jobs)
	}
}

func TestRenderFramesReadsSidecarFrames(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	f := filepath.Join(w.root, "home.mockups")
	guardtest.WriteFile(t, f, "# comment\nframe file\nhome.spec t1/F2\n")
	if rc, out, _ := runRender([]string{w.root, f}, w.env); rc != 0 || !strings.Contains(out, "1 rendered") || w.jobs[0].ID != "F2" {
		t.Fatalf("rc=%d out=%q jobs=%+v", rc, out, w.jobs)
	}
}

func TestRenderFramesViewerFrame(t *testing.T) {
	t.Parallel()
	tree := map[string]string{
		"index.html":           "<html></html>",
		"flows/frame-map.json": `{"frames":{"V1":{"flow":"onboard"},"V2":{"flow":"bad slug"}}}`,
		"flows/onboard.json":   `{"sections":[{"frames":[{"id":"V1"}]}]}`,
		"Page.dc.html":         `<div id="V2" data-frame></div>`,
	}
	w := rfSetup(t, tree, rfPaint(t, 1))
	if rc, out := w.run(t, rfMockups+"/t1/V1.png "+rfMockups+"/t1/V2.png"); rc != 0 {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	if len(w.jobs) != 2 || w.jobs[0].Page != "index.html?flow=onboard" || !w.jobs[0].Viewer || w.jobs[1].Page != "Page.dc.html" {
		t.Errorf("jobs %+v: want V1 through the viewer, V2 (invalid slug) from its page", w.jobs)
	}
}

func TestRenderFramesFindings(t *testing.T) {
	t.Parallel()
	tree := map[string]string{
		"A.dc.html":         `<div id="F1" data-frame></div><div id="D" data-frame></div><div id="R" data-frame></div>`,
		"B.dc.html":         `<div id="D" data-frame></div>`,
		"A Changes.dc.html": `<div id="R" data-frame></div>`,
		"_gen/A.dc.html":    `<div id="F1" data-frame></div>`,
		"Blank.dc.html":     `<div id="BL" data-frame></div>`,
	}
	w := rfSetup(t, tree, func(jobs []rfJob, out string) core.Result {
		var s strings.Builder
		for _, j := range jobs {
			switch j.ID {
			case "BL":
				rfPNG(t, filepath.Join(out, "BL.png"), false)
			case "R":
				s.WriteString("BADCROP R the phone moved\n")
			default:
				rfPNG(t, filepath.Join(out, j.ID+".png"), true)
			}
			s.WriteString("PHONES " + j.ID + " 1\n")
		}
		return ok(s.String())
	})
	c := func(id string) string { return rfMockups + "/t1/" + id + ".png " }
	rc, out := w.run(t, c("F1")+c("dk-F1")+c("NO")+c("D")+c("R")+c("BL"))
	want := "RENDER-FINDING: t1/NO — no frame `NO` at the tag\n" +
		"RENDER-FINDING: t1/D — frame `D` is not unique at the tag (2 in A.dc.html, B.dc.html)\n" +
		"RENDER-FINDING: t1/dk-F1 — frame `F1` draws 1 phone(s), none at position 2\n" +
		"RENDER-FINDING: t1/R — the shot is not its phone alone, so it was deleted: the phone moved\n" +
		"RENDER-FINDING: t1/BL — renders blank: its panes never painted\n" +
		"FRAMES-MISSING: 5 reference(s) not rendered\n"
	if rc != 1 || out != want {
		t.Fatalf("rc=%d out=\n%s\nwant\n%s", rc, out, want)
	}
	if core.IsFile(filepath.Join(w.root, rfMockups, "t1", "BL.png")) {
		t.Error("a blank render was left behind")
	}
}

func TestRenderFramesCannotAnswer(t *testing.T) {
	t.Parallel()
	cite := rfMockups + "/t1/F1.png"
	type cannotAnswer struct {
		name string
		edit func(t *testing.T, w *rfWorld)
		body string
		want string
	}
	cases := []cannotAnswer{
		{"no design repo row", func(t *testing.T, w *rfWorld) {
			guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "project.yaml"), "glossary: g.md\n")
		}, cite, "`visual_verification.design_repo`"},
		{"clone missing", func(t *testing.T, w *rfWorld) {
			delete(w.fx.Answers, "git -C /design rev-parse --git-dir")
		}, cite, "missing or not a git checkout"},
		{"tag unfetchable", nil, rfMockups + "/t9/F1.png", "cannot be fetched from origin: fatal: couldn't find remote ref"},
		{"tag not exportable", func(t *testing.T, w *rfWorld) {
			w.fx.Answers["git -C /design archive --format=tar refs/tags/t1"] = fail(128, "fatal: bad tree")
		}, cite, "cannot export tag `t1` from /design: exit status 128: fatal: bad tree"},
		{"frame map unreadable", func(t *testing.T, w *rfWorld) {
			w.fx.Answers["git -C /design archive --format=tar refs/tags/t1"] = ok(string(rfTar(t, map[string]string{"flows/frame-map.json": "{"})))
		}, cite, "cannot parse flows/frame-map.json"},
		{"not a tag name", nil, rfMockups + "/a..b/F1.png", "is not a tag name"},
		{"node absent", func(t *testing.T, w *rfWorld) { w.env.Getenv = func(string) string { return "" } }, cite, "node is not on PATH"},
		{"playwright unresolved", func(t *testing.T, w *rfWorld) {
			exec := w.env.Exec
			w.env.Exec = func(c core.Call) core.Result {
				if strings.HasSuffix(c.Name, "/node") {
					return fail(3, "Cannot find module '@playwright/test'")
				}
				return exec(c)
			}
		}, cite, "@playwright/test does not resolve from the regression checkout /co"},
		{"renderer failed", func(t *testing.T, w *rfWorld) {
			exec := w.env.Exec
			w.env.Exec = func(c core.Call) core.Result {
				if strings.HasSuffix(c.Name, "/node") {
					return fail(1, "boom")
				}
				return exec(c)
			}
		}, cite, "the renderer exited 1: boom"},
	}
	for _, b := range brokenSettings {
		cases = append(cases, cannotAnswer{b.name + " settings", func(t *testing.T, w *rfWorld) { breakSettings(t, w.root, b.file, b.body) }, cite, b.want})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := rfSetup(t, rfPage, rfPaint(t, 1))
			if tc.edit != nil {
				tc.edit(t, w)
			}
			if rc, out := w.run(t, tc.body); rc != 2 || !strings.Contains(out, tc.want) {
				t.Errorf("rc=%d out=%q, want 2 with %q", rc, out, tc.want)
			}
		})
	}
	if rc, _, errOut := runRender([]string{"/"}, fakeEnv("/", &guardtest.FakeExec{})); rc != 2 || !strings.Contains(errOut, "usage") {
		t.Errorf("one argument: rc=%d stderr=%q, want 2 usage", rc, errOut)
	}
}

// A committed tag directory is the frames' source when the design repo lacks
// the tag, and refused when it holds it.
func TestRenderFramesCommittedTagDirectory(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	mroot := filepath.Join(w.root, rfMockups)
	guardtest.WriteFile(t, filepath.Join(mroot, "t9", "F1.png"), "png")
	w.fx.Answers["git -C "+mroot+" rev-parse --show-toplevel"] = ok(w.root + "\n")
	w.fx.Answers["git -C "+mroot+" ls-files -- t9"] = ok("t9/F1.png\n")
	w.fx.Answers["git -C "+mroot+" ls-files -- t1"] = ok("t1/F1.png\n")
	if rc, out := w.run(t, rfMockups+"/t9/F1.png"); rc != 0 || out != "FRAMES-RENDERED: 0 rendered, 1 already present\n" {
		t.Errorf("committed frame: rc=%d out=%q, want it present", rc, out)
	}
	if rc, out := w.run(t, rfMockups+"/t9/F2.png"); rc != 2 || !strings.Contains(out, "missing from it") {
		t.Errorf("missing committed frame: rc=%d out=%q, want 2", rc, out)
	}
	if rc, out := w.run(t, rfMockups+"/t1/F1.png"); rc != 2 || !strings.Contains(out, "names a committed sub-directory") {
		t.Errorf("tag over a committed directory: rc=%d out=%q, want 2", rc, out)
	}
	delete(w.fx.Answers, "git -C "+mroot+" ls-files -- t1")
	if rc, out := w.run(t, rfMockups+"/t1/F1.png"); rc != 2 || !strings.Contains(out, "cannot tell whether") {
		t.Errorf("ls-files failing: rc=%d out=%q, want 2", rc, out)
	}
}

// TestRfBlank: a uniform phone is blank, a painted one or a faint light
// skeleton (#F5F5F7 card, #EEEEF1 bars on white) is not, and an unreadable
// file counts as blank.
func TestRfBlank(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rfPNG(t, filepath.Join(dir, "U.png"), false)
	rfPNG(t, filepath.Join(dir, "P.png"), true)
	img := image.NewRGBA(image.Rect(0, 0, 780, 1688))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(32, 228, 748, 856), &image.Uniform{color.RGBA{0xF5, 0xF5, 0xF7, 255}}, image.Point{}, draw.Src)
	for y := 260; y < 820; y += 76 {
		draw.Draw(img, image.Rect(64, y, 480, y+40), &image.Uniform{color.RGBA{0xEE, 0xEE, 0xF1, 255}}, image.Point{}, draw.Src)
	}
	f, err := os.Create(filepath.Join(dir, "S.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	guardtest.WriteFile(t, filepath.Join(dir, "X.png"), "not a png")
	for name, want := range map[string]bool{"U.png": true, "P.png": false, "S.png": false, "X.png": true, "none.png": true} {
		if got := rfBlank(filepath.Join(dir, name)); got != want {
			t.Errorf("rfBlank(%s) = %v, want %v", name, got, want)
		}
	}
}

func (w *rfWorld) branch(name string) {
	w.fx.Answers["git -C "+w.root+" symbolic-ref --quiet --short HEAD"] = ok("flow/" + name + "\n")
}

func (w *rfWorld) create(t *testing.T) (int, string, string) {
	t.Helper()
	return runGuard("prepare-workspace", []string{"--create", w.root}, w.env)
}

func TestPrepareWorkspaceCreateRendersChangeFrames(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "c", "tasks.md"), "- [ ] 1. x "+rfMockups+"/t1/F1.png\n")
	rc, out, errOut := w.create(t)
	if rc != 0 || out != "" || !strings.Contains(errOut, "1 rendered") || len(w.jobs) != 1 {
		t.Fatalf("rc=%d out=%q err=%q jobs=%v", rc, out, errOut, w.jobs)
	}
	w.fx.Answers["git -C "+filepath.Join(w.root, rfMockups)+" rev-parse --show-toplevel"] = fail(128, "fatal: not a git repository\n")
	w.jobs = nil
	rc, _, errOut = w.create(t)
	if rc != 0 || w.jobs != nil || !strings.Contains(errOut, "0 rendered, 1 already present") {
		t.Fatalf("rerun rc=%d err=%q jobs=%v", rc, errOut, w.jobs)
	}
}

func TestPrepareWorkspaceCreateFailsWhenRenderFails(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "c", "tasks.md"), rfMockups+"/t9/F1.png\n")
	if rc, _, _ := w.create(t); rc == 0 {
		t.Fatal("render failure must fail prepare-workspace --create")
	}
}

func TestPrepareWorkspaceCreateWithoutPlanFilesSucceeds(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	if rc, _, errOut := w.create(t); rc != 0 || w.jobs != nil {
		t.Fatalf("rc=%d err=%q jobs=%v", rc, errOut, w.jobs)
	}
}

func TestPrepareWorkspaceCreateSkipsWithoutDesignRows(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "project.yaml"), "glossary: g.md\n")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "c", "tasks.md"), rfMockups+"/t9/F1.png\n")
	if rc, _, errOut := w.create(t); rc != 0 || w.jobs != nil {
		t.Fatalf("rc=%d err=%q jobs=%v", rc, errOut, w.jobs)
	}
}

func TestPrepareWorkspaceCreateSkipsWithoutRegressionCheckout(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "project.yaml"), rfSettings)
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "c", "tasks.md"), rfMockups+"/t9/F1.png\n")
	if rc, _, errOut := w.create(t); rc != 0 || w.jobs != nil {
		t.Fatalf("rc=%d err=%q jobs=%v", rc, errOut, w.jobs)
	}
}

func TestPrepareWorkspaceCreateScopesToCurrentChange(t *testing.T) {
	t.Parallel()
	w := rfSetup(t, rfPage, rfPaint(t, 1))
	w.branch("c")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "c", "tasks.md"), rfMockups+"/t1/F1.png\n")
	guardtest.WriteFile(t, filepath.Join(w.root, ".flow", "changes", "other", "tasks.md"), rfMockups+"/t9/F1.png\n")
	if rc, _, errOut := w.create(t); rc != 0 || len(w.jobs) != 1 {
		t.Fatalf("rc=%d err=%q jobs=%v", rc, errOut, w.jobs)
	}
}

// runRender runs renderFrames in process.
func runRender(args []string, env core.Env) (rc int, stdout, stderr string) {
	var o, e bytes.Buffer
	rc = renderFrames(args, env, &o, &e)
	return rc, o.String(), e.String()
}
