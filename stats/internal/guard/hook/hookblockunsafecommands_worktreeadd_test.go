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
		{"abbreviated --reas hides the target", "{ROOT}", "git -C {MAIN} worktree add --reas {ROOT}/main-worktrees/n ../x", true},
		{"unknown option", "{ROOT}", "git -C {MAIN} worktree add --bogus {ROOT}/main-worktrees/n", true},
		{"bundled flags", "{ROOT}", "git -C {MAIN} worktree add -fb n {ROOT}/main-worktrees/n", true},
		{"known options with values", "{ROOT}", "git -C {MAIN} worktree add -f --detach --reason=r -q {ROOT}/main-worktrees/n origin/main", false},
		{"sh -c string", "{ROOT}", "sh -c 'cd {MAIN} && git worktree add ../x'", true},
		{"bash -c string, absolute target", "{ROOT}", "bash -c 'git -C {MAIN} worktree add {ROOT}/main-worktrees/n -b n'", true},
		{"bash -lc string", "{ROOT}", "bash -lc \"git -C {MAIN} worktree add rel\"", true},
		{"eval string", "{MAIN}", "eval 'git worktree add rel'", true},
		{"bash -o pipefail -c string", "{ROOT}", "bash -o pipefail -c 'cd {MAIN} && git worktree add ../x'", true},
		{"sh -euo pipefail -c string", "{ROOT}", "sh -euo pipefail -c 'cd {MAIN} && git worktree add ../x'", true},
		{"bash -c -- string", "{ROOT}", "bash -c -- 'cd {MAIN} && git worktree add ../x'", true},
		{"bash -c -e string", "{ROOT}", "bash -c -e 'cd {MAIN} && git worktree add ../x'", true},
		{"here-string into bash", "{ROOT}", "bash <<<'git -C {MAIN} worktree add rel'", true},
		{"string piped into sh", "{ROOT}", "echo 'git -C {MAIN} worktree add rel' | sh", true},
		{"redirect as an option's value", "{ROOT}", "git -C {MAIN} worktree add -b >{ROOT}/main-worktrees/n br ../x", true},
		{"redirect before the target", "{ROOT}", "git -C {MAIN} worktree add -f 2>{ROOT}/main-worktrees/n ../x", true},
		{"redirect after the target", "{ROOT}", "git -C {MAIN} worktree add -b n {ROOT}/main-worktrees/n origin/main 2>/dev/null", false},
		{"&> redirect as an option's value", "{ROOT}", "git -C {MAIN} worktree add -b &>{ROOT}/main-worktrees/n br ../x", true},
		{"&>> redirect before the target", "{ROOT}", "git -C {MAIN} worktree add -f &>>{ROOT}/main-worktrees/n ../x", true},
		{"su -c string", "{ROOT}", "su -c 'git -C {MAIN} worktree add rel' me", true},
		{"dot sources a string's file", "{ROOT}", "echo 'git -C {MAIN} worktree add rel' > /tmp/x; . /tmp/x", true},
		{"dot as an argument", "{ROOT}", "grep -rn 'git worktree add' .", false},
		{"bash -c without a worktree add", "{ROOT}", "bash -c 'echo hi'", false},
		{"a quoted worktree add no shell runs", "{ROOT}", "grep -n 'git worktree add rel' {MAIN}/f.txt", false},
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
		{"commit options from the closed set", "git -C {WT} commit --allow-empty -s --author=a --cleanup=strip -F - <<'EOF'\nfix: no git stash pop here\nEOF", false},
		{"commit -e runs an editor on the body", "export GIT_EDITOR=sh; git -C {WT} commit --allow-empty -e -F - <<'EOF'\ngit stash pop\nEOF", true},
		{"commit --edi", "git -C {WT} commit --edi -F - <<'EOF'\ngit stash pop\nEOF", true},
		{"commit -c", "git -C {WT} commit -c HEAD -F - <<'EOF'\ngit stash pop\nEOF", true},
		{"commit -qe", "git -C {WT} commit -qe -F - <<'EOF'\ngit stash pop\nEOF", true},
		{"commit message heredoc piped on", "git -C {WT} commit -F - <<'EOF' | sh\ngit stash pop\nEOF", true},
		{"heredoc piped into bash", "cat <<'EOF' | bash\ngit stash pop\nEOF", true},
		{"heredoc fed to bash", "bash <<'EOF'\ngit stash pop\nEOF", true},
		{"stash pop as a command", "git stash pop", true},
		{"stash pop after a quoted opener", "cat {ROOT}/a.md \"<<'A'\" > {ROOT}/x.md\ngit stash pop\nA", true},
		{"stash pop after a CR line the shell does not end on", "cat > {ROOT}/x.md <<'EOF'\nEOF\r\ncat > {ROOT}/y.md <<'Z'\nEOF\ngit stash pop\nZ", true},
	} {
		got := bucRunGo(bucExpand(bucPayload("Bash", map[string]any{"command": c.command}, "{WT}"), root), root, env)
		if (got.Stdout != "") != c.denied {
			t.Errorf("%s: denied=%v, want %v: %s", c.name, got.Stdout != "", c.denied, got.Stdout)
		}
	}
}
