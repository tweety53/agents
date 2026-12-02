package repotest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTestListRunsTheGuardPackageOnce pins kan-1038's f9-guard-once: the
// guard package runs once per verify, in the guard line's go test (under
// -race only in the full suite, kan-1124), and the module Go line of
// .flow/project.md filters it out of the module's package list rather than
// running the bare ./... pattern.
func TestTestListRunsTheGuardPackageOnce(t *testing.T) {
	suites := testListCommands(t)
	if g := suites["guard-tests"]; !strings.Contains(g, "go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 ./internal/guard/...") {
		t.Errorf("## test guard line %q does not run go test -short over ./internal/guard/...", g)
	}
	goLine := suites["stats-go"]
	if !strings.Contains(goLine, "$(go list ./... | grep -v -e '/internal/guard$' -e '/internal/guard/')") || strings.Contains(goLine, "go test ./...") {
		t.Errorf("## test Go line %q does not draw its packages from go list with /internal/guard and its subpackages filtered out", goLine)
	}
}

// TestTestListRunsTheModTests pins the kan-1104 self-review's F12: the
// `flow-task-list` mod's tests run in the `## test` list, on the harness's own
// runner, as a line of their own.
func TestTestListRunsTheModTests(t *testing.T) {
	if line := testListCommands(t)["flow-task-list"]; line != "claude plugin test mods/flow-task-list" {
		t.Errorf("## test flow-task-list line is %q, want %q", line, "claude plugin test mods/flow-task-list")
	}
}

// TestTestListRunsTheSmokeSet pins smoke-is-short-on-the-existing-lines: both
// Go lines of `## test` run under -short, and the SPA and mod lines do not.
func TestTestListRunsTheSmokeSet(t *testing.T) {
	suites := testListCommands(t)
	for _, name := range []string{"guard-tests", "stats-go"} {
		if line := suites[name]; !strings.Contains(line, " -short -count=1 ") {
			t.Errorf("## test %s line %q does not run -short", name, line)
		}
	}
	for _, name := range []string{"stats-spa", "flow-task-list"} {
		if line := suites[name]; line == "" || strings.Contains(line, "-short") {
			t.Errorf("## test %s line %q is missing or carries -short", name, line)
		}
	}
}

// TestTestListRacesOnlyUnderFull pins kan-1124's race-full-only-switch: both
// Go lines of `## test` run -race only when run-verify-list -full exports
// FLOW_VERIFY_FULL, so a default verify never pays for the race detector.
func TestTestListRacesOnlyUnderFull(t *testing.T) {
	suites := testListCommands(t)
	for _, name := range []string{"guard-tests", "stats-go"} {
		line := suites[name]
		if !strings.Contains(line, "go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 ") {
			t.Errorf("## test %s line %q does not run go test ${FLOW_VERIFY_FULL:+-race} -short -count=1", name, line)
		}
		if strings.Contains(line, " -race ") {
			t.Errorf("## test %s line %q runs -race on a default verify", name, line)
		}
	}
}

// testListCommands maps each command line of .flow/project.md's `## test`
// fence to a name by what it runs: guard-tests (the guard packages),
// stats-go (the rest of the module), stats-spa and flow-task-list.
func testListCommands(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".flow/project.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "\n## test\n")
	if !ok {
		t.Fatal(".flow/project.md has no ## test section")
	}
	section, _, _ = strings.Cut(section, "\n```\n")
	marks := []struct{ name, mark string }{
		{"guard-tests", " ./internal/guard/..."},
		{"stats-go", "$(go list ./..."},
		{"stats-spa", "npm test"},
		{"flow-task-list", "claude plugin test"},
	}
	suites := map[string]string{}
	for _, l := range strings.Split(section, "\n") {
		for _, m := range marks {
			if !strings.HasPrefix(l, "#") && strings.Contains(l, m.mark) {
				suites[m.name] = l
			}
		}
	}
	return suites
}
