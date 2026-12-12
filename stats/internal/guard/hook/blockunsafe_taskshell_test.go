package hook

import (
	"path/filepath"
	"strings"
	"testing"
)

// A subagent's Bash call inside a task worktree (a linked worktree on `<change>-t<digits>`) reads
// with Read/Grep/Glob and edits with Edit/Write: shell reads and script edits are denied there.
// Pipe filters, git, ls, build tools, read-only scripts, a `# bulk-transform` script, the parent
// session, other worktrees and unparsable input pass.
func TestBlockUnsafeCommandsTaskWorktreeShell(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	root := filepath.Dir(main)
	task := filepath.Join(root, "repo-worktrees", "chg-t3")
	gitIn(t, main, "worktree", "add", "-q", task, "-b", "chg-t3")
	other := filepath.Join(root, "repo-worktrees", "chg-r3")
	gitIn(t, main, "worktree", "add", "-q", other, "-b", "chg-r3")
	bash := func(agent, cmd, cwd string) string {
		p := map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]any{"command": cmd}}
		if agent != "" {
			p["agent_id"] = agent
		}
		return payloadJSON(t, p)
	}
	const read, edit = "task-worktree-shell-read", "task-worktree-script-edit"
	pyWrite := "python3 - <<'EOF'\nfrom pathlib import Path\nPath('a').write_text('x')\nEOF"
	for _, c := range []struct{ name, payload, deny string }{
		{"cat", bash("a1", "cat a.txt", task), read},
		{"head", bash("a1", "head -n 5 a.txt", task), read},
		{"tail", bash("a1", "tail -20 a.txt", task), read},
		{"grep", bash("a1", "grep -rn foo src", task), read},
		{"grep -e", bash("a1", "grep -e foo src", task), read},
		{"rg", bash("a1", "rg -t kotlin foo src", task), read},
		{"find", bash("a1", "find . -name '*.kt'", task), read},
		{"sed -n", bash("a1", "sed -n '1,20p' a.txt", task), read},
		{"after &&", bash("a1", "echo x && cat a.txt", task), read},
		{"after ;", bash("a1", "echo x; cat a.txt", task), read},
		{"after newline", bash("a1", "echo x\ncat a.txt", task), read},
		{"after || ", bash("a1", "false || head a.txt", task), read},
		{"absolute command path", bash("a1", "/bin/cat a.txt", task), read},
		{"env prefix", bash("a1", "LC_ALL=C grep foo a.txt", task), read},
		{"cd into the task from elsewhere", bash("a1", "cd "+task+" && cat a.txt", root), read},
		{"redirect then cat", bash("a1", "echo x 2>&1 && cat a.txt", task), read},
		{"first segment of a pipe", bash("a1", "cat a.txt | head", task), read},
		{"cat absolute operand from the coordinator wt", bash("a1", "cat "+task+"/a.txt", main), read},
		{"grep absolute operand from a sibling", bash("a1", "grep -rn foo "+task+"/src", other), read},
		{"sed -n absolute operand", bash("a1", "sed -n '1,5p' "+task+"/a.txt", other), read},
		{"sed -i absolute operand", bash("a1", "sed -i 's/a/b/' "+task+"/a.txt", other), edit},
		{"sed --in-place=SUFFIX", bash("a1", "sed --in-place=.bak 's/a/b/' f", task), edit},
		{"perl -wpi", bash("a1", "perl -wpi -e 's/a/b/' f", task), edit},
		{"sed -i", bash("a1", "sed -i 's/a/b/' f", task), edit},
		{"sed -i.bak", bash("a1", "sed -i.bak 's/a/b/' f", task), edit},
		{"sed -ni", bash("a1", "sed -ni 's/a/b/p' f", task), edit},
		{"sed --in-place", bash("a1", "sed --in-place 's/a/b/' f", task), edit},
		{"perl -pi", bash("a1", "perl -pi -e 's/a/b/' f", task), edit},
		{"perl -i", bash("a1", "perl -i -pe 's/a/b/' f", task), edit},
		{"python heredoc write_text", bash("a1", pyWrite, task), edit},
		{"python -c write", bash("a1", `python3 -c "open('a','w').write('x')"`, task), edit},
		{"python open mode", bash("a1", "python3 - <<'EOF'\nf = open('a', 'w')\nEOF", task), edit},
		{"node -e writeFileSync", bash("a1", `node -e "require('fs').writeFileSync('a','x')"`, task), edit},
		{"node heredoc fs.write", bash("a1", "node <<'EOF'\nfs.writeSync(1, 'x')\nEOF", task), edit},
		{"python heredoc replace then write", bash("a1", "python3 <<'EOF'\ns = open('a').read()\ns = s.replace('a','b')\nopen('a','w').write(s)\nEOF", task), edit},

		{"pipe filter grep", bash("a1", "./gradlew test --tests X 2>&1 | grep -E 'FAIL|ok'", task), ""},
		{"pipe filter head", bash("a1", "./gradlew compileKotlin | head -60", task), ""},
		{"pipe filter tail", bash("a1", "go test ./... 2>&1 | tail -30", task), ""},
		{"pipe chain filters", bash("a1", "git log | grep x | head", task), ""},
		{"cat from stdin", bash("a1", "echo x | cat", task), ""},
		{"gradle", bash("a1", "./gradlew :shared:smokeTest --tests X", task), ""},
		{"git", bash("a1", "git -C "+task+" diff --stat", task), ""},
		{"git grep", bash("a1", "git grep foo", task), ""},
		{"ls", bash("a1", "ls -la "+task, task), ""},
		{"wc", bash("a1", "wc -l a.txt", task), ""},
		{"jq", bash("a1", "jq .a a.json", task), ""},
		{"python script file", bash("a1", "python3 scripts/x.py a", task), ""},
		{"python read-only heredoc", bash("a1", "python3 - <<'EOF'\nimport xml.etree.ElementTree as ET\nprint(len(ET.parse('r.xml').getroot()))\nEOF", task), ""},
		{"python open read", bash("a1", "python3 -c \"print(open('a').read())\"", task), ""},
		{"python open rb", bash("a1", "python3 -c \"print(open('a','rb').read())\"", task), ""},
		{"cat absolute operand outside any task wt", bash("a1", "cat "+other+"/a.txt", other), ""},
		{"sed --in-place=SUFFIX with marker", bash("a1", "sed --in-place=.bak 's/a/b/' f # bulk-transform", task), ""},
		{"node stdout write", bash("a1", `node -e "process.stdout.write('hi')"`, task), ""},
		{"python stdout write", bash("a1", "python3 - <<'EOF'\nimport sys\nsys.stdout.write('hi')\nsys.stderr.write('x')\nEOF", task), ""},
		{"bulk-transform marker", bash("a1", strings.Replace(pyWrite, "from pathlib", "# bulk-transform\nfrom pathlib", 1), task), ""},
		{"bulk-transform on sed -i", bash("a1", "sed -i 's/a/b/' f # bulk-transform", task), ""},
		{"sed on stdin", bash("a1", "echo x | sed -n 's/a/b/p'", task), ""},
		{"sed script from stdin file-less", bash("a1", "sed 's/a/b/'", task), ""},
		{"cat no operand", bash("a1", "cat", task), ""},
		{"grep pattern only", bash("a1", "grep foo", task), ""},
		{"heredoc body text", bash("a1", "git commit -F - <<'EOF'\ncat a.txt\nsed -i x\nEOF", task), ""},
		{"quoted look-alike", bash("a1", "echo 'cat a.txt'", task), ""},
		{"parent session", bash("", "cat a.txt", task), ""},
		{"parent session edit", bash("", pyWrite, task), ""},
		{"non-task worktree", bash("a1", "cat a.txt", other), ""},
		{"main checkout", bash("a1", "cat a.txt", main), ""},
		{"cd out of the task", bash("a1", "cd "+other+" && cat a.txt", task), ""},
		{"unknown cwd", bash("a1", "cat a.txt", filepath.Join(root, "missing")), ""},
		{"unclosed quote", bash("a1", "cat 'a.txt", other), ""},
		{"not a Bash tool", payloadJSON(t, map[string]any{"tool_name": "Read", "agent_id": "a1", "cwd": task, "tool_input": map[string]any{"file_path": "a"}}), ""},
	} {
		out, rc := runHook(t, "block-unsafe-commands", c.payload, nil)
		switch {
		case rc != 0:
			t.Errorf("%s: rc %d", c.name, rc)
		case c.deny == "" && out != "":
			t.Errorf("%s: denied, want allowed: %s", c.name, out)
		case c.deny != "" && (!strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.deny)):
			t.Errorf("%s: out %q, want a deny naming %q", c.name, out, c.deny)
		}
	}
}
