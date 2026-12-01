package core

// loadSet is a conditional load set: the files a session loads only when condition holds.
type loadSet struct {
	Condition string
	Files     []string
}

// ConditionalLoadSets are the planning, implementation and finish sessions' conditional load sets
// under repo root r, in that order — prune-candidates annotates a
// never-loaded file with its condition.
func ConditionalLoadSets(r string) []loadSet {
	f, c := r+"/skills/flow/", r+"/skills/flow-contracts/"
	return []loadSet{
		{"fix run, sdd, fix round, optional slots, isolation, UI",
			catSets(inDir(f, "fix-visual.md", "worker-brief.md", "review-panel-fix-round.md", "review-panel-optional-slots.md"),
				inDir(c, "workspace.md"), inDir(f, "visual-verify.md"),
				inDir(c, "project-configuration-visual.md"))},
		{"finish contracts, registry, base moved, own tooling",
			catSets(inDir(c, "finish-contract-run1.md", "finish-contract-run2.md", "artifacts-registry.md"), inDir(f, "sync-onto-base.md", "sync-onto-base-visual.md", "integrate-own-tooling.md"))},
	}
}

// inDir is each of names prefixed with dir.
func inDir(dir string, names ...string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = dir + n
	}
	return out
}

// catSets is sets concatenated.
func catSets(sets ...[]string) []string {
	var out []string
	for _, s := range sets {
		out = append(out, s...)
	}
	return out
}
