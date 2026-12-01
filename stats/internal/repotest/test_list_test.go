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
// runner, as a line of their own declaring the mod's directory as its inputs.
func TestTestListRunsTheModTests(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), ".flow/project.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "\n## test\n")
	if !ok {
		t.Fatal(".flow/project.md has no ## test section")
	}
	section, _, _ = strings.Cut(section, "\n```\n")
	want := "# inputs: mods/flow-task-list/\n" +
		"scripts/flow-guard unchanged mods/flow-task-list/ || claude plugin test mods/flow-task-list\n"
	if !strings.Contains(section+"\n", want) {
		t.Errorf("## test fence lacks the flow-task-list suite:\n%s", want)
	}
}

// TestTestListRunsTheSmokeSet pins smoke-is-short-on-the-existing-lines and
// keep-rows-are-arguments-on-the-line: both Go lines of `## test` run under
// -short with the keep list flow-guard smoke-keep prints, and the SPA and mod
// lines carry neither.
func TestTestListRunsTheSmokeSet(t *testing.T) {
	suites := testListCommands(t)
	keep := "keep=$(scripts/flow-guard smoke-keep stats/go.mod=stats/ stats/go.sum=stats/" +
		" scripts/=stats/internal/repotest/ scripts/=stats/internal/setuptest/" +
		" setup.sh=stats/internal/setuptest/ stats/cmd/flow/setup=stats/internal/setuptest/"
	ordered := []string{keep, ") && cd stats && ", `FLOW_SMOKE_KEEP="$keep" GOMAXPROCS=`, " ${FLOW_VERIFY_FULL:+-race} -short -count=1 "}
	for _, name := range []string{"guard-tests", "stats-go"} {
		line, at := suites[name], 0
		for _, part := range ordered {
			i := strings.Index(line[at:], part)
			if i < 0 {
				t.Errorf("## test %s line %q lacks %q after offset %d", name, line, part, at)
				break
			}
			at += i + len(part)
		}
	}
	for _, name := range []string{"stats-spa", "flow-task-list"} {
		if line := suites[name]; line == "" || strings.Contains(line, "smoke-keep") || strings.Contains(line, "-short") {
			t.Errorf("## test %s line %q is missing or carries smoke-keep or -short", name, line)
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
		{"guard-tests", "./internal/guard/...;"},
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
