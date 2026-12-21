package repotest

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
)

// The drift checks: each pins one index or table against the files or code it names, so a file,
// role, guard or stage key added or removed on one side cannot leave the other stale.

// readTree returns every file under root's dirs whose name ends in one of exts, keyed by its
// repository-relative path; a missing dir holds none.
func readTree(t *testing.T, root string, dirs []string, exts ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if e.IsDir() {
				if n := e.Name(); n == "node_modules" || n == "dist" || n == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !slices.ContainsFunc(exts, func(x string) bool { return strings.HasSuffix(p, x) }) {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			out[rel] = string(b)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// slashCommand is a `/flow…` slash command in prose: preceded by nothing a path segment carries.
var slashCommand = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./~-])/(flow(?:-[a-z]+)*)`)

// TestNoStaleSlashCommand: every `/flow…` command the instruction files name is a skill of
// skills/ with a SKILL.md, so a retired command (`/flow-status`, `/flow-fast`) is never offered.
func TestNoStaleSlashCommand(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	seen := 0
	for rel, body := range readTree(t, root, []string{"skills", "rules", ".flow", "CLAUDE.md", "README.md"}, ".md", ".mdc", ".tsx", ".ts") {
		for _, m := range slashCommand.FindAllStringSubmatch(body, -1) {
			seen++
			if m[1] == "flow-contracts" {
				t.Errorf("%s names /flow-contracts as a command; it is a contracts directory", rel)
				continue
			}
			if _, err := os.Stat(filepath.Join(root, "skills", m[1], "SKILL.md")); err != nil {
				t.Errorf("%s names /%s, no skill of skills/", rel, m[1])
			}
		}
	}
	if seen == 0 {
		t.Fatal("no /flow command found: the scan is broken")
	}
}

// TestEveryPolicyRoleHasACaller: every role of modelpolicy.Roles is dispatched somewhere — a skill's `Role: <id>` line or
// `pair-judge <id>` call, or the id as a string literal in a guard — so a role nothing dispatches
// is retired rather than left in the policy.
func TestEveryPolicyRoleHasACaller(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	var corpus strings.Builder
	for rel, body := range readTree(t, root, []string{"skills", "rules"}, ".md", ".mdc") {
		if rel != "skills/flow-contracts/model-policy.md" {
			corpus.WriteString(body)
		}
	}
	text := corpus.String()
	var code strings.Builder
	for rel, body := range readTree(t, root, []string{"stats/internal/guard"}, ".go") {
		if !strings.HasSuffix(rel, "_test.go") {
			code.WriteString(body)
		}
	}
	for _, e := range modelpolicy.Roles {
		id := e.Role
		called := regexp.MustCompile(`(?:Role: |pair-judge )`+regexp.QuoteMeta(id)+`(?:[^a-z0-9-]|$)`).MatchString(text) ||
			strings.Contains(code.String(), `"`+id+`"`)
		if !called {
			t.Errorf("role %s has no caller: no skill names `Role: %s` or `pair-judge %s`, and no guard names it", id, id, id)
		}
	}
}

// registryKey is a guard's registration: `Registry["<name>"] = `.
var registryKey = regexp.MustCompile(`Registry\["([a-z0-9-]+)"\] = `)

// TestEveryRegisteredGuardIsInvoked: every guard.Registry key is run from somewhere — a
// `flow-guard <name>` (or `flow-guard-hook <name>`) call in skills/, commands-claude/ or stats/cmd/ — so a guard nothing calls
// is retired rather than kept.
func TestEveryRegisteredGuardIsInvoked(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	var text strings.Builder
	for _, body := range readTree(t, root, []string{"skills", "commands-claude", "stats/cmd"}, ".md", ".mdc", ".sh", ".json", ".go") {
		text.WriteString(body)
	}
	goFiles := readTree(t, root, []string{"stats/internal", "stats/cmd"}, ".go")
	registered := map[string]string{}
	for rel, body := range goFiles {
		if strings.HasPrefix(rel, "stats/internal/guard/") && !strings.HasSuffix(rel, "_test.go") {
			for _, m := range registryKey.FindAllStringSubmatch(body, -1) {
				registered[m[1]] = rel
			}
		}
	}
	if len(registered) == 0 {
		t.Fatal("no guard.Registry key found: the scan is broken")
	}
	for name, home := range registered {
		if regexp.MustCompile(`flow-guard(?:-hook)? ` + regexp.QuoteMeta(name) + `(?:[^a-z0-9-]|$)`).MatchString(text.String()) {
			continue
		}
		t.Errorf("guard %s (%s) is registered and never invoked", name, home)

	}
}

// TestPlanStageSavesThePlan pins that the plan stage keeps tasks.md in flowd
// before it ends: the dashboard's task list falls back to that copy when a
// live change's worktree loses .flow/changes/<name>/.
func TestPlanStageSavesThePlan(t *testing.T) {
	t.Parallel()
	body := repoText(t, "skills/flow/plan.md")
	save := strings.Index(body, "flow change save -C <abs-worktree> <name>")
	end := strings.Index(body, "flow stage end -command '/flow' -stage flow.plan")
	if save < 0 || end < 0 || save > end {
		t.Errorf("skills/flow/plan.md: want `flow change save -C <abs-worktree> <name>` before the flow.plan stage end (save at %d, end at %d)", save, end)
	}
}
