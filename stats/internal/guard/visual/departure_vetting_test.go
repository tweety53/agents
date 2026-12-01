package visual

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// frame-a's heading (frame top 20) sits 4px low in the capture: a band and an
// over row, flagged on gap, gap_above and since_pair.
const vetProps = "# departure frame-a 15-35 gap,gap_above,since_pair "

// TestVvmCauseRefusal pins the closed set of causes an added departure line may give.
func TestVvmCauseRefusal(t *testing.T) {
	t.Parallel()
	ink := []string{"ink.width"}
	for cause, keys := range map[string][]string{
		"font": ink, "sample-data": {"gap"}, "chrome AppHeader": {"gap"}, "chrome tab bar": {"gap"},
		"not-built KAN-1171": {"missing"}, "frame-contradiction drift-header-height": {"box.top"},
	} {
		if why := vvmCauseRefusal(cause, keys); why != "" {
			t.Errorf("%q over %v refused: %s", cause, keys, why)
		}
	}
	for cause, keys := range map[string][]string{
		"font": {"gap"}, "fonts": ink, "heading-lower (design.md decision)": ink, "chrome": {"gap"},
		"not-built": {"missing"}, "not-built soon": {"missing"}, "frame-contradiction": {"gap"},
		"sample-data rows": {"gap"}, "measuring misread": {"gap"}, "chrome App — Header": {"gap"},
	} {
		if vvmCauseRefusal(cause, keys) == "" {
			t.Errorf("%q over %v accepted, want it refused", cause, keys)
		}
	}
}

// TestMeasureVetsAddedDepartureCauses: an added departure line whose cause is
// outside the closed set is refused — printed, not applied, its rows still
// flagged — while one inside it applies, and a free-text line the sidecar
// already carries on the change's base stands as written.
func TestMeasureVetsAddedDepartureCauses(t *testing.T) {
	t.Parallel()
	f := vvmFixture(t, "a.png frame-a\n"+vetProps+"heading-lower\n")
	rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts")
	if rc != 0 || !strings.Contains(stdout, "departure-refused: frame-a 15-35 — cause 'heading-lower' is not one of font,") {
		t.Fatalf("exit %d, stdout %q, stderr %q, want the free-text cause refused", rc, stdout, stderr)
	}
	if q := f.marked(t, "visual-verify"); len(q.Over) == 0 || len(q.Departures) != 0 {
		t.Fatalf("a refused cause set rows aside: %+v", q)
	}

	g := vvmFixture(t, "a.png frame-a\n"+vetProps+"frame-contradiction drift-heading\n")
	guardtest.WriteFile(t, filepath.Join(g.changeRoot, "design.md"), "## Decisions\n\n**ID:** drift-heading\n")
	if rc, stdout, stderr := g.run(t, g.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 || strings.Contains(stdout, "departure-") {
		t.Fatalf("closed-set cause: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	if q := g.marked(t, "visual-verify"); len(q.Over) != 0 || len(q.Departures) == 0 {
		t.Fatalf("a closed-set cause did not apply: %+v", q)
	}

	// A frame-contradiction naming no decision of design.md is refused.
	d := vvmFixture(t, "a.png frame-a\n"+vetProps+"frame-contradiction drift-heading\n")
	if rc, stdout, stderr := d.run(t, d.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 ||
		!strings.Contains(stdout, "departure-refused: frame-a 15-35 — decision 'drift-heading' is no `**ID:**` line of design.md") {
		t.Fatalf("undecided ID: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	if q := d.marked(t, "visual-verify"); len(q.Over) == 0 || len(q.Departures) != 0 {
		t.Fatalf("an undecided ID set rows aside: %+v", q)
	}

	// An unreadable design.md is said, not passed off as a missing decision alone.
	e := vvmFixture(t, "a.png frame-a\n"+vetProps+"frame-contradiction drift-heading\n")
	if err := os.Remove(filepath.Join(e.changeRoot, "design.md")); err != nil {
		t.Fatal(err)
	}
	guardtest.Mkdir(t, filepath.Join(e.changeRoot, "design.md"))
	if rc, stdout, stderr := e.run(t, e.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 ||
		!strings.Contains(stdout, "departure-design: cannot read design.md: ") {
		t.Fatalf("unreadable design.md: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}

	// On the base: committed and reachable from origin/main.
	h := vvmFixture(t, "a.png frame-a\n"+vetProps+"heading-lower\n")
	guardtest.GitRun(t, h.wt, "init", "-q")
	guardtest.GitRun(t, h.wt, "add", "-A")
	guardtest.GitRun(t, h.wt, "commit", "-q", "-m", "base")
	guardtest.GitRun(t, h.wt, "update-ref", "refs/remotes/origin/main", "HEAD")
	if rc, stdout, stderr := h.run(t, h.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 || strings.Contains(stdout, "departure-refused") {
		t.Fatalf("base line: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	if q := h.marked(t, "visual-verify"); len(q.Over) != 0 || len(q.Departures) == 0 {
		t.Fatalf("a free-text line on the base did not apply: %+v", q)
	}
}

// TestMeasureSaysWhenItCannotReadTheBase: a checkout whose base measure cannot
// resolve prints departure-base, since every line it then vets may be one the
// base carries; a base that simply lacks the sidecar prints nothing.
func TestMeasureSaysWhenItCannotReadTheBase(t *testing.T) {
	t.Parallel()
	f := vvmFixture(t, "a.png frame-a\n"+vetProps+"sample-data\n")
	guardtest.GitRun(t, f.wt, "init", "-q", "-b", "work")
	guardtest.GitRun(t, f.wt, "add", "-A")
	guardtest.GitRun(t, f.wt, "commit", "-q", "-m", "no base")
	rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts")
	if rc != 0 || !strings.Contains(stdout, "departure-base: ") || !strings.Contains(stdout, " — no base resolved; every # departure line counts as added") {
		t.Fatalf("no base: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}

	g := vvmFixture(t, "a.png frame-a\n"+vetProps+"sample-data\n")
	guardtest.GitRun(t, g.wt, "init", "-q", "-b", "main")
	guardtest.GitRun(t, g.wt, "commit", "-q", "--allow-empty", "-m", "base")
	if rc, stdout, stderr := g.run(t, g.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 || strings.Contains(stdout, "departure-base") {
		t.Fatalf("sidecar absent at base: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
}

// TestMeasureHoldsDepartureGroupsForTheDesigner: with a design repo declared,
// an added departure applies only once the clone's departure-verdicts.txt
// rules its exact line (frame, span, properties and cause) `accept`; with no
// verdict, or `defect` or `stale`, it is printed and its rows stay flagged.
func TestMeasureHoldsDepartureGroupsForTheDesigner(t *testing.T) {
	t.Parallel()
	for verdict, want := range map[string]string{
		"":       "departure-unjudged: frame-a 15-35 gap,gap_above,since_pair sample-data — ",
		"defect": "departure-ruled: frame-a 15-35 gap,gap_above,since_pair sample-data — defect — ",
		"stale":  "departure-ruled: frame-a 15-35 gap,gap_above,since_pair sample-data — stale — ",
		"accept": "departure-accepted: frame-a 15-35 gap,gap_above,since_pair sample-data — ",
	} {
		f := vvmFixture(t, "a.png frame-a\n"+vetProps+"sample-data\n")
		clone := filepath.Join(filepath.Dir(f.wt), "design")
		guardtest.WriteFile(t, filepath.Join(f.wt, ".flow/project.md"),
			"# project\n\n"+vvpSect(t, "| `mockups` | `design/frames` |\n| `design repo` | `"+clone+" git@example.com:design.git` |\n"))
		// A ruling binds its exact line: another frame's, another span's or
		// another cause's accept leaves this one unjudged.
		body := "accept frame-b 15-35 gap,gap_above,since_pair sample-data\n" +
			"accept frame-a 10-35 gap,gap_above,since_pair sample-data\n" +
			"accept frame-a 15-35 gap,gap_above,since_pair chrome AppHeader\n"
		if verdict != "" {
			body += verdict + " frame-a 15-35 gap,gap_above,since_pair  sample-data\n"
		}
		guardtest.WriteFile(t, filepath.Join(clone, vvmVerdictsFile), body)
		rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts")
		if rc != 0 || !strings.Contains(stdout, want+filepath.Join(f.changeRoot, "visual-verification", "a.png")) {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q, want %q and the composite", verdict, rc, stdout, stderr, want)
		}
		q := f.marked(t, "visual-verify")
		if applied := len(q.Over) == 0 && len(q.Departures) > 0; applied != (verdict == "accept") {
			t.Fatalf("%q: applied %v: %+v", verdict, applied, q)
		}
	}
}

// TestMeasureSaysWhenItCannotReadTheVerdicts: a declared design repo clone that
// is not there, or a verdicts file it cannot read, prints departure-verdicts;
// a clone with no verdicts file yet prints nothing of it.
func TestMeasureSaysWhenItCannotReadTheVerdicts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		setup func(t *testing.T, clone string)
		want  string
	}{
		"missing clone": {func(*testing.T, string) {}, "departure-verdicts: design repo clone "},
		"unreadable":    {func(t *testing.T, clone string) { guardtest.Mkdir(t, filepath.Join(clone, vvmVerdictsFile)) }, "departure-verdicts: cannot read " + vvmVerdictsFile + ": "},
		"no file yet":   {func(t *testing.T, clone string) { guardtest.Mkdir(t, clone) }, ""},
	} {
		f := vvmFixture(t, "a.png frame-a\n"+vetProps+"sample-data\n")
		clone := filepath.Join(filepath.Dir(f.wt), "design")
		guardtest.WriteFile(t, filepath.Join(f.wt, ".flow/project.md"),
			"# project\n\n"+vvpSect(t, "| `mockups` | `design/frames` |\n| `design repo` | `"+clone+" git@example.com:design.git` |\n"))
		c.setup(t, clone)
		rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts")
		if said := strings.Contains(stdout, "departure-verdicts:"); rc != 0 || said != (c.want != "") || !strings.Contains(stdout, c.want) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q, want %q", name, rc, stdout, stderr, c.want)
		}
	}
}

// TestDraftDeparturesRefusesCauseOutsideClosedSet: draft-departures drafts
// only causes measure would apply, and under `font` only ink.width-alone rows.
func TestDraftDeparturesRefusesCauseOutsideClosedSet(t *testing.T) {
	t.Parallel()
	f := vvmFixture(t, "a.png frame-a\n")
	if rc, stdout, stderr := f.run(t, f.wt, "demo", "visual-verify", "tests/visual/app.spec.ts"); rc != 0 {
		t.Fatalf("measure: exit %d, stdout %q, stderr %q", rc, stdout, stderr)
	}
	draft := func(cause ...string) (int, string, string) {
		var out, errb bytes.Buffer
		rc := core.Registry["draft-departures"](append([]string{".superpowers/sdd/visual-manifest-visual-verify.json"}, cause...),
			core.Env{Getenv: os.Getenv, Dir: f.wt}, &out, &errb)
		return rc, out.String(), errb.String()
	}
	if rc, out, errb := draft("heading-lower"); rc != 2 || out != "" || !strings.Contains(errb, "is not one of") {
		t.Fatalf("free-text cause: exit %d, stdout %q, stderr %q, want exit 2", rc, out, errb)
	}
	if rc, out, errb := draft("chrome", "AppHeader"); rc != 0 || !strings.HasSuffix(strings.TrimSpace(out), " chrome AppHeader") {
		t.Fatalf("chrome: exit %d, stdout %q, stderr %q", rc, out, errb)
	}
	if rc, out, errb := draft("font"); rc != 0 || out != "" {
		t.Fatalf("font over a gap-flagged row: exit %d, stdout %q, stderr %q, want nothing drafted", rc, out, errb)
	}
}
