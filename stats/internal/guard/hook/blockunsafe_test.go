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
