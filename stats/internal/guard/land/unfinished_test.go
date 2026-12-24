package land

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// unfinishedTree writes files (path relative to a fresh worktree → body) and
// returns the worktree and an Env answering findings with the given JSON.
func unfinishedTree(t *testing.T, findings string, files map[string]string) (string, core.Env) {
	t.Helper()
	wt := t.TempDir()
	for p, body := range files {
		full := filepath.Join(wt, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return wt, core.Env{Getenv: func(string) string { return "" }, Dir: wt,
		Findings: func(string) ([]byte, error) { return []byte(findings), nil }}
}

func TestUnfinished(t *testing.T) {
	t.Parallel()
	const plan = ".flow/changes/demo/tasks.md"
	for _, c := range []struct {
		name, findings string
		files          map[string]string
		want           []string // substrings, one per reason; nil is clear
	}{
		{"every task ticked, no finding", `[]`, map[string]string{plan: "- [x] 1 done\n"}, nil},
		{"an unticked task", `[]`, map[string]string{plan: "- [x] 1\n- [ ] 2\n"}, []string{"1 unchecked plan item"}},
		{"an indented step or a quoted box gates nothing", `[]`, map[string]string{plan: "- [x] 1\n  - [ ] step\n    - [ ] quoted\n"}, nil},
		{"a box in a code fence gates nothing, one after it does", `[]`, map[string]string{plan: "- [x] 1. a\n\n```\n- [ ] 2. quoted\n```\n\n- [ ] 3. real\n"}, []string{"1 unchecked plan item"}},
		{"no plan is unfinished", `[]`, nil, []string{"no plan at "}},
		{"an open Important finding", `[{"severity":"Important","status":"open"}]`, map[string]string{plan: "- [x] 1\n"}, []string{"1 open Critical or Important"}},
		{"a bare withdrawn is open", `[{"severity":"critical","status":"withdrawn"}]`, map[string]string{plan: "- [x] 1\n"}, []string{"1 open"}},
		{"fixed, a reasoned withdrawal and an open Minor are closed", `[{"severity":"Critical","status":"fixed"},{"severity":"Important","status":"withdrawn not a defect"},{"severity":"Minor","status":"open"}]`, map[string]string{plan: "- [x] 1\n"}, nil},
		{"a panel report with findings the store lacks", `[]`, map[string]string{plan: "- [x] 1\n", ".flow/changes/demo/panel-report-2-primary.md": "Critical: 0\nImportant: 1\nMinor: 0\n"}, []string{"panel-2-primary reported 1 finding(s)"}},
		{"both invariants at once", `[{"severity":"Important","status":"open"}]`, map[string]string{plan: "- [ ] 1\n"}, []string{"unchecked", "open Critical"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			wt, env := unfinishedTree(t, c.findings, c.files)
			got, err := Unfinished(env, wt, "demo", "")
			if err != nil {
				t.Fatalf("Unfinished: %v", err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("reasons = %q, want %d matching %q", got, len(c.want), c.want)
			}
			for i, w := range c.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("reason %d = %q, want it to contain %q", i, got[i], w)
				}
			}
		})
	}
}

// TestUnfinishedSecondWorktree: a second repository's worktree is judged on
// the canonical worktree's plan.
func TestUnfinishedSecondWorktree(t *testing.T) {
	t.Parallel()
	wt, env := unfinishedTree(t, `[]`, nil)
	canon, _ := unfinishedTree(t, `[]`, map[string]string{".flow/changes/demo/tasks.md": "- [ ] 1\n"})
	got, err := Unfinished(env, wt, "demo", canon)
	if err != nil || len(got) != 1 || !strings.Contains(got[0], canon) {
		t.Fatalf("reasons %q, err %v; want the canonical plan's unchecked item", got, err)
	}
}

// TestUnfinishedReadsFindingsThroughFlow: with no Findings hook the findings
// are the flow CLI's answer for the plan's worktree, and a failed read is an
// error, never clear.
func TestUnfinishedReadsFindingsThroughFlow(t *testing.T) {
	t.Parallel()
	wt, env := unfinishedTree(t, "", map[string]string{".flow/changes/demo/tasks.md": "- [x] 1\n"})
	env.Findings = nil
	key := "flow record findings -change demo -C " + wt
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{key: {Stdout: []byte(`[{"severity":"Critical","status":"open"}]`)}}}
	env.Flow = fx.Flow
	if got, err := Unfinished(env, wt, "demo", ""); err != nil || len(got) != 1 {
		t.Fatalf("reasons %q, err %v; want the open finding", got, err)
	}
	fx.Answers[key] = core.Result{Stderr: []byte("flowd down\n"), Code: 1}
	if got, err := Unfinished(env, wt, "demo", ""); err == nil || !strings.Contains(err.Error(), "flowd down") {
		t.Fatalf("answered %q, err %v; want flow's error", got, err)
	}

	// A second repository's worktree asks the project holding the plan.
	second, _ := unfinishedTree(t, "", nil)
	fx.Answers["flow record findings -change demo -C "+core.ChangeRoot(wt, "demo")] = core.Result{Stdout: []byte(`[{"severity":"Critical","status":"open"}]`)}
	if got, err := Unfinished(env, second, "demo", wt); err != nil || len(got) != 1 {
		t.Fatalf("reasons %q, err %v; want the canonical project's open finding", got, err)
	}
}

func TestUnfinishedCannotTell(t *testing.T) {
	t.Parallel()
	const plan = ".flow/changes/demo/tasks.md"
	for _, c := range []struct {
		name, change, findings string
		findErr                error
	}{
		{"a change name that is not plain", "../x", `[]`, nil},
		{"an unreadable store", "demo", ``, errors.New("connection refused")},
		{"findings that are not an array", "demo", `{}`, nil},
		{"a finding with no string status", "demo", `[{"severity":"Important"}]`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			wt, env := unfinishedTree(t, c.findings, map[string]string{plan: "- [x] 1\n"})
			if c.findErr != nil {
				env.Findings = func(string) ([]byte, error) { return nil, c.findErr }
			}
			if got, err := Unfinished(env, wt, c.change, ""); err == nil {
				t.Fatalf("answered %q, want an error", got)
			}
		})
	}
}

func TestUnrecordedPanelFindings(t *testing.T) {
	t.Parallel()
	const rep = ".flow/changes/demo/panel-report-3-primary.md"
	const two = "Critical: 1\nImportant: 1\nMinor: 0\n"
	for _, c := range []struct {
		name, findings string
		files          map[string]string
		want           int
	}{
		{"no reports", `[]`, nil, 0},
		{"a clean report", `[]`, map[string]string{rep: "Critical: 0\nImportant: 0\nMinor: 0\n"}, 0},
		{"reported more than recorded", `[{"round":3,"slot":"primary","status":"open"}]`, map[string]string{rep: two}, 1},
		{"recorded in full", `[{"round":3,"slot":"primary","status":"open"},{"round":3,"slot":"primary","status":"fixed"}]`, map[string]string{rep: two}, 0},
		{"a key suffix still names the slot", `[{"round":3,"slot":"primary","status":"open"},{"round":3,"slot":"primary","status":"open"}]`, map[string]string{".flow/changes/demo/panel-report-3-primary-retry.md": two}, 0},
		{"only the first count line of a kind counts", `[]`, map[string]string{rep: "Minor: 0\nMinor: 5\n"}, 0},
		{"a report with no count line is skipped", `[]`, map[string]string{rep: "looks fine\n"}, 0},
		{"a not-run slot is skipped", `[]`, map[string]string{rep: "no verbatim report captured — timeout\n"}, 0},
		{"another slot or round does not count", `[{"round":3,"slot":"other","status":"open"},{"round":4,"slot":"primary","status":"open"}]`, map[string]string{rep: two}, 1},
		{"a withdrawn finding still counts", `[{"round":3,"slot":"primary","status":"withdrawn x"},{"round":3,"slot":"primary","status":"superseded"}]`, map[string]string{rep: two}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			wt, _ := unfinishedTree(t, c.findings, c.files)
			got, err := UnrecordedPanelFindings(wt, "demo", []byte(c.findings))
			if err != nil || len(got) != c.want {
				t.Fatalf("reasons %q, err %v; want %d reason(s)", got, err, c.want)
			}
		})
	}
	if _, err := UnrecordedPanelFindings(t.TempDir(), "demo", []byte(`{`)); err == nil {
		t.Fatal("invalid findings JSON gave no error")
	}
}

func TestReadPanelReport(t *testing.T) {
	t.Parallel()
	const counts = "Critical: 0\nImportant: 1\nMinor: 0\n"
	const line = "a.go:3 | Important | [cost] slow | none | none\n"
	slow := PanelFinding{Location: "a.go:3", Severity: "Important", Defect: "[cost] slow"}
	piped := PanelFinding{Location: "repo:a.go:3", Severity: "Important", Defect: "[cost] slow", Reproducer: "cat x | wc -l || true", TaskID: "12"}
	for _, c := range []struct {
		name, file, body string
		want             PanelReport
		err              string
	}{
		{"zero findings", "panel-report-0-test-proof.md", "Critical: 0\nImportant: 0\nMinor: 0\nreport: x\n", PanelReport{Slot: "test-proof"}, ""},
		{"a reproducer with pipes", "panel-report-2-primary.md", counts + "repo:a.go:3 | important | [cost] slow | cat x | wc -l || true | 12\n", PanelReport{Round: 2, Slot: "primary", Findings: []PanelFinding{piped}}, ""},
		{"a suffixed slot, verdicts above, prose after the report line", "panel-report-2-primary-retry.md",
			"verdict: F1 — not fixed — a.go:3 | none\n" + counts + line + "report: x\n" + line, PanelReport{Round: 2, Slot: "primary", Findings: []PanelFinding{slow}}, ""},
		{"fewer lines than declared", "panel-report-0-primary.md", counts, PanelReport{}, "Important: 1 but lists 0"},
		{"more lines than declared", "panel-report-0-primary.md", counts + line + line, PanelReport{}, "Important: 1 but lists 2"},
		{"right total, wrong severity", "panel-report-0-primary.md", counts + "a.go:3 | Minor | x | none | none\n", PanelReport{}, "Important: 1 but lists 0"},
		{"a missing count", "panel-report-0-primary.md", "Important: 1\nMinor: 0\n" + line, PanelReport{}, "Critical"},
		{"a missing field", "panel-report-0-primary.md", counts + "a.go:3 | Important | x | none\n", PanelReport{}, "five fields"},
		{"a pipe with the task left out", "panel-report-0-primary.md", counts + "a.go:3 | Important | x | cat y | wc -l\n", PanelReport{}, "task id or none"},
		{"an empty defect", "panel-report-0-primary.md", counts + "a.go:3 | Important | | none | none\n", PanelReport{}, "empty"},
		{"an unknown slot", "panel-report-0-nobody.md", counts + line, PanelReport{}, "no panel slot"},
		{"another file name", "report.md", counts + line, PanelReport{}, "not named"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), c.file)
			if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := ReadPanelReport(p)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want one naming %q", err, c.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}
