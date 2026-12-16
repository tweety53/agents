package repotest

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
)

var (
	// A Role line a skill names, as a line of its own or quoted: `Role: <id>`.
	roleLine = regexp.MustCompile("(?m)(?:^|`)Role: ([^`<\\s][^`\\n]*?)(?:`|$)")
)

// TestEveryRoleLineIsAPolicyRow: every `Role: <id>` line a skill names is a
// role of modelpolicy.Roles,
// so no dispatch template carries a role the policy does not know.
func TestEveryRoleLineIsAPolicyRow(t *testing.T) {
	root := repoRoot(t)
	roles := map[string]bool{}
	for _, e := range modelpolicy.Roles {
		roles[e.Role] = true
	}
	seen := 0
	err := filepath.WalkDir(filepath.Join(root, "skills"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range roleLine.FindAllStringSubmatch(string(body), -1) {
			seen++
			if !roles[m[1]] {
				rel, _ := filepath.Rel(root, p)
				t.Errorf("%s names `Role: %s`, no role of modelpolicy.Roles", rel, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no `Role:` line found under skills/")
	}
}
