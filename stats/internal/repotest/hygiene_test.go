package repotest

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// integrationAllowList is the only set of test files that may use a real
// database, real git or a spawned process. It grows only with operator
// approval: edit this list and maxIntegrationTests together, never silently.
var integrationAllowList = []string{
	"internal/store/store_integration_test.go",
	"cmd/flowd/wiring_integration_test.go",
	"internal/harvest/endtoend_test.go",
	"internal/setuptest/setup_integration_test.go",
	"internal/guard/gitops/worktree_integration_test.go",
	"internal/guard/integrate/land_integration_test.go",
}

// maxIntegrationTests caps the top-level tests across the allow-listed files;
// it is the current size and is raised only with operator approval.
const maxIntegrationTests = 15

// maxFixtureBytes caps one fixture file under testdata/ or __fixtures__/.
const maxFixtureBytes = 50 * 1024

// guardtestRepoHelpers are the guardtest names that build real git repos.
var guardtestRepoHelpers = []string{"FxGit", "FixtureRepoWithOrigin", "BuildGuard", "RepoShape"}

// bannedTestNames are file-name patterns for historical or ticket-named tests.
var bannedTestNames = []string{"kan-*", "[vV][0-9]*", "*_migration_test.go", "legacy*", "drop_*"}

const (
	pathStoretest = "github.com/tweety53/agents/stats/internal/storetest"
	pathGuardtest = "github.com/tweety53/agents/stats/internal/guard/guardtest"
	pathHTTPTest  = "net/http/httptest"
)

type testFile struct {
	rel    string // slash path under stats/
	file   *ast.File
	tagged bool // carries //go:build integration
	tests  int  // top-level Test* funcs (TestMain excluded)
}

// localNames is the identifiers an import path is bound to in f.
func localNames(f *ast.File, importPath string) []string {
	var names []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != importPath {
			continue
		}
		if imp.Name != nil {
			names = append(names, imp.Name.Name)
		} else {
			names = append(names, path.Base(p))
		}
	}
	return names
}

// selectors is every pkg.Name selector in f where pkg is one of pkgs.
func selectors(f *ast.File, pkgs []string) []*ast.SelectorExpr {
	var out []*ast.SelectorExpr
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && slices.Contains(pkgs, id.Name) {
			out = append(out, sel)
		}
		return true
	})
	return out
}

// isIntegrationTagged reports whether f's //go:build line is satisfied only
// with the integration tag, so //go:build !integration does not count.
// A line that does not parse counts as untagged.
func isIntegrationTagged(f *ast.File) bool {
	for _, cg := range f.Comments {
		if cg.Pos() >= f.Package {
			break
		}
		for _, c := range cg.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				return false
			}
			// Required means unsatisfiable with integration off, even
			// when every other tag is on.
			return !expr.Eval(func(tag string) bool { return tag != "integration" })
		}
	}
	return false
}

func countTests(f *ast.File) int {
	n := 0
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
			continue
		}
		n++
	}
	return n
}

// statsFiles walks stats/ (skipping node_modules) and calls visit per file.
func statsFiles(t *testing.T, visit func(rel string, d fs.DirEntry)) string {
	t.Helper()
	root := filepath.Join(repoRoot(t), "stats")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), d)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestHygienePolicy holds the test suite to the rules in docs/testing-rules.md
// that a file scan can decide. A hit names file:line; fix the test, do not
// loosen the rule.
func TestHygienePolicy(t *testing.T) {
	var files []testFile
	var rels []string
	root := statsFiles(t, func(rel string, d fs.DirEntry) {
		if strings.HasSuffix(rel, "_test.go") {
			rels = append(rels, rel)
		}
	})
	fset := token.NewFileSet()
	for _, rel := range rels {
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, parser.ParseComments)
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		files = append(files, testFile{rel: rel, file: f, tagged: isIntegrationTagged(f), tests: countTests(f)})
	}
	at := func(n ast.Node) string { return fset.Position(n.Pos()).String() }

	allowed := 0
	for _, tf := range files {
		onList := slices.Contains(integrationAllowList, tf.rel)
		if onList {
			allowed += tf.tests
		}
		// A tagged file with no Test* func is a support file (TestMain,
		// helpers) and may use what its tests need.
		support := tf.tagged && !onList && tf.tests == 0
		if onList && !tf.tagged {
			t.Errorf("%s: allow-listed file must carry a //go:build constraint that requires integration", tf.rel)
		}
		if tf.tagged && !onList && tf.tests > 0 {
			t.Errorf("%s: integration-tagged test file is not on the allow-list (grows only with operator approval)", tf.rel)
		}
		if !onList && !support {
			if imp := importSpec(tf.file, pathStoretest); imp != nil {
				t.Errorf("%s: imports storetest outside the integration allow-list", at(imp))
			}
			if imp := importSpec(tf.file, "os/exec"); imp != nil {
				t.Errorf("%s: imports os/exec outside the integration allow-list", at(imp))
			}
			for _, sel := range selectors(tf.file, localNames(tf.file, pathGuardtest)) {
				if slices.Contains(guardtestRepoHelpers, sel.Sel.Name) {
					t.Errorf("%s: guardtest.%s builds a real repo outside the integration allow-list", at(sel), sel.Sel.Name)
				}
			}
			ast.Inspect(tf.file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "RunSibling" {
					t.Errorf("%s: RunSibling spawns a process outside the integration allow-list", at(id))
				}
				return true
			})
		}
		for _, sel := range selectors(tf.file, localNames(tf.file, pathHTTPTest)) {
			switch sel.Sel.Name {
			case "NewServer", "NewTLSServer", "NewUnstartedServer":
				t.Errorf("%s: httptest.%s is banned; use an in-process transport", at(sel), sel.Sel.Name)
			}
		}
		for _, sel := range selectors(tf.file, localNames(tf.file, "time")) {
			if sel.Sel.Name == "Sleep" {
				t.Errorf("%s: time.Sleep is banned in tests; use synctest, a channel handshake or explicit timestamps", at(sel))
			}
		}
		base := path.Base(tf.rel)
		for _, pat := range bannedTestNames {
			if ok, _ := path.Match(pat, base); ok {
				t.Errorf("%s: test file name matches %q; name tests for the behaviour, not a ticket, version or history", tf.rel, pat)
			}
		}
	}
	if allowed > maxIntegrationTests {
		t.Errorf("allow-listed integration files hold %d top-level tests, cap is %d (raised only with operator approval)", allowed, maxIntegrationTests)
	}

	for _, rel := range integrationAllowList {
		if !slices.Contains(rels, rel) {
			t.Errorf("%s: allow-listed file does not exist; update the list", rel)
		}
	}

	statsFiles(t, func(rel string, d fs.DirEntry) {
		inFixtures := slices.Contains(strings.Split(rel, "/"), "testdata") ||
			(strings.HasPrefix(rel, "web/src/") && slices.Contains(strings.Split(rel, "/"), "__fixtures__"))
		if !inFixtures {
			return
		}
		info, err := d.Info()
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			return
		}
		if info.Size() > maxFixtureBytes {
			t.Errorf("%s: fixture is %d bytes, cap is %d; shrink it", rel, info.Size(), maxFixtureBytes)
		}
	})
}

func importSpec(f *ast.File, importPath string) *ast.ImportSpec {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == importPath {
			return imp
		}
	}
	return nil
}

func TestIsIntegrationTagged(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"//go:build integration\n\npackage x\n", true},
		{"//go:build integration && linux\n\npackage x\n", true},
		{"//go:build !integration\n\npackage x\n", false},
		{"//go:build integration || linux\n\npackage x\n", false},
		{"package x\n", false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", tc.src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if got := isIntegrationTagged(f); got != tc.want {
			t.Errorf("isIntegrationTagged(%q) = %v, want %v", tc.src, got, tc.want)
		}
	}
}
