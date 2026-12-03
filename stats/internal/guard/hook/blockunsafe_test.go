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

// block-unsafe-commands denies an unscoped full-suite Gradle or Playwright run, in a Claude Code
// and an Antigravity payload alike, unless FLOW_OPERATOR_FULL_SUITE=1 is set for it: as the
// command's env prefix, exported earlier in it, or in the hook's own environment.
func TestBlockUnsafeCommandsFullSuites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const gradle, pw = "runs a full Gradle suite", "runs a full Playwright suite"
	claude := func(cmd string) string {
		return payloadJSON(t, map[string]any{"tool_name": "Bash", "cwd": dir, "tool_input": map[string]any{"command": cmd}})
	}
	antigravity := func(cmd string) string {
		return payloadJSON(t, map[string]any{"conversationId": "c", "hookEventName": "PreToolUse", "cwd": dir,
			"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": cmd}}})
	}
	unset := map[string]string{"FLOW_OPERATOR_FULL_SUITE": ""}
	for _, c := range []struct {
		name, cmd, deny string // deny is a substring of the reason, "" for allowed
		vars            map[string]string
	}{
		{"gradlew test", "./gradlew test", gradle, nil},
		{"gradle check", "gradle check", gradle, nil},
		{"allTests", "./gradlew allTests", gradle, nil},
		{"build", "./gradlew build", gradle, nil},
		{"assemble", "./gradlew assemble", gradle, nil},
		{"module test", "./gradlew :shared:test", gradle, nil},
		{"desktopTest", "./gradlew :shared:desktopTest", gradle, nil},
		{"wasmJsBrowserTest", "./gradlew :webApp:wasmJsBrowserTest", gradle, nil},
		{"-p form", "./gradlew -p shared test", gradle, nil},
		{"combo with an allowed task", "./gradlew ktlintFormat :shared:desktopTest --continue", gradle, nil},
		{"cd then gradlew", "cd /x && ./gradlew test", gradle, nil},
		{"after a semicolon", "echo hi; ./gradlew check", gradle, nil},
		{"piped", "./gradlew test 2>&1 | tail -50", gradle, nil},
		{"subshell", "(cd app && ./gradlew test)", gradle, nil},
		{"other env prefix", "JAVA_HOME=/j ./gradlew test", gradle, nil},
		{"escape hatch set to another value", "FLOW_OPERATOR_FULL_SUITE=yes ./gradlew test", gradle, nil},
		{"escape hatch on another segment", "FLOW_OPERATOR_FULL_SUITE=1 echo x && ./gradlew test", gradle, nil},
		{"wrapped in timeout", "timeout 900 ./gradlew test", gradle, nil},
		{"continued line", "./gradlew \\\n  test", gradle, nil},
		{"tests selector", "./gradlew :shared:desktopTest --tests 'com.x.FooTest'", "", nil},
		{"tests= selector", "./gradlew test --tests=com.x.FooTest", "", nil},
		{"affectedTests", "./gradlew affectedTests", "", nil},
		{"smokeTest", "./gradlew :shared:smokeTest", "", nil},
		{"desktopSmokeTest", "./gradlew :shared:desktopSmokeTest", "", nil},
		{"dist task", "./gradlew :webApp:wasmJsBrowserDevelopmentExecutableDistribution", "", nil},
		{"compile", "./gradlew compileKotlinDesktop ktlintFormat verifyChange", "", nil},
		{"excluded test", "./gradlew compileKotlinDesktop -x test", "", nil},
		{"dry run", "./gradlew test --dry-run", "", nil},
		{"-m", "./gradlew -m check", "", nil},
		{"help on a task", "./gradlew help --task test", "", nil},
		{"env prefix escape hatch", "FLOW_OPERATOR_FULL_SUITE=1 ./gradlew test", "", nil},
		{"quoted escape hatch", `FLOW_OPERATOR_FULL_SUITE="1" ./gradlew check`, "", nil},
		{"env command escape hatch", "cd /x && env FLOW_OPERATOR_FULL_SUITE=1 ./gradlew test", "", nil},
		{"exported escape hatch", "export FLOW_OPERATOR_FULL_SUITE=1 && ./gradlew test", "", nil},
		{"hook env escape hatch", "./gradlew test", "", map[string]string{"FLOW_OPERATOR_FULL_SUITE": "1"}},
		{"quoted in a message", `git log --grep "./gradlew test"`, "", nil},
		{"heredoc body", "cat <<'EOF'\n./gradlew test\nEOF", "", nil},

		{"npx playwright test", "npx playwright test", pw, nil},
		{"playwright test with options only", "npx playwright test --project chromium --workers 4 --reporter=line", pw, nil},
		{"playwright redirected", "npx playwright test > out.txt 2>&1", pw, nil},
		{"bare playwright", "cd e2e && playwright test", pw, nil},
		{"npm run test:e2e", "npm run test:e2e", pw, nil},
		{"npm run test:e2e:full", "npm run test:e2e:full", pw, nil},
		{"npm run test:fidelity", "npm run test:fidelity", pw, nil},
		{"npm run shots", "npm run shots", pw, nil},
		{"spec path", "npx playwright test tests/login.spec.ts", "", nil},
		{"spec after an option", "npx playwright test --project chromium tests/login.spec.ts", "", nil},
		{"grep", "npx playwright test --grep @smoke", "", nil},
		{"grep=", "npx playwright test --grep=@smoke", "", nil},
		{"-g", "npx playwright test -g login", "", nil},
		{"list", "npx playwright test --list", "", nil},
		{"smoke script", "npm run test:smoke", "", nil},
		{"specs-for-diff", "node scripts/specs-for-diff.mjs origin/main", "", nil},
		{"show-report", "npx playwright show-report", "", nil},
		{"playwright escape hatch", "FLOW_OPERATOR_FULL_SUITE=1 npm run test:e2e:full", "", nil},
	} {
		vars := c.vars
		if vars == nil {
			vars = unset
		}
		for _, shape := range []struct {
			name    string
			payload func(string) string
			denied  func(string) bool
		}{
			{"claude", claude, func(out string) bool {
				return strings.Contains(out, `"permissionDecision":"deny"`) && strings.Contains(out, c.deny)
			}},
			{"antigravity", antigravity, func(out string) bool {
				return strings.HasPrefix(out, `{"decision":"deny"`) && strings.Contains(out, c.deny)
			}},
		} {
			out, rc := runHook(t, "block-unsafe-commands", shape.payload(c.cmd), vars)
			allowed := out == "" || out == `{"decision":"allow"}`
			switch {
			case rc != 0:
				t.Errorf("%s/%s: rc %d", c.name, shape.name, rc)
			case c.deny == "" && !allowed:
				t.Errorf("%s/%s: denied, want allowed: %s", c.name, shape.name, out)
			case c.deny != "" && !shape.denied(out):
				t.Errorf("%s/%s: out %q, want a deny naming %q", c.name, shape.name, out, c.deny)
			}
		}
	}
}
