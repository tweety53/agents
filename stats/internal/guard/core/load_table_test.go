package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPhaseLoadTableMatchesTheTree: skills/README.md's **Phase load table** names only files that
// exist.
func TestPhaseLoadTableMatchesTheTree(t *testing.T) {
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "skills/README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(b), "\n## Phase load table\n")
	if !ok {
		t.Fatal("skills/README.md: no ## Phase load table section")
	}
	if i := strings.Index(table, "\n## "); i >= 0 {
		table = table[:i]
	}
	for _, m := range regexp.MustCompile("`(skills/[a-z0-9/-]+\\.md)`").FindAllStringSubmatch(table, -1) {
		if _, err := os.Stat(filepath.Join(root, m[1])); err != nil {
			t.Errorf("Phase load table names %s, which does not exist", m[1])
		}
	}
}
