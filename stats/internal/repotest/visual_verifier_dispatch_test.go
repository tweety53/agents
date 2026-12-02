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
	// The verifier's prompt list: what the wire-contract and frozen-frame checks need.
	i := strings.Index(loop, "Its prompt carries")
	if i < 0 {
		t.Fatal("visual-verify.md ## Loop lacks the verifier's \"Its prompt carries\" list")
	}
	prompt, _, _ := strings.Cut(loop[i:], ". ")
	for _, want := range []string{"the worktree path", "the merge base", "the app URL", "the two agent-baseline sentences", "the report-tersely line"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("visual-verify.md's verifier prompt list lacks %q", want)
		}
	}
	sites := repoText(t, "skills/flow/implement.md")
	if !strings.Contains(sites, "| `visual-verifier` | `visual-verify-<k>` |") {
		t.Error("skills/flow/implement.md Dispatch sites lists no visual-verifier row")
	}
}

// TestVisualVerifyCaptureFailureIsNeverAPass: the loop's capture step stops on
// a failed, hung or empty capture and never lets it reach a pass, and the
// verdict step records pass only with every expected view captured.
func TestVisualVerifyCaptureFailureIsNeverAPass(t *testing.T) {
	loop := strings.Join(strings.Fields(section(t, "skills/flow/visual-verify.md", "Loop")), " ")
	for _, want := range []string{"10-minute timeout", "process group", "never a pass", "every expected view captured"} {
		if !strings.Contains(loop, want) {
			t.Errorf("skills/flow/visual-verify.md ## Loop lacks %q", want)
		}
	}
}
