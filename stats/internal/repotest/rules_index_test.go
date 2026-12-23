package repotest

import (
	"path/filepath"
	"regexp"
	"testing"
)

// baselineBytesCeiling bounds the text every session's prompt carries; raise it only together with
// a reason the rules must grow.
const baselineBytesCeiling = 2000

// TestAgentBaselineStandsAlone: rules/agent-baseline.md is the only rules file, points to no other
// one and stays small.
func TestAgentBaselineStandsAlone(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(repoRoot(t), "rules", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Errorf("rules/ holds %q, want only agent-baseline.md", files)
	}
	baseline := repoText(t, "rules/agent-baseline.md")
	if len(baseline) > baselineBytesCeiling {
		t.Errorf("rules/agent-baseline.md is %d bytes, over the %d-byte ceiling", len(baseline), baselineBytesCeiling)
	}
	if m := regexp.MustCompile(`rules/[\w-]+|[\w-]+\.mdc?\b`).FindString(baseline); m != "" {
		t.Errorf("rules/agent-baseline.md points to %s; it must state its rules itself", m)
	}
}
