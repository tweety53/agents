// Package smoke splits a package's tests between the default test list and
// the full suite.
//
// A heavy mark is smoke.Heavy(t) as the first statement of a top-level test:
// the test steps aside in a -short run unless the run names its tests with
// -run or FLOW_VERIFY_FULL is set. A core tag is "// smoke: core — <capability>" as the
// last line of the comment above a test that carries no heavy mark: it keeps
// that test in every default run. The rubric for both, and the list that runs
// them, are .flow/project.md's ## test.
package smoke

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

var (
	shortRun = testing.Short
	runFlag  = func() string {
		if f := flag.Lookup("test.run"); f != nil {
			return f.Value.String()
		}
		return ""
	}
	getenv = os.Getenv
)

// Heavy skips the calling test in a -short run that neither selects tests
// with -run nor sets FLOW_VERIFY_FULL.
func Heavy(t testing.TB) {
	t.Helper()
	_, file, _, _ := runtime.Caller(1)
	if !shortRun() || runFlag() != "" || getenv("FLOW_VERIFY_FULL") != "" {
		return
	}
	t.Skip("smoke: heavy test skipped in a -short run: " + repoRel(file))
}

// repoRel is file as a repository-relative path: the module is stats/.
func repoRel(file string) string {
	_, self, _, _ := runtime.Caller(0)
	rel, err := filepath.Rel(filepath.Dir(filepath.Dir(filepath.Dir(self))), file)
	if err != nil {
		return file
	}
	return "stats/" + filepath.ToSlash(rel)
}
