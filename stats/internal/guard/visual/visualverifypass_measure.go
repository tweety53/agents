package visual

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// vvmStep is one in-process guard run: its exit and stderr.
type vvmStep struct {
	Exit   *int   `json:"exit"`
	Stderr string `json:"stderr,omitempty"`
}

type vvmExits struct {
	Resolve   *int `json:"resolve"`
	Identical *int `json:"identical"`
	Compose   *int `json:"compose"`
	Matrix    *int `json:"matrix"`
}

type vvmPair struct {
	Spec       string            `json:"spec"`
	Frame      string            `json:"frame"`
	Prototype  bool              `json:"prototype,omitempty"` // measured against the approved prototype, not a mockup
	Capture    string            `json:"capture"`
	Mockup     string            `json:"mockup"`
	Composite  string            `json:"composite"`
	Diff       string            `json:"diff"`
	Exits      vvmExits          `json:"exits"`
	Stderr     map[string]string `json:"stderr,omitempty"`
	MatrixFile string            `json:"matrix_file,omitempty"`
	Bands      []any             `json:"bands"`
	Seams      []any             `json:"seams"`
	Over       []any             `json:"over"`
	Within     []any             `json:"within,omitempty"` // rows moved by at most the declared tolerance: recorded, never flagged
	Shift      *vvmShift         `json:"shift,omitempty"`
	Departures []any             `json:"departures,omitempty"` // flagged entries a sidecar `# departure` span declares: reported, never flagged
	NotOwned   []any             `json:"not_owned,omitempty"`  // flagged entries outside every `# owns` span of this key: reported, never flagged
	// Matrix rows whose frame or capture box is an empty rect: not measured, so
	// never a pass — check-ui-task-measured counts them toward the flagged total.
	Unmeasurable []any `json:"unmeasurable,omitempty"`
}

// vvmShift is one whole-frame offset, found one of two ways. `--props matrix`
// paired the frame by position under Dy (its `summary.shift`): Rows is the rows
// it paired and Row the first of them. Or vvmFoldShift folded Rows over rows
// whose only over keys are vertical positions and whose elements all sit Dy px
// (within 1px of each other) from the frame's: Row is the one of them left on
// the pair's `over` list to stand for the defect. Uniform marks a fold whose
// dy every paired row of the frame shares, however few rows that is.
type vvmShift struct {
	Dy      float64 `json:"dy"`
	Rows    int     `json:"rows"`
	Row     int     `json:"row"`
	Uniform bool    `json:"uniform,omitempty"`
}

// vvmShiftRows is how many rows must share one dy before they are one defect.
const vvmShiftRows = 20

type ManifestOut struct {
	Specs     []string           `json:"specs"` // every spec a measure ran over, pairs or none
	Captures  []string           `json:"captures"`
	Identical []string           `json:"identical"`
	Steps     map[string]vvmStep `json:"steps"`
	Pairs     []vvmPair          `json:"pairs"`
}

// measure is `visual-verify-pass.sh measure <worktree> <name> <key> <spec>
// [--prototype]` (decision measure-one-call): the verifier's measuring chain
// in process, carrying on past every non-zero exit, each one recorded in the
// manifest. Exit 0 when every step exited 0, 1 otherwise, 2 on a usage error
// or an output directory it cannot create.
func (v *vvp) measure(args []string) error {
	prototype := false
	var frames []string // --frames: the slice, nil for every frame
	var pos []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--prototype":
			prototype = true
		case a == "--frames":
			if i+1 == len(args) || args[i+1] == "" {
				return v.usage("--frames takes <frame>[,<frame>…]")
			}
			frames = strings.Split(args[i+1], ",")
			i++
		case strings.HasPrefix(a, "--"):
			return v.usage("unknown argument '" + a + "'")
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) != 4 {
		return v.usage("measure takes <worktree> <name> <key> <spec path>")
	}
	w, name, key, spec := v.abs(pos[0]), pos[1], pos[2], pos[3]
	if !core.PlainChangeName(name) || key == "" || strings.ContainsRune(key, '/') {
		return v.usage("change name '" + name + "' or key '" + key + "' is not plain")
	}
	spec = cellPath(w, spec)
	tol, ok := vvTolerance(v.cells(w)["tolerance"])
	if !ok {
		return v.usage("`tolerance` row '" + v.cells(w)["tolerance"] + "' is not `<n>px at <scale>x`")
	}
	tolArg := strconv.FormatFloat(tol, 'f', -1, 64)
	// A spec that is not there measures nothing, and the merge would keep the
	// last run's pairs under a manifest that reads as this run's.
	if !vvmExists(spec) {
		return v.usage("spec '" + spec + "' does not exist")
	}
	changeRoot := filepath.Join(w, core.SpecRootLeaf(w, io.Discard), "changes", name)
	vvDir := filepath.Join(changeRoot, "visual-verification")
	sdd := filepath.Join(w, ".superpowers", "sdd")
	bandsDir := filepath.Join(sdd, "visual-measure-"+key)
	matrixDir := filepath.Join(vvDir, "matrix")
	for _, d := range []string{bandsDir, matrixDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return v.die("cannot-create-output-directory", "cannot create output directory %s: %v", d, err)
		}
	}

	env := v.env
	env.Dir = w
	run := func(fn func([]string, core.Env, io.Writer, io.Writer) int, stdin string, a ...string) (int, string, string) {
		var out, errb bytes.Buffer
		e := env
		e.Stdin = strings.NewReader(stdin)
		rc := fn(a, e, &out, &errb)
		return rc, out.String(), errb.String()
	}
	ip := func(n int) *int { return &n }
	failed := false
	note := func(rc int) *int {
		if rc != 0 {
			failed = true
		}
		return ip(rc)
	}
	m := ManifestOut{Specs: []string{spec}, Captures: []string{}, Identical: []string{}, Steps: map[string]vvmStep{}, Pairs: []vvmPair{}}

	rc, out, serr := run(resolveVisualScreenshots, "", w, filepath.Base(spec))
	resolveExit := note(rc)
	m.Steps["resolve"] = vvmStep{resolveExit, serr}
	m.Captures = vvmLines(out)
	resolved := out

	rc, out, serr = run(CheckIdenticalBaselines, resolved)
	identicalExit := note(rc)
	m.Steps["identical"] = vvmStep{identicalExit, serr}
	m.Identical = vvmLines(out)

	sidecar, mockups, frameArg := spec+".mockups", "", v.cells(w)["mockup frame"]
	if prototype {
		sidecar, mockups, frameArg = filepath.Join(vvDir, "prototype.mockups"), filepath.Join(vvDir, "prototype"), ""
	} else if c := v.cells(w)["mockups"]; c != "" {
		mockups = cellPath(w, c)
	}
	if _, err := os.Stat(sidecar); err != nil && !prototype || mockups == "" {
		return v.writeManifest(sdd, vvDir, key, spec, prototype, m, failed)
	}

	// A `# departure` line the sidecar already carries on the change's base
	// stands as written; a line the change adds or edits is vetted (vvmVet)
	// against the closed set of causes and, with a design repo declared, the
	// designer's verdicts.
	vet := vvmVetting{base: v.atBase(sidecar)}
	if b, err := os.ReadFile(filepath.Join(changeRoot, "design.md")); err == nil {
		vet.design = string(b)
	} else if !errors.Is(err, fs.ErrNotExist) {
		v.say("departure-design: cannot read design.md: %s; every added frame-contradiction line is refused", err)
	}
	if clone, _, ok := designRepoRow(w, v.cells(w)); ok {
		var why string
		if vet.verdicts, why = vvmVerdicts(clone); why != "" {
			v.say("departure-verdicts: %s; every added # departure line waits for a verdict", why)
		}
	}

	// Each map line is one pair; a stale cropped frame from an earlier run
	// must not stand in for one this compose did not write. The prototype map
	// is shared by every spec: a line whose screenshot this spec does not
	// resolve belongs to another spec's measure and is left alone (kan-1057
	// self-review, F2). A map that cannot be read is composed over as it
	// stands, so compose's own refusal surfaces.
	body, readErr := os.ReadFile(sidecar)
	type line struct{ name, frame string }
	var lines []line
	// A prototype frame carries the 52px status line the capture does not: crop it, keep the rest at 1x.
	own := "frame scale=1 status=52 border=0 bare\n"
	for _, f := range mockupsLines(body) {
		if prototype && len(cmfMatchCapture(f[0], m.Captures)) == 0 || frames != nil && !slices.Contains(frames, f[1]) {
			continue
		}
		lines = append(lines, line{f[0], f[1]})
		own += f[0] + " " + f[1] + "\n"
		_ = os.Remove(filepath.Join(vvDir, strings.TrimSuffix(f[0], ".png")+".frame.png"))
	}
	if prototype && readErr == nil {
		sidecar = filepath.Join(bandsDir, "prototype.mockups")
		if err := v.writeOut(sidecar, own); err != nil {
			return err
		}
	} else if frames != nil && readErr == nil {
		sidecar = filepath.Join(bandsDir, filepath.Base(spec)+".mockups")
		if err := v.writeOut(sidecar, vvmSlice(body, frames)); err != nil {
			return err
		}
	}
	composeArgs := []string{sidecar, mockups, vvDir}
	if frameArg != "" {
		composeArgs = append(composeArgs, strings.Trim(frameArg, "`"))
	}
	composeRC, out, serr := run(composeMockupFrames, resolved, composeArgs...)
	m.Steps["compose"] = vvmStep{note(composeRC), serr}
	composed := map[string]string{} // composite path → diff ratio
	for _, l := range vvmLines(out) {
		if i := strings.LastIndex(l, " diff="); i > 0 {
			composed[l[:i]] = l[i+len(" diff="):]
		}
	}

	// Pairs are independent: their measure calls run in parallel, and the walk
	// below reads the results in map order, so the output is the serial run's.
	type measured struct {
		rc        int
		out, serr string
	}
	results := make([]measured, len(lines))
	core.ParallelEach(len(lines), func(i int) {
		stem := strings.TrimSuffix(lines[i].name, ".png")
		c := cmfMatchCapture(lines[i].name, m.Captures)
		if _, ok := composed[filepath.Join(vvDir, stem+".png")]; !ok || len(c) != 1 {
			return
		}
		mockup := filepath.Join(mockups, lines[i].frame+".png")
		if frame := filepath.Join(vvDir, stem+".frame.png"); vvmExists(frame) {
			mockup = frame
		}
		r := &results[i]
		r.rc, r.out, r.serr = run(measureVisualProperties, "", mockup, c[0], "--scale", "1", "--props", "bands,seams,matrix", "--tolerance", tolArg)
	})

	for i, l := range lines {
		stem := strings.TrimSuffix(l.name, ".png")
		p := vvmPair{Spec: spec, Frame: l.frame, Prototype: prototype, Mockup: filepath.Join(mockups, l.frame+".png"),
			Stderr: map[string]string{}, Bands: []any{}, Seams: []any{}, Over: []any{}}
		p.Exits.Resolve, p.Exits.Identical = resolveExit, identicalExit
		if c := cmfMatchCapture(l.name, m.Captures); len(c) == 1 {
			p.Capture = c[0]
		}
		composite := filepath.Join(vvDir, stem+".png")
		ratio, ok := composed[composite]
		if !ok || p.Capture == "" {
			// An earlier round's measurements would read as this round's.
			os.Remove(filepath.Join(matrixDir, l.frame+".json"))
			p.Exits.Compose = ip(max(composeRC, 1))
			failed = true
			m.Pairs = append(m.Pairs, p)
			continue
		}
		p.Composite, p.Diff, p.Exits.Compose = composite, ratio, ip(0)
		if frame := filepath.Join(vvDir, stem+".frame.png"); vvmExists(frame) {
			p.Mockup = frame
		}

		rc, out, serr := results[i].rc, results[i].out, results[i].serr
		p.Exits.Matrix, p.Stderr["matrix"] = note(rc), serr
		p.MatrixFile = filepath.Join(matrixDir, l.frame+".json")
		if err := v.writeOut(p.MatrixFile, out); err != nil {
			return err
		}
		var mx struct {
			Delta   map[string]any   `json:"delta"` // the page props nest under `delta`
			Matrix  []map[string]any `json:"matrix"`
			Summary struct {
				Over   []map[string]any
				Within []any
				Shift  *vvmShift
			} `json:"summary"`
		}
		parsed := json.Unmarshal([]byte(out), &mx) == nil
		if parsed {
			p.Bands, p.Seams = vvmFlagged(mx.Delta["bands"], tol), vvmFlagged(mx.Delta["seams"], tol)
		}
		var preFold []any // the over rows before vvmFoldShift folds a shift out: still flagged rows for vvmRefuseWide
		if parsed && mx.Summary.Over != nil {
			for _, r := range mx.Summary.Over {
				r["figures"] = vvmFigures(mx.Matrix, r)
				p.Over = append(p.Over, r)
				preFold = append(preFold, r)
			}
			p.Within = mx.Summary.Within
			// The matrix's own shift pairing names a frame moved whole; its first
			// paired row carries the offset on `since_pair` and stands for it.
			if p.Shift = mx.Summary.Shift; p.Shift != nil {
				p.Shift.Row = 1 + slices.IndexFunc(mx.Matrix, func(r map[string]any) bool { return r["status"] == "paired" })
			} else {
				p.Shift = vvmFoldShift(mx.Matrix, &p.Over, tol)
			}
			if p.Shift != nil {
				v.say("shift: dy=%s rows=%d frame=%s", strconv.FormatFloat(p.Shift.Dy, 'f', -1, 64), p.Shift.Rows, p.Frame)
			}
		}
		if parsed {
			for _, r := range vvmSetAside(&p, mx.Matrix, preFold, body, vet, key, tol) {
				v.say("%s", r)
			}
			p.Unmeasurable = vvmUnmeasurable(mx.Matrix)
		}
		v.say("%s", vvmFrameLine(p))
		m.Pairs = append(m.Pairs, p)
	}
	return v.writeManifest(sdd, vvDir, key, spec, prototype, m, failed)
}

func (v *vvp) writeOut(path, body string) error {
	// A frame id carries a directory (`kan-1083/SE1`), so its output file sits below the key's directory.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return v.die("cannot-write", "cannot write %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return v.die("cannot-write", "cannot write %s: %v", path, err)
	}
	return nil
}

// writeManifest merges m into the key's manifest, prints its path and exits 1
// when any step failed, else 0; its caller returns what it returns. A pair is keyed by (spec, frame, prototype): an
// existing manifest that parses keeps every pair m does not replace — m replaces
// the pairs of its own spec, and of a frame it measured, that were measured the
// same way (a plain run keeps a spec's prototype pairs and a --prototype run its
// plain ones). Captures and identical lines are unioned, existing first, and so
// are steps, m's winning where both carry one (kan-1102 self-review, F2).
func (v *vvp) writeManifest(sdd, vvDir, key, spec string, prototype bool, m ManifestOut, failed bool) error {
	path := filepath.Join(sdd, "visual-manifest-"+key+".json")
	// Only this call's pairs count, so the line is read before the merge.
	if base, _, defects, ok := readRound(sdd, key); ok {
		v.loadBases(sdd, key)
		var carried []string
		if len(defects) == 0 {
			carried = vvpCarried(readJudged(sdd), m.Pairs)
		}
		var changed []string
		for _, p := range m.Pairs {
			if !slices.Contains(changed, p.Frame) && !slices.Contains(carried, p.Frame) && v.captureChanged(p.Capture, base) {
				changed = append(changed, p.Frame)
			}
		}
		if len(carried) > 0 {
			v.say("carried: %d — %s: capture identical to the one a report judged frame by frame", len(carried), strings.Join(carried, " "))
		}
		line := "none"
		if len(changed) > 0 {
			line = strings.Join(changed, " ")
		}
		v.say("changed: %s — round base %s", line, base)
	}
	var old ManifestOut
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &old) == nil {
		mine := map[string]bool{}
		for _, p := range m.Pairs {
			mine[p.Frame] = true
		}
		var pairs []vvmPair
		for _, p := range old.Pairs {
			if p.Prototype != prototype || p.Spec != spec && !mine[p.Frame] {
				pairs = append(pairs, p)
			}
		}
		m.Pairs = append(pairs, m.Pairs...)
		m.Specs = vvmUnion(old.Specs, m.Specs)
		m.Captures = vvmUnion(old.Captures, m.Captures)
		m.Identical = vvmUnion(old.Identical, m.Identical)
		for k, s := range old.Steps {
			if _, ok := m.Steps[k]; !ok {
				m.Steps[k] = s
			}
		}
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := v.writeOut(path, string(b)+"\n"); err != nil {
		return err
	}
	// The appendix visual-verification.md cites: every row the declared
	// tolerance leaves off the over list, with its measured value.
	within, appendix := 0, "# Within tolerance\n\nRows `visual-verify-pass measure` left off the `over` list because every position or size delta is inside the declared `tolerance` (`## visual verification`), each with its measured deltas in capture px.\n\n"
	for _, p := range m.Pairs {
		for _, r := range p.Within {
			if row, ok := r.(map[string]any); ok {
				within++
				appendix += fmt.Sprintf("- %s #%v: %v\n", p.Frame, row["row"], row["values"])
			}
		}
	}
	if within > 0 {
		if err := v.writeOut(filepath.Join(vvDir, "within-tolerance.md"), appendix); err != nil {
			return err
		}
	} else {
		os.Remove(filepath.Join(vvDir, "within-tolerance.md"))
	}
	v.say("within-tolerance: %d", within)
	// A task's own measure (key `task-<id>`) is the record check-ui-task-measured reads.
	if strings.HasPrefix(key, "task-") {
		if err := v.writeOut(filepath.Join(vvDir, key+"-measure.json"), string(b)+"\n"); err != nil {
			return err
		}
	}
	v.say("MANIFEST: %s", path)
	if failed {
		core.Reason(v.env, "measure-failed")
		return core.Exit(1)
	}
	return nil
}

// vvmFrameLine is measure's `frame:` line for one measured pair
// (visualverifypass.go's header, step 3, is canonical for its shape).
func vvmFrameLine(p vvmPair) string {
	var rows []string
	for _, o := range p.Over {
		r, _ := o.(map[string]any)
		n, _ := r["row"].(float64)
		s := "#" + strconv.FormatFloat(n, 'f', -1, 64)
		st, _ := r["status"].(string)
		if st != "" && st != "paired" {
			s += " " + st
		}
		keys, _ := r["keys"].(string)
		figures, _ := r["figures"].(map[string]map[string]string)
		var parts []string
		for _, k := range strings.Split(keys, ", ") {
			if f, ok := figures[k]; ok {
				parts = append(parts, k+" "+f["a"]+"→"+f["b"])
			} else if k != "" && k != st {
				parts = append(parts, k)
			}
		}
		if len(parts) > 0 {
			s += " " + strings.Join(parts, ", ")
		}
		rows = append(rows, s)
	}
	over := "none"
	if len(rows) > 0 {
		over = strings.Join(rows, "; ")
	}
	line := "frame: " + p.Frame + " — " + p.Composite + " diff=" + p.Diff + " — over: " + over
	for _, l := range []struct {
		name string
		rows []any
	}{{"departure", p.Departures}, {"not-owned", p.NotOwned}, {"unmeasurable", p.Unmeasurable}} {
		var ns []string
		for _, o := range l.rows {
			if r, _ := o.(map[string]any); r["list"] == "over" || l.name == "unmeasurable" {
				n := "#" + strconv.FormatFloat(r["row"].(float64), 'f', -1, 64)
				if c, _ := r["cause"].(string); c != "" {
					n += " (" + c + ")"
				}
				ns = append(ns, n)
			}
		}
		if len(ns) > 0 {
			line += " — " + l.name + ": " + strings.Join(ns, ", ")
		}
	}
	return line
}

// vvmSpan is one `<top>-<bottom>` span of a sidecar `# departure` or `# owns`
// line; a departure's also carries the properties it declares and its cause.
type vvmSpan struct {
	top, bottom float64
	keys        []string
	cause       string
	raw         string // the span as written
	added       bool   // a departure line the sidecar on the change's base does not carry
}

// vvmSpans is the sidecar's `# departure <frame id> <top>-<bottom>
// <property>[,<property>…] <cause>` spans for frame, and its `# owns <key>
// <frame id> <top>-<bottom>` spans for key and frame. A departure's span may be
// the literal `whole`, the frame's every row: the explicit override for a
// legitimately whole-screen departure, which vvmSetAside never refuses. A line
// whose span does not parse, or a departure with no cause, is no line. A
// departure line is `added` when base, the sidecar on the change's base,
// carries no line of the same fields.
func vvmSpans(sidecar, base []byte, key, frame string) (departs, owns []vvmSpan) {
	onBase := map[string]bool{}
	for _, raw := range strings.Split(string(base), "\n") {
		onBase[strings.Join(strings.Fields(raw), " ")] = true
	}
	span := func(s string) (vvmSpan, bool) {
		if s == "whole" {
			return vvmSpan{top: math.Inf(-1), bottom: math.Inf(1), raw: s}, true
		}
		a, b, ok := strings.Cut(s, "-")
		top, errA := strconv.ParseFloat(a, 64)
		bottom, errB := strconv.ParseFloat(b, 64)
		return vvmSpan{top: top, bottom: bottom, raw: s}, ok && errA == nil && errB == nil && top <= bottom
	}
	for _, raw := range strings.Split(string(sidecar), "\n") {
		f := strings.Fields(raw)
		switch {
		case len(f) >= 6 && f[0] == "#" && f[1] == "departure" && f[2] == frame:
			if s, ok := span(f[3]); ok {
				s.keys, s.cause, s.added = strings.Split(f[4], ","), strings.Join(f[5:], " "), !onBase[strings.Join(f, " ")]
				departs = append(departs, s)
			}
		case len(f) == 5 && f[0] == "#" && f[1] == "owns" && f[2] == key && f[3] == frame && f[4] != "whole":
			if s, ok := span(f[4]); ok {
				owns = append(owns, s)
			}
		}
	}
	return departs, owns
}

// vvmSetAside moves each flagged band, seam and over row of p whose frame-side
// top (its `a` box's, else its capture-side `b` box's for an `extra` entry) lies
// outside every owned span — when the key owns any of the frame — to
// p.NotOwned, else inside a departure span that names every property it is
// flagged on (vvmFlaggedKeys) to p.Departures, tagging it with the `list` it
// left and, for a departure, the span's `cause`. An entry flagged on any
// property no span over it names stays flagged whole: a declaration covers
// the properties it names, never the rest of the row.
//
// A departure span other than `whole` that covers a matrix row (by its
// frame-side top) at a top no flagged entry shares (vvmRefuseWide) is wider than the rows it declares: it is refused — not applied, so
// every row under it stays flagged — and returned as one
//
//	departure-refused: <frame id> <span> — covers unflagged row #<n> (top <y>); declare the flagged rows alone (flow-guard draft-departures) or the span `whole`
//
// line per refused span, for measure to print, followed by vvmVet's lines.
func vvmSetAside(p *vvmPair, matrix []map[string]any, preFold []any, sidecar []byte, vet vvmVetting, key string, tol float64) (refused []string) {
	departs, owns := vvmSpans(sidecar, vet.base, key, p.Frame)
	departs, refused = vvmRefuseWide(p, matrix, preFold, departs)
	departs, vetted := vvmVet(p, departs, vet)
	refused = append(refused, vetted...)
	if len(departs) == 0 && len(owns) == 0 {
		return refused
	}
	in := func(spans []vvmSpan, y float64, keys []string) (vvmSpan, bool) {
		for _, s := range spans {
			if y >= s.top && y <= s.bottom && !slices.ContainsFunc(keys, func(k string) bool { return !slices.Contains(s.keys, k) }) {
				return s, true
			}
		}
		return vvmSpan{}, false
	}
	sort := func(list []any, from string, entry func(map[string]any) map[string]any) []any {
		kept := []any{}
		for _, o := range list {
			e, _ := o.(map[string]any)
			y, ok := vvmTop(entry(e))
			if _, owned := in(owns, y, nil); ok && len(owns) > 0 && !owned {
				e["list"] = from
				p.NotOwned = append(p.NotOwned, e)
			} else if s, dep := in(departs, y, vvmFlaggedKeys(e, tol)); ok && dep {
				e["list"], e["cause"] = from, s.cause
				p.Departures = append(p.Departures, e)
			} else {
				kept = append(kept, o)
			}
		}
		return kept
	}
	self := func(e map[string]any) map[string]any { return e }
	p.Bands = sort(p.Bands, "bands", self)
	p.Seams = sort(p.Seams, "seams", self)
	p.Over = sort(p.Over, "over", func(e map[string]any) map[string]any { return vvmOverRow(matrix, e) })
	return refused
}

// vvmCauses is the closed set of causes an added `# departure` line may give.
const vvmCauses = "font, sample-data, chrome <component>, not-built <ticket>, frame-contradiction <decision ID>"

// vvmCauseRefusal is why cause, declared over keys, is outside the closed set
// (vvmCauses), or "" when it is inside: `font` (font rasterisation) covers
// `ink.width` alone — only a text row carries ink (mvpKindProps), so the key
// confines it to text rows; `sample-data` stands alone; `chrome` names the
// shipped component; `not-built` the ticket that builds the part; and
// `frame-contradiction` the drift decision that settles it. No cause carries
// `—`: measure's lines end the ruled fields at the first one.
func vvmCauseRefusal(cause string, keys []string) string {
	f := strings.Fields(cause)
	switch {
	case strings.Contains(cause, "—"):
		return "cause '" + cause + "' carries `—`, which ends a departure line's ruled fields"
	case len(f) == 1 && f[0] == "font" && slices.Equal(keys, []string{"ink.width"}),
		len(f) == 1 && f[0] == "sample-data",
		len(f) >= 2 && f[0] == "chrome",
		len(f) == 2 && f[0] == "not-built" && vvmTicket.MatchString(f[1]),
		len(f) == 2 && f[0] == "frame-contradiction":
		return ""
	case len(f) == 1 && f[0] == "font":
		return "cause `font` covers `ink.width` alone, not " + strings.Join(keys, ",")
	}
	return "cause '" + cause + "' is not one of " + vvmCauses
}

var vvmTicket = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*-[0-9]+$`)

// vvmVetting is what vvmVet checks an added departure line against.
type vvmVetting struct {
	base     []byte            // the sidecar on the change's base
	design   string            // the change's design.md, whose `**ID:**` lines a frame-contradiction names
	verdicts map[string]string // the design repo's rulings (vvmVerdicts); nil with no design repo
}

// vvmDecided is whether design carries an `**ID:** <id>` line.
func vvmDecided(design, id string) bool {
	for _, l := range strings.Split(design, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "**ID:**") && strings.TrimSpace(strings.TrimPrefix(t, "**ID:**")) == id {
			return true
		}
	}
	return false
}

// vvmVet keeps every departure span its line on the change's base already
// carries, and of the added ones (vvmSpan.added) each whose cause is in the
// closed set (vvmCauseRefusal), a frame-contradiction's naming a decision the
// change's design.md records, and — with a design repo declared, verdicts
// non-nil — whose line, its frame, span, properties and cause, the designer
// ruled `accept`. Every span it drops stays unapplied, so its rows stay
// flagged. Its lines, one per dropped span and one per accepted line:
//
//	departure-refused: <frame id> <span> — <vvmCauseRefusal's reason>
//	departure-unjudged: <frame id> <span> <properties> <cause> — <composite>
//	departure-ruled: <frame id> <span> <properties> <cause> — <defect|stale> — <composite>
//	departure-accepted: <frame id> <span> <properties> <cause> — <composite>
func vvmVet(p *vvmPair, departs []vvmSpan, vet vvmVetting) (kept []vvmSpan, lines []string) {
	said := map[string]bool{}
	say := func(l string) {
		if !said[l] {
			said[l] = true
			lines = append(lines, l)
		}
	}
	for _, s := range departs {
		if !s.added {
			kept = append(kept, s)
			continue
		}
		if why := vvmCauseRefusal(s.cause, s.keys); why != "" {
			say(fmt.Sprintf("departure-refused: %s %s — %s", p.Frame, s.raw, why))
			continue
		}
		if f := strings.Fields(s.cause); f[0] == "frame-contradiction" && !vvmDecided(vet.design, f[1]) {
			say(fmt.Sprintf("departure-refused: %s %s — decision '%s' is no `**ID:**` line of design.md", p.Frame, s.raw, f[1]))
			continue
		}
		if vet.verdicts == nil {
			kept = append(kept, s)
			continue
		}
		line := strings.Join([]string{p.Frame, s.raw, strings.Join(s.keys, ","), strings.Join(strings.Fields(s.cause), " ")}, " ")
		switch v := vet.verdicts[line]; v {
		case "accept":
			say(fmt.Sprintf("departure-accepted: %s — %s", line, p.Composite))
			kept = append(kept, s)
		case "":
			say(fmt.Sprintf("departure-unjudged: %s — %s", line, p.Composite))
		default:
			say(fmt.Sprintf("departure-ruled: %s — %s — %s", line, v, p.Composite))
		}
	}
	return kept, lines
}

// vvmVerdictsFile is the design repository's record of the designer's
// rulings on departure groups, read from its clone.
const vvmVerdictsFile = "departure-verdicts.txt"

// vvmVerdicts is the clone's `<accept|defect|stale> <frame id> <top>-<bottom>
// <property>[,<property>…] <cause>` lines — a departure line's fields after
// `# departure` — keyed by those fields, the last ruling of a line winning; an
// absent file is no verdicts, never nil, so every added line waits for one.
// why names a clone that is not there or a file it cannot read, else "".
func vvmVerdicts(clone string) (out map[string]string, why string) {
	out = map[string]string{}
	if _, err := os.Stat(clone); err != nil {
		return out, "design repo clone " + clone + " is missing"
	}
	b, err := os.ReadFile(filepath.Join(clone, vvmVerdictsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		why = "cannot read " + vvmVerdictsFile + ": " + err.Error()
	}
	for _, raw := range strings.Split(string(b), "\n") {
		if f := strings.Fields(raw); len(f) >= 5 && slices.Contains([]string{"accept", "defect", "stale"}, f[0]) {
			out[f[1]+" "+strings.Join(f[2:], " ")] = f[0]
		}
	}
	return out, why
}

// atBase is the file at path as the change's base holds it (gitops.DefaultBase
// in path's checkout), else nil — every departure line then counts as added.
// Outside a git checkout, or with the base carrying no such file, that is the
// truth and it says nothing; a checkout whose base it cannot resolve, or whose
// base file it cannot read, is a failure that would vet lines the base
// carries, and it prints
//
//	departure-base: <path> — <why>; every # departure line counts as added
func (v *vvp) atBase(path string) []byte {
	dir, rel := filepath.Dir(path), "./"+filepath.Base(path)
	if _, ok := v.git("-C", dir, "rev-parse", "--git-dir"); !ok {
		return nil
	}
	fail := func(why string) []byte {
		v.say("departure-base: %s — %s; every # departure line counts as added", path, why)
		return nil
	}
	base, _, ok := gitops.DefaultBase(core.EnvGit(v.env), dir)
	if !ok {
		return fail("no base resolved")
	}
	if body, ok := v.git("-C", dir, "show", base+":"+rel); ok {
		return []byte(body)
	}
	if out, ok := v.git("-C", dir, "ls-tree", "--name-only", base, "--", rel); ok && out == "" {
		return nil
	}
	return fail("cannot read it at " + base)
}

// vvmOverRow is the matrix row an over entry's 1-based `row` indexes, else nil.
func vvmOverRow(matrix []map[string]any, e map[string]any) map[string]any {
	if n, _ := e["row"].(float64); n >= 1 && int(n) <= len(matrix) {
		return matrix[int(n)-1]
	}
	return nil
}

// vvmRefuseWide is departs without the spans vvmSetAside refuses, and its
// refusal lines. A row is flagged when an over row of preFold (the matrix's
// summary.over, shift-folded rows included) or an unmeasurable row
// (vvmUnmeasurable) indexes it, or a flagged band or seam of p sits at its top.
func vvmRefuseWide(p *vvmPair, matrix []map[string]any, preFold []any, departs []vvmSpan) (kept []vvmSpan, refused []string) {
	flaggedTops := map[float64]bool{}
	for _, o := range slices.Concat(preFold, vvmUnmeasurable(matrix)) {
		r, _ := o.(map[string]any)
		if y, ok := vvmTop(vvmOverRow(matrix, r)); ok {
			flaggedTops[y] = true
		}
	}
	for _, o := range slices.Concat(p.Bands, p.Seams) {
		if e, _ := o.(map[string]any); e != nil {
			if y, ok := vvmTop(e); ok {
				flaggedTops[y] = true
			}
		}
	}
	for _, s := range departs {
		wide := ""
		for i, r := range matrix {
			if y, ok := vvmTop(r); s.raw != "whole" && ok && y >= s.top && y <= s.bottom && !flaggedTops[y] {
				wide = fmt.Sprintf("departure-refused: %s %s — covers unflagged row #%d (top %s); declare the flagged rows alone (flow-guard draft-departures) or the span `whole`",
					p.Frame, s.raw, i+1, strconv.FormatFloat(y, 'f', -1, 64))
				break
			}
		}
		if wide != "" {
			refused = append(refused, wide)
		} else {
			kept = append(kept, s)
		}
	}
	return kept, refused
}

// vvmFlaggedKeys is the properties an over row or a band or seam entry is
// flagged on: an over row's `keys`, a band or seam's top-level leaves
// vvmOver flags at tol; a `missing` or `extra` entry adds its status. Never empty
// for a flagged entry, so no declaration covers an entry by naming nothing.
func vvmFlaggedKeys(e map[string]any, tol float64) []string {
	var keys []string
	if st, _ := e["status"].(string); st == "missing" || st == "extra" {
		keys = append(keys, st)
	}
	if k, ok := e["keys"].(string); ok {
		for _, s := range strings.Split(k, ", ") {
			if s != "" {
				keys = append(keys, s)
			}
		}
		return keys
	}
	for k, v := range e {
		if k != "a" && k != "b" && k != "status" && vvmOver(v, tol) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		keys = append(keys, "unknown")
	}
	return keys
}

// vvmUnmeasurable is one `{row, reason: "empty rect"}` entry (row 1-based) per
// matrix row whose `a` or `b` box has a zero or negative width or height — a
// row laid out past the bottom of a short box measures as nothing, and nothing
// is not a match.
func vvmUnmeasurable(matrix []map[string]any) []any {
	var out []any
	for i, r := range matrix {
		for _, side := range []string{"a", "b"} {
			box, _ := r[side].(map[string]any)
			w, okW := box["width"].(float64)
			h, okH := box["height"].(float64)
			if okW && w <= 0 || okH && h <= 0 {
				out = append(out, map[string]any{"row": float64(i + 1), "reason": "empty rect"})
				break
			}
		}
	}
	return out
}

// vvmTop is an entry's frame-side top, else its capture-side one.
func vvmTop(e map[string]any) (float64, bool) {
	for _, side := range []string{"a", "b"} {
		if box, ok := e[side].(map[string]any); ok {
			if t, ok := box["top"].(float64); ok {
				return t, true
			}
		}
	}
	return 0, false
}

// vvmUnion is a then b, each line once.
func vvmUnion(a, b []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, l := range append(append([]string{}, a...), b...) {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

func vvmLines(s string) []string {
	out := []string{}
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// vvmFigures is an over row's own figures (decision over-items-quote-figures):
// per over key other than `unresolved`, the a and b of the matrix row the
// over row indexes (1-based), its top-level key else measured.delta's.
func vvmFigures(matrix []map[string]any, over map[string]any) map[string]map[string]string {
	figures := map[string]map[string]string{}
	row, _ := over["row"].(float64)
	keys, _ := over["keys"].(string)
	i := int(row) - 1
	if i < 0 || i >= len(matrix) {
		return figures
	}
	for _, k := range strings.Split(keys, ", ") {
		if k == "" || k == "unresolved" {
			continue
		}
		v, ok := matrix[i][k].(map[string]any)
		if !ok {
			measured, _ := matrix[i]["measured"].(map[string]any)
			delta, _ := measured["delta"].(map[string]any)
			v, _ = delta[k].(map[string]any)
		}
		a, okA := vvmFigure(v["a"])
		b, okB := vvmFigure(v["b"])
		if okA && okB {
			figures[k] = map[string]string{"a": a, "b": b}
		}
	}
	return figures
}

// vvmFigure formats a number shortest-exact and keeps a string as written.
func vvmFigure(v any) (string, bool) {
	switch t := v.(type) {
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case string:
		return t, true
	}
	return "", false
}

// vvmShiftKeys are the over keys a constant vertical offset alone can raise.
var vvmShiftKeys = []string{"gap", "since_pair", "gap.top", "gap.bottom", "box.top", "box.bottom", "ink.top"}

// vvmFoldShift folds a whole-frame shift into one over row: when more than
// vvmShiftRows paired over rows — or any number of them, when every paired
// matrix row's dy sits inside their 1px window (a uniform offset) — carry only vvmShiftKeys and sit the same dy
// (b.top − a.top, within 1px of each other, beyond tol) from the frame's, a
// constant offset is one defect — a shared bar, a scroll position — not one
// per row. The first of them stays on over, the rest leave it, and the
// returned shift names dy and their count; nil when no such run exists. A row
// over on a colour, a size, a horizontal leaf, or missing, extra or
// unresolved is never folded.
func vvmFoldShift(matrix []map[string]any, over *[]any, tol float64) *vvmShift {
	type cand struct {
		row int
		dy  float64
	}
	var cands []cand
	for _, o := range *over {
		r, _ := o.(map[string]any)
		row, _ := r["row"].(float64)
		keys, _ := r["keys"].(string)
		i := int(row) - 1
		if r["status"] != "paired" || keys == "" || i < 0 || i >= len(matrix) ||
			slices.ContainsFunc(strings.Split(keys, ", "), func(k string) bool { return !slices.Contains(vvmShiftKeys, k) }) {
			continue
		}
		a, _ := matrix[i]["a"].(map[string]any)
		b, _ := matrix[i]["b"].(map[string]any)
		at, okA := a["top"].(float64)
		bt, okB := b["top"].(float64)
		if dy := bt - at; okA && okB && (dy > tol || dy < -tol) {
			cands = append(cands, cand{int(row), dy})
		}
	}
	slices.SortStableFunc(cands, func(x, y cand) int { return cmp.Compare(x.dy, y.dy) })
	lo, hi := 0, 0 // the widest window of dys within 1px of each other
	for i, j := 0, 0; j < len(cands); j++ {
		for cands[j].dy-cands[i].dy > 1 {
			i++
		}
		if j+1-i > hi-lo {
			lo, hi = i, j+1
		}
	}
	if hi == lo {
		return nil
	}
	run := cands[lo:hi]
	uniform := true
	for _, r := range matrix {
		a, _ := r["a"].(map[string]any)
		b, _ := r["b"].(map[string]any)
		at, okA := a["top"].(float64)
		bt, okB := b["top"].(float64)
		if okA && okB && (bt-at < run[0].dy || bt-at > run[len(run)-1].dy) {
			uniform = false
		}
	}
	if hi-lo <= vvmShiftRows && !uniform {
		return nil
	}
	folded := map[int]bool{}
	first := run[0].row
	for _, c := range run {
		folded[c.row] = true
		first = min(first, c.row)
	}
	*over = slices.DeleteFunc(*over, func(o any) bool {
		r, _ := o.(map[string]any)
		row, _ := r["row"].(float64)
		return folded[int(row)] && int(row) != first
	})
	return &vvmShift{Dy: run[len(run)/2].dy, Rows: len(run), Row: first, Uniform: uniform}
}

func vvmExists(p string) bool { _, err := os.Stat(p); return err == nil }

// vvmFlagged keeps the band or seam entries measure-visual-properties'
// tolerances flag: a missing or extra record, or a length delta over
// tol or colour distance over mvpOverColour anywhere inside it.
func vvmFlagged(list any, tol float64) []any {
	out := []any{}
	l, _ := list.([]any)
	for _, e := range l {
		if vvmOver(e, tol) {
			out = append(out, e)
		}
	}
	return out
}

func vvmOver(v any, tol float64) bool {
	switch t := v.(type) {
	case []any:
		for _, e := range t {
			if vvmOver(e, tol) {
				return true
			}
		}
	case map[string]any:
		if s := t["status"]; s == "missing" || s == "extra" {
			return true
		}
		if d, ok := t["abs"].(float64); ok && (d > tol || d < -tol) {
			return true
		}
		if d, ok := t["distance"].(float64); ok && d > mvpOverColour {
			return true
		}
		for k, e := range t {
			if k != "a" && k != "b" && vvmOver(e, tol) {
				return true
			}
		}
	}
	return false
}

// mockupsLines is a `.mockups` map's `<screenshot> <frame id>` lines, less
// its `frame` line, comments and malformed lines.
func mockupsLines(body []byte) [][2]string {
	var out [][2]string
	for _, raw := range strings.Split(string(body), "\n") {
		if f := strings.Fields(raw); len(f) == 2 && f[0] != "frame" && !strings.HasPrefix(f[0], "#") {
			out = append(out, [2]string{f[0], f[1]})
		}
	}
	return out
}

// vvmSlice is a sidecar's body less every pair line whose frame is not in
// frames: `frame`, comment and blank lines stay, so each pair keeps its geometry.
func vvmSlice(body []byte, frames []string) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(string(body), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] != "frame" && !strings.HasPrefix(f[0], "#") && !slices.Contains(frames, f[1]) {
			continue
		}
		b.WriteString(l)
	}
	return b.String()
}
