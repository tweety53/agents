package hook

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/caller"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// block-unsafe-commands never rewrites a flow call — an updatedInput voids the harness's auto-mode
// check — and records who sent it instead: a subagent's agent_id, the main thread as "", an agent
// id that is no plain word as the main thread. A call naming no flow is not recorded.
func TestHookBlockUnsafeCommandsRecordsCallerAgent(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dir := filepath.Join(home, ".cache", "flow", "caller-agent")
	run := func(stdin string) string {
		var out, errb bytes.Buffer
		getenv := func(k string) string { return map[string]string{"HOME": home}[k] }
		core.Registry["hook"]([]string{"block-unsafe-commands"}, core.Env{Getenv: getenv, Dir: t.TempDir(), Stdin: strings.NewReader(stdin)}, &out, &errb)
		return out.String()
	}
	shell := func(cmd string) string { return "eval '" + cmd + "'" }
	for _, c := range []struct{ payload, command, agent string }{
		{`{"session_id":"s1","agent_id":"a7","tool_name":"Bash","tool_input":{"command":"flow stage end x"}}`, "flow stage end x", "a7"},
		{`{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"flow state list"}}`, "flow state list", ""},
		{`{"session_id":"s1","agent_id":"a7; rm","tool_name":"Bash","tool_input":{"command":"flow-guard x"}}`, "flow-guard x", ""},
	} {
		if got := run(c.payload); got != "" {
			t.Errorf("%s: output %q, want none", c.payload, got)
		}
		if agent, ok := caller.Recorded(dir, "s1", shell(c.command)); !ok || agent != c.agent {
			t.Errorf("%s: recorded %q, %v; want %q, true", c.payload, agent, ok, c.agent)
		}
	}
	run(`{"session_id":"s1","agent_id":"a7","tool_name":"Bash","tool_input":{"command":"ls"}}`)
	if _, ok := caller.Recorded(dir, "s1", shell("ls")); ok {
		t.Error("a call naming no flow was recorded")
	}
}

func TestBucSplit(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`cd x&&git stash pop`:      "cd|x|&&|git|stash|pop",
		`git -C "a b" 'c d' e\ f`:  "git|-C|a b|c d|e f",
		`echo "a\$b" "q\"r" # git`: `echo|a\$b|q"r`,
		`git commit -m ""`:         "git|commit|-m|",
		`a;b|c`:                    "a|;|b|||c",
	} {
		got, err := bucSplit(in)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("bucSplit(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`echo "open`, `echo 'open`, `echo \`} {
		if _, err := bucSplit(in); err == nil {
			t.Errorf("bucSplit(%q) = nil error, want one", in)
		}
	}
}

// A subagent never moves HEAD of a linked worktree on a flow/* branch: `git switch` and a
// `git checkout` with no `--` pathspec are denied there. The parent session, pathspec checkouts,
// other branches and a `git -C` aimed at a detached copy pass.
func TestBlockUnsafeCommandsFlowWorktreeHead(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	root := filepath.Dir(main)
	flowWT := filepath.Join(root, "repo-worktrees", "flow-x")
	addWorktree(t, main, flowWT, "flow/x")
	retry := filepath.Join(root, "repo-worktrees", "x-r3")
	addWorktree(t, main, retry, "x-r3")
	detached := filepath.Join(root, "copy")
	addWorktree(t, main, detached, "")
	sha := fixtureSHA
	bash := func(agent, cmd, cwd string) string {
		p := map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]any{"command": cmd}}
		if agent != "" {
			p["agent_id"] = agent
		}
		return payloadJSON(t, p)
	}
	const deny = "leave HEAD alone"
	for _, c := range []struct {
		name, payload, deny string
	}{
		{"subagent checkout --detach", bash("a1", "git checkout -q --detach "+sha, flowWT), deny},
		{"subagent switch -", bash("a1", "git switch -", flowWT), deny},
		{"subagent checkout branch", bash("a1", "cd "+flowWT+" && git checkout main", root), deny},
		{"parent detach", bash("", "git checkout --detach "+sha, flowWT), ""},
		{"subagent pathspec checkout", bash("a1", "git checkout -- f", flowWT), ""},
		{"subagent on a -r branch", bash("a1", "git checkout --detach "+sha, retry), ""},
		{"subagent detach with an empty pathspec", bash("a1", "git checkout --detach "+sha+" --", flowWT), deny},
		{"subagent checkout with -- before a separator", bash("a1", "git checkout "+sha+" -- ;", flowWT), deny},
		{"subagent -- only after a separator", bash("a1", "git checkout x && git log -- y", flowWT), deny},
		{"subagent pathspec from a ref", bash("a1", "git checkout main -- f", flowWT), ""},
		{"subagent -C detached copy", bash("a1", "git -C "+detached+" checkout "+sha, flowWT), ""},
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

func TestBucHasPathspec(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"-- f":              true,
		"main -- f g":       true,
		"--":                false,
		"--detach abc --":   false,
		"abc -- ;":          false,
		"-b other --":       false,
		"x && git log -- y": false,
		"main":              false,
	} {
		if got := bucHasPathspec(strings.Fields(in)); got != want {
			t.Errorf("bucHasPathspec(%q) = %v, want %v", in, got, want)
		}
	}
}
