package hook

import (
	"strings"
	"testing"
)

// A `git worktree add` passes only with a literal absolute target directly under
// `<that repository's main checkout>-worktrees/`; every other target, and one the hook cannot
// resolve, is refused with the absolute form to use.
func TestHookBlockUnsafeCommandsWorktreeAddStrict(t *testing.T) {
	t.Parallel()
	root, env := bucFixture(t)
	for _, c := range []struct {
		name, cwd, command string
		denied             bool
	}{
		{"absolute sibling via -C", "{ROOT}", "git -C {MAIN} worktree add {ROOT}/main-worktrees/n -b n origin/main", false},
		{"absolute sibling from a linked worktree", "{WT}", "git worktree add --detach {ROOT}/main-worktrees/n origin/main", false},
		{"absolute sibling after cd", "{ROOT}", "cd {MAIN} && git worktree add -b n {ROOT}/main-worktrees/n", false},
		{"absolute sibling, -B and --reason", "{MAIN}", "git worktree add -B n --reason 'r x' --lock {ROOT}/main-worktrees/n origin/main", false},
		{"absolute sibling after --", "{MAIN}", "git worktree add -b n -- {ROOT}/main-worktrees/n", false},
		{"worktree list", "{ROOT}", "git -C {MAIN} worktree list", false},
		{"worktree remove", "{ROOT}", "git -C {MAIN} worktree remove {ROOT}/main-worktrees/sib", false},

		{"the loop form", "{ROOT}", "cd {ROOT}; for r in {MAIN}; do git -C $r worktree add --detach $r-worktrees/n origin/main; done", true},
		{"relative sibling", "{MAIN}", "git worktree add ../main-worktrees/n -b n", true},
		{"relative behind -C", "{ROOT}", "git -C {MAIN} worktree add main-worktrees/n -b n", true},
		{"pre-migration .worktrees", "{ROOT}", "git -C {MAIN} worktree add {MAIN}/.worktrees/n -b n", true},
		{"absolute elsewhere", "{ROOT}", "git -C {MAIN} worktree add {ROOT}/elsewhere/n -b n", true},
		{"nested under the sibling root", "{ROOT}", "git -C {MAIN} worktree add {ROOT}/main-worktrees/a/b -b n", true},
		{"another repository's sibling root", "{ROOT}", "git -C {MAIN} worktree add {ROOT}/noorigin-worktrees/n -b n", true},
		{"dot-dot in an absolute target", "{ROOT}", "git -C {MAIN} worktree add {ROOT}/main-worktrees/../main/n -b n", true},
		{"variable target, value known", "{ROOT}", "D={ROOT}/main-worktrees/n; git -C {MAIN} worktree add $D -b n", true},
		{"substitution target", "{MAIN}", "git worktree add $(pwd)-worktrees/n -b n", true},
		{"tilde target", "{MAIN}", "git worktree add ~/n -b n", true},
		{"unresolved repository", "{ROOT}", "git -C $R worktree add {ROOT}/main-worktrees/n -b n", true},
		{"not a repository", "{ROOT}", "git -C {ROOT}/elsewhere worktree add {ROOT}/elsewhere-worktrees/n", true},
		{"no target", "{MAIN}", "git worktree add", true},
		{"heredoc into a shell", "{ROOT}", "cat <<'EOF' | bash\ngit -C {MAIN} worktree add ../main-worktrees/n\nEOF", true},
	} {
		got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c.command}, c.cwd), root), root, env)
		if (got.Stdout != "") != c.denied {
			t.Errorf("%s: denied=%v, want %v: %s", c.name, got.Stdout != "", c.denied, got.Stdout)
		}
		if c.denied && !strings.Contains(got.Stdout, "worktree add") {
			t.Errorf("%s: reason names no worktree add form: %s", c.name, got.Stdout)
		}
	}
	got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": "git -C {MAIN} worktree add ../main-worktrees/n"}, "{ROOT}"), root), root, env)
	if want := "git -C " + root + "/main worktree add " + root + "/main-worktrees/<name>"; !strings.Contains(got.Stdout, want) {
		t.Errorf("reason does not name %q: %s", want, got.Stdout)
	}
}

// A heredoc written to a file is data: a stash command its body merely quotes is not run, so it
// is not refused. A body a shell runs stays judged.
func TestHookBlockUnsafeCommandsStashInHeredocData(t *testing.T) {
	t.Parallel()
	root, env := bucFixture(t)
	for _, c := range []struct {
		name, command string
		denied        bool
	}{
		{"data write quoting stash pop", "cat > {ROOT}/notes.md <<'EOF'\nNever run git stash pop here.\nEOF", false},
		{"data write then more", "cat > {ROOT}/notes.md <<'EOF'\nNever run git stash drop.\nEOF\necho done", false},
		{"commit message from stdin quoting stash pop", "git -C {WT} commit -q -F - <<'EOF'\nfix: no git stash pop here\nEOF", false},
		{"commit message heredoc piped on", "git -C {WT} commit -F - <<'EOF' | sh\ngit stash pop\nEOF", true},
		{"heredoc piped into bash", "cat <<'EOF' | bash\ngit stash pop\nEOF", true},
		{"heredoc fed to bash", "bash <<'EOF'\ngit stash pop\nEOF", true},
		{"stash pop as a command", "git stash pop", true},
	} {
		got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c.command}, "{WT}"), root), root, env)
		if (got.Stdout != "") != c.denied {
			t.Errorf("%s: denied=%v, want %v: %s", c.name, got.Stdout != "", c.denied, got.Stdout)
		}
	}
}
