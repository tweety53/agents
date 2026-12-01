package visual

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// TestDraftDeparturesDraftsPerRowSpans: draft-departures turns a measure
// manifest's flagged rows into one `# departure` line per row top, and those
// lines, pasted into the sidecar, set every flagged entry aside.
func TestDraftDeparturesDraftsPerRowSpans(t *testing.T) {
	t.Parallel()
	f := vvmFixture(t, "a.png frame-a\n")
	if rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 {
		t.Fatalf("measure: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	var out, errb bytes.Buffer
	rc := core.Registry["draft-departures"]([]string{".superpowers/sdd/visual-manifest-visual-verify.json", "sample-data"},
		core.Env{Getenv: os.Getenv, Dir: f.wt}, &out, &errb)
	if rc != 0 {
		t.Fatalf("draft: exit %d, stderr %q", rc, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "# departure frame-a 20-20 ") || !strings.HasSuffix(lines[0], " sample-data") {
		t.Fatalf("drafted %q, want one line spanning the heading's top alone", out.String())
	}
	g := vvmFixture(t, "a.png frame-a\n"+out.String())
	if rc, stdout, stderr := g.run(t, g.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 || strings.Contains(stdout, "departure-refused") {
		t.Fatalf("drafted lines: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	if q := g.marked(t, "visual-verify"); len(q.Bands)+len(q.Seams)+len(q.Over) != 0 || len(q.Departures) == 0 {
		t.Fatalf("drafted lines left rows flagged: %+v", q)
	}
	var e2 bytes.Buffer
	if rc := core.Registry["draft-departures"]([]string{"absent.json", "x"}, core.Env{Getenv: os.Getenv, Dir: f.wt}, &out, &e2); rc != 2 {
		t.Fatalf("absent manifest: exit %d, want 2", rc)
	}
}

// TestVisualVerifyPassMeasureRefusesWholeFrameDeparture: a departure span
// covering an unflagged row is refused — printed and not applied, so the
// flagged row under it stays flagged — unless the span is `whole`.
func TestVisualVerifyPassMeasureRefusesWholeFrameDeparture(t *testing.T) {
	t.Parallel()
	const props = " gap,gap_above,since_pair,box.top,ink.top chrome AppHeader\n"
	f := vvmFixture(t, "a.png frame-a\n# departure frame-a 0-300"+props)
	rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts")
	if rc != 0 || !strings.Contains(stdout, "departure-refused: frame-a 0-300 — covers unflagged row #") {
		t.Fatalf("exit %d, stdout %q, stderr %q, want the whole-frame span refused", rc, stdout, stderr)
	}
	if q := f.marked(t, "visual-verify"); len(q.Over) == 0 || len(q.Departures) != 0 {
		t.Fatalf("a refused span set rows aside: %+v", q)
	}
	g := vvmFixture(t, "a.png frame-a\n# departure frame-a whole"+props)
	if rc, stdout, stderr := g.run(t, g.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 || strings.Contains(stdout, "departure-refused") {
		t.Fatalf("whole: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	if q := g.marked(t, "visual-verify"); len(q.Over) != 0 || len(q.Departures) == 0 {
		t.Fatalf("the `whole` override did not apply: %+v", q)
	}
}

// TestDraftedBandLineIsNotRefused: a band flagged at the top of a matrix row
// no over entry flags is drafted, and the drafted one-row line sets the band
// aside rather than being refused as wider than its flagged rows.
func TestDraftedBandLineIsNotRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	band := func() map[string]any {
		return map[string]any{"a": map[string]any{"top": 50.0}, "gap_above": map[string]any{"abs": 6.0}}
	}
	m := ManifestOut{Pairs: []vvmPair{{Frame: "F", Bands: []any{band()}, Seams: []any{}, Over: []any{}}}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if rc := core.Registry["draft-departures"]([]string{"m.json", "sample-data"}, core.Env{Getenv: os.Getenv, Dir: dir}, &out, &errb); rc != 0 {
		t.Fatalf("draft: exit %d, stderr %q", rc, errb.String())
	}
	if got := out.String(); got != "# departure F 50-50 gap_above sample-data\n" {
		t.Fatalf("drafted %q", got)
	}
	p := vvmPair{Frame: "F", Bands: []any{band()}, Seams: []any{}, Over: []any{}}
	matrix := []map[string]any{{"a": map[string]any{"top": 50.0}}, {"a": map[string]any{"top": 90.0}}}
	if refused := vvmSetAside(&p, matrix, nil, out.Bytes(), vvmVetting{}, "visual-verify", 1); len(refused) != 0 || len(p.Bands) != 0 || len(p.Departures) != 1 {
		t.Fatalf("refused %q, bands %v, departures %v; want the band set aside", refused, p.Bands, p.Departures)
	}
}

// TestRefuseWideCountsEveryFlaggedRow: a one-row span over a row flagged only
// as shift-folded (in preFold, not p.Over), only by a seam, or only as
// unmeasurable is not refused.
func TestRefuseWideCountsEveryFlaggedRow(t *testing.T) {
	t.Parallel()
	box := func(top, h float64) map[string]any { return map[string]any{"top": top, "width": 10.0, "height": h} }
	row := func(top float64) map[string]any { return map[string]any{"a": box(top, 10), "b": box(top, 10)} }
	span := []vvmSpan{{top: 50, bottom: 50, raw: "50-50"}}
	for name, tc := range map[string]struct {
		p       vvmPair
		matrix  []map[string]any
		preFold []any
	}{
		"shift-folded": {vvmPair{Frame: "F"}, []map[string]any{row(50), row(90)}, []any{map[string]any{"row": 1.0}}},
		"seam":         {vvmPair{Frame: "F", Seams: []any{map[string]any{"a": box(50, 1)}}}, []map[string]any{row(50), row(90)}, nil},
		"unmeasurable": {vvmPair{Frame: "F"}, []map[string]any{{"a": box(50, 0), "b": box(50, 10)}, row(90)}, nil},
	} {
		if kept, refused := vvmRefuseWide(&tc.p, tc.matrix, tc.preFold, span); len(refused) != 0 || len(kept) != 1 {
			t.Errorf("%s: refused %q, want the one-row span kept", name, refused)
		}
	}
}
