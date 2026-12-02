package repotest

import (
	"strings"
	"testing"
)

// TestVisualVerifyDispatchesTheVerifier: the visual loop's inspection step
// hands the frames to a fresh visual-verifier subagent, and that dispatch is a
// row of the parent's closed list of dispatch sites.
func TestVisualVerifyDispatchesTheVerifier(t *testing.T) {
	loop := strings.Join(strings.Fields(section(t, "skills/flow/visual-verify.md", "Loop")), " ")
	for _, want := range []string{"role `visual-verifier`", "`visual-verify-<k>`", "flow-guard pair-judge visual-verifier"} {
		if !strings.Contains(loop, want) {
			t.Errorf("skills/flow/visual-verify.md ## Loop lacks %q", want)
		}
	}
	sites := repoText(t, "skills/flow/implement.md")
	if !strings.Contains(sites, "| `visual-verifier` | `visual-verify-<k>` |") {
		t.Error("skills/flow/implement.md Dispatch sites lists no visual-verifier row")
	}
}
