package guard

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// registryKeys is every guard name flow-guard answers. The guards live in
// guard's subpackages, each registering its own from init(); guard imports
// every one of them, so a subpackage this package stops importing — or a
// registration lost in a move — drops its names from guard.Registry and
// fails here.
var registryKeys = []string{
	"check-visual-trigger",
	"hook",
	"integrate-change", "kickoff-worktree",
	"older-file",
	"pair-judge",
	"plan-check", "prepare-workspace", "project-get",
	"render-frames", "resolve-base-branch",
	"review-decide", "review-diff",
	"run-verify-list", "stop-worktree-processes",
	"visual-verdict",
	"workspace", "workspace-remove",
}

func TestRegistryKeySet(t *testing.T) {
	t.Parallel()
	got := slices.Sorted(maps.Keys(Registry))
	if !slices.Equal(got, registryKeys) {
		t.Errorf("guard.Registry keys = %q\nwant %q", got, registryKeys)
	}
}

// TestFlowHealthCoversEveryGuard pins FlowHealth.tsx's GUARD_INFO and GROUPS
// to guard.Registry: every recorded guard (all except "hook") has a non-empty
// description and a group, and no stale entry lingers.
func TestFlowHealthCoversEveryGuard(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../web/src/views/FlowHealth.tsx")
	if err != nil {
		t.Fatalf("read FlowHealth.tsx: %v", err)
	}
	src := string(raw)

	infoStart := strings.Index(src, "const GUARD_INFO:")
	groupsStart := strings.Index(src, "const GROUPS:")
	noteStart := strings.Index(src, "const GROUP_NOTE:")
	if infoStart < 0 || groupsStart < 0 || noteStart < 0 || !(infoStart < groupsStart && groupsStart < noteStart) {
		t.Fatal("could not locate GUARD_INFO / GROUPS / GROUP_NOTE blocks in FlowHealth.tsx")
	}
	infoBlock := src[infoStart:groupsStart]
	groupsBlock := src[groupsStart:noteStart]

	infoRe := regexp.MustCompile(`"([a-z0-9-]+)"\s*:\s*\{\s*does:\s*"([^"]*)"`)
	info := map[string]string{}
	for _, m := range infoRe.FindAllStringSubmatch(infoBlock, -1) {
		info[m[1]] = m[2]
	}

	groupRe := regexp.MustCompile(`guards:\s*\[([^\]]*)\]`)
	quotedRe := regexp.MustCompile(`"([a-z0-9-]+)"`)
	grouped := map[string]int{}
	for _, gm := range groupRe.FindAllStringSubmatch(groupsBlock, -1) {
		for _, qm := range quotedRe.FindAllStringSubmatch(gm[1], -1) {
			grouped[qm[1]]++
		}
	}

	var want []string
	for k := range Registry {
		if k == "hook" {
			continue
		}
		want = append(want, k)
	}
	slices.Sort(want)

	for _, name := range want {
		desc, ok := info[name]
		if !ok || strings.TrimSpace(desc) == "" {
			t.Errorf("FlowHealth.tsx GUARD_INFO missing non-empty description for %q", name)
		}
		if grouped[name] != 1 {
			t.Errorf("FlowHealth.tsx GROUPS lists %q %d times, want 1", name, grouped[name])
		}
	}
	for name := range info {
		if _, ok := Registry[name]; !ok {
			t.Errorf("FlowHealth.tsx GUARD_INFO has unregistered guard %q", name)
		}
	}
	for name := range grouped {
		if _, ok := Registry[name]; !ok {
			t.Errorf("FlowHealth.tsx GROUPS has unregistered guard %q", name)
		}
	}
}
