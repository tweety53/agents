package visual

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// renderFrames (run by `prepare-workspace --create`) — render the design repository's tagged frames a
// plan or a sidecar cites into the project's `mockups` root, so every frame
// guard resolves them like any committed frame (kan-1096, Q13, Q15, Q21).
//
// Arguments: <project root> <file>...
//
// <project root> is the directory `.flow/project.md` lives in; each <file> a
// plan artifact (design.md, tasks.md) or a `<spec>.mockups` sidecar.
//
// A FRAME REFERENCE is `<tag>/<frame id>`, written two ways:
//   - in any file, a citation `<mockups root>/<tag>/<frame id>.png`, not
//     preceded by a letter, digit, `_`, `.`, `/` or `-` — the form a plan
//     cites a frame by (skills/flow/plan.md, **3. Artifacts and plan**);
//   - in a `.mockups` sidecar, a pair line's frame field `<tag>/<frame id>`.
// A <frame id> `dk-<id>` names the second (dark) phone of frame <id>.
//
// Each reference not yet rendered — its PNG absent or blank (below the top
// eighth, under 0.5% of pixels off the centre colour: a lazy pane caught
// before it painted) — is rendered into
// `<mockups root>/<tag>/` — the mockups root resolved like every path cell
// (an absolute `mockups` row as-is, a relative one under <project root>), the
// exact path citations and consumers use, even when the root is a design
// repo checkout outside the project. The guard creates only that one
// sub-directory, with a `.gitignore` of `*`, so nothing it writes is ever
// committed or shown by `git status` of the checkout holding the root, and no
// tracked file is modified. A <tag>
// equal to a committed sub-directory of the mockups root is refused (exit
// 2): its frames would be the committed ones, not the tag's.
//
// Per tag: the tag must resolve in the `design repo` clone; a missing tag is
// fetched from the declared remote once (`git fetch <remote>
// refs/tags/<tag>:refs/tags/<tag>`). The tree is exported with `git archive`
// into a temp directory, so the clone, its work tree and any server on it
// are never touched. The frame is found by its id alone, two ways:
//   - a tree with `flows/frame-map.json` and `index.html` keeps flow frames
//     as data: an id whose `frames[<id>].flow` names a `flows/<slug>.json`
//     that draws it renders through
//     the viewer, `index.html?flow=<slug>#<id>`, its panes the frame's
//     `[data-mig-pane="0"]` (light) and `"1"` (dark);
//   - any other id (the map lacks it, its slug is invalid, its flow file
//     does not draw it, or the tree has no viewer), and every id in a tree
//     without the map, is
//     exactly one `id="<id>" data-frame` across the tree's top-level
//     `*.html` pages (the Design System pages stay `.dc.html`; `_gen/` and
//     other sub-directories hold generator sources that repeat ids). A
//     review page (`<name> Changes.dc.html`) redraws canonical frames: an
//     id found in exactly one other page renders from that page, never
//     refused.
// The renderer runs `node` with the program below on the `regression
// checkout`'s own `@playwright/test`: one page at DPR 2, requests to
// http://design.local/ fulfilled by URL path, query and hash ignored, from
// the exported tree (no server process), the frame scrolled into view,
// reported as intersecting — no other [data-frame] ever is, so the page's
// lazy-fill queue holds this frame's panes alone, whatever was scrolled
// past — and its lazy panes filled — the data-mig-filled flag set and every
// [data-mig-pane] holding an element, since the page sets the flag when it
// queues the panes and fills them later (KAN-1087). Each of the frame's
// phones — outermost elements 390 css px wide with 28 px corners, in
// document order — is screenshotted at an integer-aligned 390×844 box with
// animations disabled, which runs every finite animation (a sheet sliding
// in) to its end, so the shot is the settled state:
// the first as `<id>.png`, the second as `dk-<id>.png`; a one-phone
// (light-only) frame gets no `dk-`. While rendering, every frame lays out in
// full (content-visibility off, a precaution no test proves today: Chromium
// settles such layout before the measure), every fixed or sticky
// element outside the frames (a viewer's toolbar) is made transparent, and
// two animation frames pass before each measure, so a scroll the page
// queued (a viewer scrolling to its hash target) lands first. A render that comes out
// blank, whose phone's box after the capture differs from the clip, or
// whose clip shows anything on top of the phone, is deleted and reported as
// a finding, never left as the frame. The cover check asks the page which
// element is hit at each point, so it cannot see an overlay with
// pointer-events: none, and reads a phone whose own root has
// pointer-events: none as covered. A shot is written under a temporary name
// and renamed into place only once checked; only the phones still pending
// are shot, so a present sibling is never overwritten.
//
// Prints one `RENDER-FINDING: <tag>/<id> — <why>` line per reference that
// cannot be rendered, then ONE verdict line:
//   FRAMES-RENDERED: <n> rendered, <m> already present
//   FRAMES-MISSING:  <k> reference(s) not rendered
//
// Exit 0 every reference rendered or present; 1 a reference whose id is not
// at its tag (absent or not unique), whose phone is not found, or that
// renders blank, moved or covered; 2 cannot
// answer: a usage error, an unreadable <file>, no `design repo`, `mockups`
// or `regression checkout` row, the clone missing, a tag unfetchable or
// unexportable, a tag's `flows/frame-map.json` unreadable, a tag naming a committed sub-directory, `node` or
// `@playwright/test` unresolvable, or the renderer failing.
//
// Nothing read from the files is run through a shell: the tag and id pass
// a strict pattern, and git and node take them as arguments.

func init() {
	gitops.AfterCreate = renderChangeFrames
}

// renderChangeFrames is the render step of `prepare-workspace --create`: when
// the project declares `design repo` and `mockups`, it renders the frames the
// worktree's change plan and tasks cite, the change named by its branch. No
// `design repo`, `mockups` or `regression checkout` row, no change name, or no plan or tasks
// file (/flow-interactive has none), is a no-op. Output goes to stderr so
// stdout stays the exported KEY=value lines.
var rfExecutorSuffix = regexp.MustCompile(`-[rt][0-9]+$`)

func renderChangeFrames(env core.Env, worktree string, stderr io.Writer) int {
	root := gitops.WorkspaceAbs(env, worktree)
	cfg, _ := os.ReadFile(filepath.Join(root, ".flow", "project.md"))
	cells := core.Cells(string(cfg))
	for _, k := range []string{"design repo", "mockups", "regression checkout"} {
		if strings.TrimSpace(cells[k]) == "" {
			return 0
		}
	}
	branch, _ := core.Trimmed(core.Git(env, 0)("-C", worktree, "symbolic-ref", "--quiet", "--short", "HEAD"))
	name, ok := gitops.ChangeName(branch)
	if !ok {
		return 0
	}
	names := []string{name, rfExecutorSuffix.ReplaceAllString(name, "")}
	files := []string{worktree}
	for _, n := range names {
		for _, dir := range []string{"changes", "sdd"} {
			for _, f := range []string{"plan.md", "tasks.md"} {
				if p := filepath.Join(root, ".flow", dir, n, f); core.IsFile(p) {
					files = append(files, p)
				}
			}
		}
		if len(files) > 1 {
			break
		}
	}
	if len(files) == 1 {
		return 0
	}
	return renderFrames(files, env, stderr, stderr)
}

var (
	rfSidecarFrame = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9_-]+)$`)
	rfDark         = "dk-"
	rfSlug         = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// rfRef is one `<tag>/<frame id>` reference.
type rfRef struct{ tag, id string }

func renderFrames(args []string, env core.Env, stdout, stderr io.Writer) int {
	refuse := func(id, format string, a ...any) int {
		core.Reason(env, id)
		fmt.Fprintf(stderr, "render-frames: "+format+"\n", a...)
		return 2
	}
	if len(args) < 2 {
		return refuse("usage", "usage: render-frames <project root> <file>...")
	}
	root := gitops.WorkspaceAbs(env, args[0])
	cfg, _ := os.ReadFile(filepath.Join(root, ".flow", "project.md"))
	cells := core.Cells(string(cfg))
	clone, remote, ok := designRepoRow(root, cells)
	if !ok {
		return refuse("design-repo-row-missing", "%s/.flow/project.md declares no `design repo` row of `<clone> <remote>` under `## visual verification`", args[0])
	}
	mockups := strings.TrimSuffix(strings.Trim(cells["mockups"], "`"), "/")
	if mockups == "" {
		return refuse("mockups-row-missing", "%s/.flow/project.md declares no `mockups` row — there is no root to render into", args[0])
	}
	checkout := cellPath(root, cells["regression checkout"])
	if checkout == "" {
		return refuse("regression-checkout-row-missing", "%s/.flow/project.md declares no `regression checkout` row — there is no Playwright to render with", args[0])
	}
	if vvRun(env, vvGitClean(env, "-C", clone, "rev-parse", "--git-dir")).Code != 0 {
		return refuse("design-repo-clone-missing", "the `design repo` clone %s is missing or not a git checkout", clone)
	}

	mroot := cellPath(root, mockups)
	cite := regexp.MustCompile(`(^|[^A-Za-z0-9_./-])` + regexp.QuoteMeta(mockups) + `/([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9_-]+)\.png`)
	byTag := map[string][]string{}
	seen := map[rfRef]bool{}
	add := func(tag, id string) {
		if r := (rfRef{tag, id}); !seen[r] {
			seen[r] = true
			byTag[tag] = append(byTag[tag], id)
		}
	}
	for _, file := range args[1:] {
		data, err := os.ReadFile(gitops.WorkspaceAbs(env, file))
		if err != nil {
			return refuse("cannot-read", "cannot read %s: %v", file, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			for _, m := range cite.FindAllStringSubmatch(line, -1) {
				add(m[2], m[3])
			}
			if f := strings.Fields(line); strings.HasSuffix(file, ".mockups") && len(f) >= 2 && !strings.HasPrefix(f[0], "#") && f[0] != "frame" {
				if m := rfSidecarFrame.FindStringSubmatch(f[1]); m != nil {
					add(m[1], m[2])
				}
			}
		}
	}

	tags := make([]string, 0, len(byTag))
	for t := range byTag {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	rendered, present := 0, 0
	var findings []string
	for _, tag := range tags {
		if tag == "." || tag == ".." || strings.Contains(tag, "..") {
			return refuse("not-a-tag-name", "`%s` is not a tag name", tag)
		}
		rel := filepath.Join(mroot, tag)
		tracked, ok := rfTracked(env, mroot, tag)
		if !ok {
			return refuse("commit-state-unknown", "cannot tell whether %s is committed in %s", rel, args[0])
		}
		if tracked != "" {
			// A tracked directory whose tag the design repo does not hold is the
			// frames' only source (an epic that committed them before tags
			// existed): its committed frames stand, and a cited frame missing
			// from it is the refusal.
			if vvRun(env, vvGitClean(env, "-C", clone, "rev-parse", "-q", "--verify", "refs/tags/"+tag)).Code == 0 {
				return refuse("tag-names-committed-dir", "tag `%s` names a committed sub-directory %s — its frames would be the committed ones, not the tag's", tag, rel)
			}
			for _, id := range byTag[tag] {
				if !core.IsFile(filepath.Join(rel, id+".png")) {
					return refuse("frame-missing-from-tag", "tag `%s` is committed in %s and not in the design repo, and frame %s is missing from it", tag, rel, id)
				}
				present++
			}
			continue
		}
		out := rel
		var pending []string
		for _, id := range byTag[tag] {
			if p := filepath.Join(out, id+".png"); core.IsFile(p) && !rfBlank(p) {
				present++
			} else {
				pending = append(pending, id)
			}
		}
		if len(pending) == 0 {
			continue
		}
		n, f, rc := rfRenderTag(env, stderr, clone, remote, checkout, tag, out, pending)
		if rc != 0 {
			return rc
		}
		rendered += n
		findings = append(findings, f...)
	}
	for _, f := range findings {
		fmt.Fprint(stdout, core.SanitizeDisplay("RENDER-FINDING: "+f+"\n"))
	}
	if len(findings) > 0 {
		fmt.Fprintf(stdout, "FRAMES-MISSING: %d reference(s) not rendered\n", len(findings))
		core.Reason(env, "frames-missing")
		return 1
	}
	fmt.Fprintf(stdout, "FRAMES-RENDERED: %d rendered, %d already present\n", rendered, present)
	return 0
}

// rfTracked lists what git tracks at tag under the resolved mockups root. A
// root that does not exist or sits in no git repository has nothing tracked;
// any other git failure reports ok=false.
func rfTracked(env core.Env, mroot, tag string) (string, bool) {
	if st, err := os.Stat(mroot); err != nil || !st.IsDir() {
		return "", true
	}
	probe := vvGitClean(env, "-C", mroot, "rev-parse", "--show-toplevel")
	probe.Env, probe.Combined = append(probe.Env, "LC_ALL=C"), true
	if r := vvRun(env, probe); r.Code != 0 {
		return "", strings.Contains(string(r.Stdout), "not a git repository")
	}
	return core.Trimmed(vvRun(env, vvGitClean(env, "-C", mroot, "ls-files", "--", tag)))
}

// rfRenderTag renders tag's pending ids into out: the tag fetched once when
// absent, its tree exported, each id's page found, then one renderer run.
// It returns the references rendered, the findings, and a non-zero exit when
// it cannot answer (the reason already on stderr).
func rfRenderTag(env core.Env, stderr io.Writer, clone, remote, checkout, tag, out string, pending []string) (int, []string, int) {
	refuse := func(id, format string, a ...any) (int, []string, int) {
		core.Reason(env, id)
		fmt.Fprintf(stderr, "render-frames: "+format+"\n", a...)
		return 0, nil, 2
	}
	ref := "refs/tags/" + tag
	if vvRun(env, vvGitClean(env, "-C", clone, "rev-parse", "-q", "--verify", ref)).Code != 0 {
		fetch := vvGitClean(env, "-C", clone, "fetch", "-q", remote, ref+":"+ref)
		fetch.Combined = true
		if r := vvRun(env, fetch); r.Code != 0 {
			return refuse("tag-unfetchable", "tag `%s` is not in %s and cannot be fetched from %s: %s", tag, clone, remote, strings.TrimSpace(string(r.Stdout)))
		}
	}
	tree, err := os.MkdirTemp("", "render-frames-")
	if err != nil {
		return refuse("cannot-make-a-temp-directory", "cannot make a temp directory: %v", err)
	}
	defer os.RemoveAll(tree)
	if err := rfExport(env, clone, ref, tree); err != nil {
		return refuse("cannot-export-tag", "cannot export tag `%s` from %s: %v", tag, clone, err)
	}
	pages, err := filepath.Glob(filepath.Join(tree, "*.html"))
	if err != nil {
		return refuse("cannot-list-the-pages", "cannot list the pages of tag `%s`: %v", tag, err)
	}
	texts := map[string][]byte{}
	for _, p := range pages {
		if texts[p], err = os.ReadFile(p); err != nil {
			return refuse("cannot-read-at-tag", "cannot read %s at tag `%s`: %v", filepath.Base(p), tag, err)
		}
	}

	// The new layout keeps frames as data: flows/frame-map.json maps an id
	// to its flow, rendered by index.html?flow=<slug>.
	var frameMap struct {
		Frames map[string]struct{ Flow string } `json:"frames"`
	}
	if b, err := os.ReadFile(filepath.Join(tree, "flows", "frame-map.json")); err == nil {
		if err := json.Unmarshal(b, &frameMap); err != nil {
			return refuse("frame-map-unreadable", "cannot parse flows/frame-map.json at tag `%s`: %v", tag, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse("cannot-read-at-tag", "cannot read flows/frame-map.json at tag `%s`: %v", tag, err)
	}

	// inFlow reports whether flows/<slug>.json at the tag draws frame id; a
	// flow file that is missing or unparseable draws nothing.
	flows := map[string]map[string]bool{}
	inFlow := func(slug, id string) bool {
		if ids, ok := flows[slug]; ok {
			return ids[id]
		}
		var flow struct {
			Sections []struct {
				Frames []struct{ ID string } `json:"frames"`
			} `json:"sections"`
		}
		ids := map[string]bool{}
		if b, err := os.ReadFile(filepath.Join(tree, "flows", slug+".json")); err == nil && json.Unmarshal(b, &flow) == nil {
			for _, sec := range flow.Sections {
				for _, f := range sec.Frames {
					ids[f.ID] = true
				}
			}
		}
		flows[slug] = ids
		return ids[id]
	}
	viewer := core.IsFile(filepath.Join(tree, "index.html"))

	// job.Page is the page's URL path under http://design.local/; Viewer
	// marks a frame the viewer mounts from flow data; Want lists the phones
	// still pending (0 light, 1 dark), so a present sibling is never shot.
	type job struct {
		Page, ID string
		Viewer   bool
		Want     []int
	}
	var jobs []job
	var findings []string
	queued := map[string]bool{}
	slot := map[string]int{}
	for _, id := range pending {
		frame := strings.TrimPrefix(id, rfDark)
		want := 0
		if frame != id {
			want = 1
		}
		if queued[frame] {
			jobs[slot[frame]].Want = append(jobs[slot[frame]].Want, want)
			continue
		}
		slot[frame] = len(jobs)
		if slug := frameMap.Frames[frame].Flow; viewer && rfSlug.MatchString(slug) && inFlow(slug, frame) {
			queued[frame] = true
			jobs = append(jobs, job{"index.html?flow=" + url.QueryEscape(slug), frame, true, []int{want}})
			continue
		}
		var in, canon []string
		count, canonCount := 0, 0
		for _, p := range pages {
			if c := bytes.Count(texts[p], []byte(`id="`+frame+`" data-frame`)); c > 0 {
				count += c
				in = append(in, filepath.Base(p))
				if !strings.HasSuffix(p, " Changes.dc.html") {
					canonCount += c
					canon = append(canon, filepath.Base(p))
				}
			}
		}
		if count > 1 && canonCount == 1 {
			count, in = 1, canon // a review page only redraws a canonical page's frame
		}
		switch {
		case count == 0:
			findings = append(findings, tag+"/"+id+" — no frame `"+frame+"` at the tag")
			continue
		case count > 1:
			findings = append(findings, tag+"/"+id+" — frame `"+frame+"` is not unique at the tag ("+strconv.Itoa(count)+" in "+strings.Join(in, ", ")+")")
			continue
		}
		queued[frame] = true
		jobs = append(jobs, job{url.PathEscape(in[0]), frame, false, []int{want}})
	}
	if len(jobs) == 0 {
		return 0, findings, 0
	}

	node, ok := core.LookPath(env, "node")
	if !ok {
		return refuse("node-is-not-on-path", "node is not on PATH — cannot render")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return refuse("cannot-create", "cannot create %s: %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(out, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return refuse("cannot-write-gitignore", "cannot write %s/.gitignore: %v", out, err)
	}
	spec, _ := json.Marshal(jobs)
	r := vvRun(env, core.Call{Name: node, Args: []string{"-e", rfProgram, checkout, tree, out, string(spec)}})
	switch r.Code {
	case 0:
	case 3:
		return refuse("playwright-test-does-not-resolve", "@playwright/test does not resolve from the regression checkout %s: %s", checkout, strings.TrimSpace(string(r.Stderr)))
	default:
		return refuse("renderer-exited", "the renderer exited %d: %s", r.Code, strings.TrimSpace(string(r.Stderr)))
	}
	phones, badCrop := map[string]int{}, map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(r.Stdout))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 3 && f[0] == "PHONES" {
			phones[f[1]], _ = strconv.Atoi(f[2])
		} else if len(f) > 2 && f[0] == "BADCROP" {
			badCrop[f[1]] = strings.Join(f[2:], " ")
		}
	}
	rendered := 0
	for _, id := range pending {
		frame := strings.TrimPrefix(id, rfDark)
		if !queued[frame] {
			continue
		}
		need := 1
		if frame != id {
			need = 2
		}
		if phones[frame] < need {
			findings = append(findings, fmt.Sprintf("%s/%s — frame `%s` draws %d phone(s), none at position %d", tag, id, frame, phones[frame], need))
			continue
		}
		if why, ok := badCrop[id]; ok {
			findings = append(findings, tag+"/"+id+" — the shot is not its phone alone, so it was deleted: "+why)
			continue
		}
		if p := filepath.Join(out, id+".png"); rfBlank(p) {
			os.Remove(p)
			findings = append(findings, tag+"/"+id+" — renders blank: its panes never painted")
			continue
		}
		rendered++
	}
	return rendered, findings, 0
}

// rfExport writes `git archive <ref>`'s regular files and directories under
// dir; any other entry, and any name leaving dir, is skipped.
func rfExport(env core.Env, clone, ref, dir string) error {
	r := vvRun(env, vvGitClean(env, "-C", clone, "archive", "--format=tar", ref))
	if err := core.ResultErr(r); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(r.Stderr)))
	}
	tr := tar.NewReader(bytes.NewReader(r.Stdout))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(h.Name) {
			continue
		}
		p := filepath.Join(dir, h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				var f *os.File
				if f, err = os.Create(p); err == nil {
					_, err = io.Copy(f, tr)
					if cerr := f.Close(); err == nil {
						err = cerr
					}
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// rfProgram is the renderer: argv is the regression checkout, the exported
// tree, the output directory and the jobs as JSON ([{Page, ID, Viewer}]). It prints
// `PHONES <id> <n>` per job, exits 3 when @playwright/test does not resolve.
const rfProgram = `
const [checkout, tree, out, spec] = process.argv.slice(1);
const fs = require('fs'), path = require('path');
let pw;
try { pw = require(require.resolve('@playwright/test', { paths: [checkout] })); }
catch (e) { console.error(String(e)); process.exit(3); }
const jobs = JSON.parse(spec);
(async () => {
  const browser = await pw.chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1000, height: 1000 }, deviceScaleFactor: 2 });
    const base = path.resolve(tree) + path.sep;
    await page.route('http://design.local/**', r => {
      const f = path.resolve(tree, '.' + decodeURIComponent(new URL(r.request().url()).pathname));
      if (f.startsWith(base) && fs.existsSync(f) && fs.statSync(f).isFile()) return r.fulfill({ path: f });
      return r.fulfill({ status: 404 });
    });
    // A design page fills lazy frames through one FIFO idle queue, so a frame
    // waits behind every frame that scrolled near the viewport before it and
    // can miss the wait below. Only the frame being rendered is reported as
    // intersecting, so the queue holds its panes alone.
    await page.addInitScript(() => {
      const seen = [], wanted = new Set();
      const fire = (o, el) => o.cb([{ isIntersecting: true, target: el }], o);
      window.IntersectionObserver = class extends window.IntersectionObserver {
        constructor(cb, opts) { super(cb, opts); this.cb = cb; }
        observe(el) {
          if (!el.matches('[data-frame]')) return super.observe(el);
          seen.push([this, el]);
          if (wanted.has(el.id)) fire(this, el);
        }
      };
      window.__renderWant = id => {
        wanted.add(id);
        seen.filter(([, el]) => el.id === id).forEach(([o, el]) => fire(o, el));
      };
    });
    let loaded = '';
    for (const { Page, ID, Viewer, Want } of jobs) {
      if (loaded !== Page) {
        await page.goto('http://design.local/' + Page + (Viewer ? '#' + encodeURIComponent(ID) : ''), { waitUntil: 'load', timeout: 60000 });
        loaded = Page;
        // Frames lay out in full, so no frame can change height when it nears
        // the viewport and move the phone after it is measured.
        await page.addStyleTag({ content: '[data-frame] { content-visibility: visible !important; contain-intrinsic-size: none !important; }' });
      }
      const frame = page.locator('[id="' + ID + '"][data-frame]');
      await frame.scrollIntoViewIfNeeded();
      await frame.evaluate((f, viewer) => new Promise(res => {
        window.__renderWant(f.id);
        const t0 = Date.now();
        const filled = () => (viewer || f.dataset.migFilled) && [...f.querySelectorAll('[data-mig-pane]')].every(p => p.firstElementChild);
        const lazy = viewer || f.dataset.mig !== undefined;
        const chk = () => (!lazy || filled() || Date.now() - t0 > 8000) ? res() : setTimeout(chk, 100);
        chk();
      }), Viewer);
      await page.evaluate(() => document.fonts.ready);
      const n = await frame.evaluate(f => {
        const all = [...f.querySelectorAll('div')].filter(d =>
          Math.round(d.getBoundingClientRect().width) === 390 && getComputedStyle(d).borderTopLeftRadius === '28px');
        const outer = all.filter(d => !all.some(o => o !== d && o.contains(d)));
        f.querySelectorAll('[data-render-phone]').forEach(d => d.removeAttribute('data-render-phone'));
        outer.forEach((d, i) => d.setAttribute('data-render-phone', i));
        return outer.length;
      });
      // Nothing outside the frames that stays put while the page scrolls (a
      // sticky toolbar, a fixed banner) may draw over the phone.
      await page.evaluate(() => {
        const w = document.createTreeWalker(document.body, NodeFilter.SHOW_ELEMENT, {
          acceptNode: el => el.matches('[data-frame]') ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
        });
        for (let el = w.nextNode(); el; el = w.nextNode()) {
          const p = getComputedStyle(el).position;
          if ((p === 'fixed' || p === 'sticky') && !el.querySelector('[data-frame]')) {
            el.style.setProperty('opacity', '0', 'important');
            el.style.setProperty('pointer-events', 'none', 'important');
          }
        }
      });
      // Two animation frames run every scroll the page queued (a viewer
      // scrolling to its hash target), so none lands after the measure.
      const settle = () => page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
      for (const k of Want) {
        if (k >= n) continue;
        const phone = frame.locator('[data-render-phone="' + k + '"]');
        const name = (k ? 'dk-' : '') + ID;
        const file = path.join(out, name + '.png'), part = file + '.part';
        await settle();
        await phone.evaluate(d => d.scrollIntoView({ block: 'center', inline: 'center' }));
        await phone.evaluate(d => Promise.all([...d.querySelectorAll('img')].map(i => i.complete ? 0 : new Promise(r => { i.onload = i.onerror = r; }))));
        await settle();
        const b = await phone.boundingBox();
        const clip = { x: Math.round(b.x), y: Math.round(b.y), width: 390, height: 844 };
        // The shot lands under a temporary name and takes its own only once
        // checked, so a renderer killed mid-way never leaves an unchecked crop.
        await page.screenshot({ path: part, type: 'png', clip, animations: 'disabled' });
        // The shot stands only if the phone is still where it was clipped and
        // it alone is on top across the clip (corners left out).
        const a = await phone.boundingBox();
        let bad = '';
        if (!a || Math.round(a.x) !== clip.x || Math.round(a.y) !== clip.y) {
          bad = 'the phone moved from (' + clip.x + ',' + clip.y + ') to ' + (a ? '(' + Math.round(a.x) + ',' + Math.round(a.y) + ')' : 'nowhere') + ' during the capture';
        } else {
          bad = await phone.evaluate((d, c) => {
            for (let y = c.y + 30; y <= c.y + c.height - 30; y += 20) {
              for (let x = c.x + 30; x <= c.x + c.width - 30; x += 20) {
                const el = document.elementFromPoint(x, y);
                if (!el || !d.contains(el)) {
                  return 'something other than the phone is on top at (' + (x - c.x) + ',' + (y - c.y) + '): ' + (el ? el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + (el.className && typeof el.className === 'string' ? '.' + el.className.trim().split(/\s+/).join('.') : '') : 'nothing');
                }
              }
            }
            return '';
          }, clip);
        }
        if (bad) {
          fs.rmSync(part, { force: true });
          console.log('BADCROP ' + name + ' ' + bad);
        } else {
          fs.renameSync(part, file);
        }
      }
      console.log('PHONES ' + ID + ' ' + n);
    }
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(String(e && e.stack || e)); process.exit(1); });
`

// rfBlank reports whether the PNG at path is a blank phone: below its top
// eighth (the status line), fewer than 0.5% of pixels differ from the
// colour at its centre by more than 4/255 a channel — a render caught before
// the frame's panes painted. The margin is that small because a light loading
// skeleton draws #F5F5F7 and #EEEEF1 on white, at most 17/255 apart (kan-1165).
// An unreadable or undecodable file counts as blank, so it is re-rendered.
func rfBlank(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return true
	}
	b := img.Bounds()
	cr, cg, cb, _ := img.At((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2).RGBA()
	far := func(a, b uint32) bool { return a > b+0x0404 || b > a+0x0404 }
	diff, total := 0, 0
	for y := b.Min.Y + b.Dy()/8; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			total++
			if far(r, cr) || far(g, cg) || far(bl, cb) {
				diff++
			}
		}
	}
	return diff*200 < total
}

// designRepoRow parses the project's `design repo` row, `<clone> <remote>`,
// the clone resolved against root.
func designRepoRow(root string, cells map[string]string) (clone, remote string, ok bool) {
	f := strings.Fields(strings.ReplaceAll(cells["design repo"], "`", ""))
	if len(f) != 2 {
		return "", "", false
	}
	return cellPath(root, f[0]), f[1], true
}

// cellPath is a cell's path value, backticks dropped, resolved against w.
func cellPath(w, cell string) string {
	cell = strings.Trim(cell, "`")
	if cell == "" || filepath.IsAbs(cell) {
		return cell
	}
	return filepath.Join(w, cell)
}
