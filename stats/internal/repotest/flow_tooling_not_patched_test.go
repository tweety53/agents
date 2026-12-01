package repotest

// TestFlowToolingIsNeverPatchedMidRun pins that a run blocked by the flow
// tooling stops and reports BLOCKED: no skill or contract keeps the retired
// mid-run pipeline-fix loop, the self-review pass lands nothing, and the
// retired /flow-plan skill is gone.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlowToolingIsNeverPatchedMidRun(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	for rel, body := range readTree(t, root, []string{"skills", "docs", "CLAUDE.md", "README.md", "templates", ".flow"}, ".md") {
		text := strings.Join(strings.Fields(body), " ")
		for _, banned := range []string{"pipeline-defects.md", "flow-guard pipeline-fix", "Pipeline defects found mid-run", "flow-guard check-loop-dispatch", "repairs itself mid-run", "fixes-made-mid-run", "land by themselves", "landed without asking"} {
			if strings.Contains(text, banned) {
				t.Errorf("%s still names %q", rel, banned)
			}
		}
	}
	if want := "**The flow tooling is never patched mid-run.**"; !strings.Contains(repoText(t, "skills/flow-contracts/core.md"), want) {
		t.Errorf("skills/flow-contracts/core.md lacks %q", want)
	}
	if want := "**The pass is read-only and filing-only.**"; !strings.Contains(repoText(t, "skills/flow-self-review/SKILL.md"), want) {
		t.Errorf("skills/flow-self-review/SKILL.md lacks %q", want)
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "flow-plan")); err == nil {
		t.Error("skills/flow-plan still exists")
	}
}
