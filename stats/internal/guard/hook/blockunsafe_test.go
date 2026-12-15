package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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
			out, rc := runHook(t, "block-unsafe-commands", shape.payload(c.cmd), &hookFake{vars: vars})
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

// A subagent's Bash call inside a task worktree (a linked worktree on `<change>-t<digits>`) edits
// with Edit/Write: script edits are denied there; shell reads pass.
// Pipe filters, git, ls, build tools, read-only scripts, a `# bulk-transform` script, the parent
// session, other worktrees and unparsable input pass.
func TestBlockUnsafeCommandsTaskWorktreeShell(t *testing.T) {
	t.Parallel()
	main, _ := repoFixture(t)
	root := filepath.Dir(main)
	task := filepath.Join(root, "repo-worktrees", "chg-t3")
	addWorktree(t, main, task, "chg-t3")
	other := filepath.Join(root, "repo-worktrees", "chg-r3")
	addWorktree(t, main, other, "chg-r3")
	bash := func(agent, cmd, cwd string) string {
		p := map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]any{"command": cmd}}
		if agent != "" {
			p["agent_id"] = agent
		}
		return payloadJSON(t, p)
	}
	const edit = "task-worktree-script-edit"
	pyWrite := "python3 - <<'EOF'\nfrom pathlib import Path\nPath('a').write_text('x')\nEOF"
	for _, c := range []struct{ name, payload, deny string }{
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

		{"plain cat", bash("a1", "cat a.txt", task), ""},
		{"plain grep", bash("a1", "grep -rn foo src", task), ""},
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

// The /flow-interactive session-start mark is denied for a new name without a Jira key or -no-jira
// (interactive-jira-missing) and while the project holds an idle open session without
// -new-session (interactive-session-idle); resuming a name the store holds always passes, as do
// other marks and an unreadable store.
func TestInteractiveStartGatesTheSessionMark(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	if err := os.MkdirAll(filepath.Join(main, ".flow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, ".flow", "project.md"), []byte("# p\n\n## jira\n\nKAN\n\n## handoff\n\nnone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idle := `{"name":"kan-1-old","state":"STARTED","command":"/flow-interactive","tasks":[{"state":"done"}]}`
	busy := `{"name":"kan-2-busy","state":"STARTED","command":"/flow-interactive","currentStage":"flow.implement"}`
	done := `{"name":"kan-3-done","state":"FINISHED","command":"/flow-interactive"}`
	store := func(held string, rows []string, status int) *hookFake {
		return &hookFake{store: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case status != 200:
				w.WriteHeader(status)
			case strings.HasPrefix(r.URL.Path, "/api/v1/changes/"):
				if held == "" || !strings.HasSuffix(r.URL.Path, "/"+held) {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprint(w, `{"name":"`+held+`"}`)
			case r.URL.Path == "/api/v1/stats/state-board":
				fmt.Fprintf(w, `{"rows":[%s]}`, strings.Join(rows, ","))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})}
	}
	mark := "flow stage mark -command '/flow-interactive' -stages flow.plan "
	for _, c := range []struct {
		name, cmd, held string
		rows            []string
		status          int
		want            string
	}{
		{"a Jira-keyed new session", mark + "kan-9-thing", "", []string{busy, done}, 200, ""},
		{"a new session without a key", mark + "interactive-20261209-1600", "", nil, 200, "interactive-jira-missing"},
		{"another project's key", mark + "abc-9-thing", "", nil, 200, "interactive-jira-missing"},
		{"an explicit no-Jira choice", "cd /x && flow stage mark -no-jira -command /flow-interactive -stages flow.plan interactive-20261209-1600", "", nil, 200, ""},
		{"a new session beside an idle one", mark + "kan-9-thing", "", []string{idle}, 200, "interactive-session-idle"},
		{"an operator-chosen new session", mark + "-new-session 'parallel work' kan-9-thing", "", []string{idle}, 200, ""},
		{"a resume of a held name", mark + "interactive-20261201-0900", "interactive-20261201-0900", []string{idle}, 200, ""},
		{"a later request's mark", "flow stage mark -command '/flow-interactive' -stages flow.implement x", "", []string{idle}, 200, ""},
		{"a /flow mark", "flow stage mark -command /flow -stages flow.plan x", "", []string{idle}, 200, ""},
		{"flags after the name", mark + "interactive-20261209-1600 -no-jira", "", nil, 200, ""},
		{"a substituted name", mark + `"$NAME"`, "", []string{idle}, 200, ""},
		{"an unreadable store", mark + "kan-9-thing", "", nil, 500, ""},
	} {
		call := map[string]any{"session_id": "s1", "cwd": linked, "tool_name": "Bash", "tool_input": map[string]any{"command": c.cmd}}
		out, rc := runHook(t, "block-unsafe-commands", payloadJSON(t, call), store(c.held, c.rows, c.status))
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
		}
		for _, id := range []string{"interactive-jira-missing", "interactive-session-idle"} {
			if got := strings.Contains(out, id); got != (id == c.want) {
				t.Errorf("%s: %s denied=%v: %s", c.name, id, got, out)
			}
		}
	}
}

func TestCheckPlannerPair(t *testing.T) {
	t.Parallel()
	const policyJSON = `{"planner":{"base":["opus/flow-planner@medium","opus/flow-planner@high"],"optin":["fable/flow-planner@high"]}}`

	writeTranscript := func(t *testing.T, lines string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "transcript.jsonl")
		if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	run := func(t *testing.T, payload map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		out, rc := runHook(t, "block-unsafe-commands", string(raw), &hookFake{policy: policyJSON})
		if rc != 0 {
			t.Fatalf("rc = %d", rc)
		}
		return out
	}

	planCmd := "flow stage begin -command '/flow' -stage flow.plan demo"

	t.Run("matching base pair passes", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"medium","message":{"model":"claude-opus-4-6"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("matching opt-in pair passes", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"high","message":{"model":"claude-fable-1"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("mismatching model denies with warning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"medium","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "Planner pair mismatch") || !strings.Contains(out, "opus/flow-planner@medium") {
			t.Errorf("got %q, want deny naming Planner pair mismatch and allowed pairs", out)
		}
	})

	t.Run("mismatching effort denies with warning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-opus-4-6"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "effort: low") {
			t.Errorf("got %q, want deny naming effort: low", out)
		}
	})

	t.Run("sidechain turns are ignored in favor of main thread", func(t *testing.T) {
		tp := writeTranscript(t,
			`{"type":"assistant","effort":"medium","message":{"model":"claude-opus-4-6"}}`+"\n"+
				`{"type":"assistant","isSidechain":true,"effort":"low","message":{"model":"claude-haiku-4-5"}}`+"\n",
		)
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("subagent call skips main-session check", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"agent_id":        "a1234567890abcdef",
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow for subagent", out)
		}
	})

	t.Run("non-plan stage is untouched", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": "flow stage begin -command '/flow' -stage flow.implement demo"},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow for non-plan stage", out)
		}
	})

	t.Run("flow-interactive's flow.plan is no planning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		check := func(cmd string) string {
			return run(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "transcript_path": tp})
		}
		for _, cmd := range []string{
			"flow stage begin -command '/flow-interactive' -stage flow.plan -request 1 demo",
			"flow stage begin -stage flow.plan -command=/flow-interactive demo",
		} {
			if out := check(cmd); out != "" {
				t.Errorf("%s: got denial %q, want allow", cmd, out)
			}
		}
		// A /flow planning mark in the same call is still checked.
		cmd := "flow stage begin -command '/flow-interactive' -stage flow.plan a; " + planCmd
		if check(cmd) == "" {
			t.Errorf("%s: got allow, want denial", cmd)
		}
	})

	t.Run("antigravity payload denies mismatch in antigravity format", func(t *testing.T) {
		tp := writeTranscript(t, `{"model":"gemini-4-neon-medium"}`+"\n")
		out := run(t, map[string]any{
			"conversationId": "c1",
			"hookEventName":  "PreToolUse",
			"transcriptPath": tp,
			"toolCall": map[string]any{
				"name": "run_command",
				"args": map[string]any{"CommandLine": planCmd},
			},
		})
		if !strings.Contains(out, `"decision":"deny"`) || !strings.Contains(out, "gemini-4-neon (effort: medium)") {
			t.Errorf("got %q, want antigravity deny for gemini-4-neon (effort: medium)", out)
		}
	})
}
