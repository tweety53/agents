package plans

import "github.com/tweety53/agents/stats/internal/guard/core"

// ChangeDir is a change's own directory under changes (a tree's
// .flow/changes): always changes/<name>, on disk only -- it is never
// committed; a reader after cleanup reads the plan flowd saved.
// The name is the caller's to have allowlisted.
func ChangeDir(changes, name string) string {
	return changes + "/" + name
}

// PlanDir is the directory holding change name's tasks.md: worktree's own
// change directory, else the one in canonical, the change's canonical worktree
// ("" when the caller has none). False when neither holds a tasks.md, or name
// is not a plain change name, which could walk the path out of the worktree.
func PlanDir(worktree, name, canonical string) (string, bool) {
	if !core.PlainChangeName(name) {
		return "", false
	}
	for _, tree := range []string{worktree, canonical} {
		if tree == "" {
			continue
		}
		if dir := ChangeDir(tree+"/.flow/changes", name); core.IsFile(dir + "/tasks.md") {
			return dir, true
		}
	}
	return "", false
}
