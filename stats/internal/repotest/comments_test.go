package repotest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var numberedRef = regexp.MustCompile(`\b(?:(?i:kan)-\d+|F\d+|(?i:tasks?|pass(?:es)?|rounds?)[ -]\d+)\b`)

// commentRefs returns the numbered references in one comment group. It reads the raw text because
// ast.CommentGroup.Text drops directive-style lines.
func commentRefs(g *ast.CommentGroup) []string {
	var text []string
	for _, c := range g.List {
		s, block := strings.CutPrefix(c.Text, "/*")
		if block {
			s = strings.TrimSuffix(s, "*/")
		} else {
			s = strings.TrimPrefix(s, "//")
		}
		text = append(text, strings.Fields(s)...)
	}
	return numberedRef.FindAllString(strings.Join(text, " "), -1)
}

func TestCommentRefs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, comment string
		want          []string
	}{
		{"ticket in any case", "// KAN-12, kan-3 and Kan-4", []string{"KAN-12", "kan-3", "Kan-4"}},
		{"finding id", "// fixes F12", []string{"F12"}},
		{"singular", "// task 1, pass 2, round 3", []string{"task 1", "pass 2", "round 3"}},
		{"plural", "// tasks 1, 2; passes 3; rounds 4", []string{"tasks 1", "passes 3", "rounds 4"}},
		{"hyphen", "// task-13 and round-2", []string{"task-13", "round-2"}},
		{"letter case", "// Task 1, PASS 2", []string{"Task 1", "PASS 2"}},
		{"wrapped number", "// see task\n// 7", []string{"task 7"}},
		{"wrapped in a block comment", "/* round\n\t4 */", []string{"round 4"}},
		{"directive-style line", "//nolint:errcheck // KAN-9", []string{"KAN-9"}},
		{"placeholders", "// F<n>, task-<id>, panel-<round>-<slot>, KAN-<number>", nil},
		{"look-alikes", "// f1, UTF8, 0xF1, subtask 2, a plain round", nil},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n\n"+tc.comment+"\n", parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := commentRefs(f.Comments[0]); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestNoNumberedReferencesInComments: no Go comment under stats/ cites a ticket, finding, task,
// pass or round by number; a format is written with a placeholder.
func TestNoNumberedReferencesInComments(t *testing.T) {
	t.Parallel()
	var files []string
	root := statsFiles(t, func(rel string, _ fs.DirEntry) {
		if strings.HasSuffix(rel, ".go") {
			files = append(files, rel)
		}
	})
	if len(files) == 0 {
		t.Fatal("no .go file scanned")
	}
	for _, rel := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range f.Comments {
			for _, m := range commentRefs(g) {
				t.Errorf("stats/%s:%d: %s", rel, fset.Position(g.Pos()).Line, m)
			}
		}
	}
}
