package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// registrationCount is how many lines registerHooks prints per run besides its heading: one per
// hook entry.
func registrationCount() int {
	n := 0
	for _, c := range hookChecks {
		n += len(c.regs)
	}
	return n
}

func runRegister(t *testing.T, path string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := registerHooks(path, &out)
	return out.String(), err
}

// assertAllRegistered checks that the file now satisfies every registration check, the same
// check `flow setup global` prints a snippet for when it fails.
func assertAllRegistered(t *testing.T, path string) {
	t.Helper()
	var out bytes.Buffer
	s := &installer{stdout: &out, stderr: &out}
	for _, c := range hookChecks {
		s.warnUnregisteredHook(path, c)
	}
	if out.Len() != 0 {
		t.Fatalf("after --register-hooks the checks still warn:\n%s", out.String())
	}
}

func backups(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "settings.json.*.bak"))
	return m
}

func TestRegisterHooksIntoMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	out, err := runRegister(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "  ✓ added "); got != registrationCount() {
		t.Fatalf("want %d added lines, got %d:\n%s", registrationCount(), got, out)
	}
	assertAllRegistered(t, path)
	if b := backups(t, filepath.Dir(path)); len(b) != 0 {
		t.Fatalf("no file existed, so no backup is due; got %v", b)
	}
}

func TestRegisterHooksIntoEmptyObject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runRegister(t, path); err != nil {
		t.Fatal(err)
	}
	assertAllRegistered(t, path)
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode not kept: %v", fi.Mode())
	}
	b := backups(t, filepath.Dir(path))
	if len(b) != 1 {
		t.Fatalf("want one backup, got %v", b)
	}
	if got, _ := os.ReadFile(b[0]); string(got) != "{}\n" {
		t.Fatalf("backup is not the old file: %q", got)
	}
}

func TestRegisterHooksKeepsForeignKeysAndHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	in := `{
  "model": "opus",
  "env": {"A": "1", "N": 1.50},
  "permissions": {"allow": ["Bash(ls *)"], "deny": ["Bash(rm *)"]},
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "mine.sh", "timeout": 5}]},
      {"matcher": "*", "hooks": [{"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true"}]}
    ],
    "Stop": [{"hooks": [{"type": "command", "command": "say done"}]}]
  },
  "zlast": true
}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runRegister(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `  ✓ set "timeout": 300 on PreToolUse hook block-unsafe-commands`) {
		t.Fatalf("the timeout-less block-unsafe hook was not fixed:\n%s", out)
	}
	assertAllRegistered(t, path)
	got, _ := os.ReadFile(path)
	s := string(got)
	for _, want := range []string{`"matcher": "*"`, `"model": "opus"`, `"N": 1.50`, `"Bash(ls *)"`, `"deny": [`, `"command": "mine.sh"`, `"timeout": 5`, `"command": "say done"`, `"zlast": true`} {
		if !strings.Contains(s, want) {
			t.Errorf("lost %s:\n%s", want, s)
		}
	}
	if strings.Count(s, "block-unsafe-commands") != 1 {
		t.Errorf("the present block-unsafe hook was registered twice:\n%s", s)
	}
}

// withoutFlowHooks is settings b with every hook entry whose command runs flow-guard-hook removed,
// then every group and event that removal empties — what is left is the part no flow install owns.
func withoutFlowHooks(t *testing.T, b []byte) any {
	t.Helper()
	v, err := decodeJSON(b)
	if err != nil {
		t.Fatalf("decode: %v\n%s", err, b)
	}
	root := v.(map[string]any)
	hooks, _ := root["hooks"].(map[string]any)
	for event, gs := range hooks {
		var groups []any
		for _, g := range gs.([]any) {
			group, ok := g.(map[string]any)
			entries, isList := group["hooks"].([]any)
			if !ok || !isList {
				groups = append(groups, g)
				continue
			}
			var left []any
			for _, e := range entries {
				if cmd, _ := e.(map[string]any)["command"].(string); !strings.Contains(cmd, "flow-guard-hook") {
					left = append(left, e)
				}
			}
			if len(left) > 0 || len(entries) == 0 { // a group empty to begin with is a foreign one, kept
				group["hooks"] = left
				groups = append(groups, group)
			}
		}
		if len(groups) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = groups
		}
	}
	return root
}

// TestRegisterHooksLeavesOtherToolsSettingsIntact: a settings.json carrying other tools' hooks
// (on the events and matchers flow registers on too), plugins, a status line, odd numbers and
// HTML-ish strings comes out of the merge with everything but its flow-guard-hook entries
// unchanged — every key, value, matcher and array order.
func TestRegisterHooksLeavesOtherToolsSettingsIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	in := `{
  "zz": {"n": 12345678901234567890, "f": 1e-7, "s": "<a & b>"},
  "statusLine": {"type": "command", "command": "~/.claude/statusline.sh"},
  "enabledPlugins": {"cavemem@cavemem": true, "superpowers@claude-plugins-official": true},
  "permissions": {"allow": ["Bash(ls *)", "Read"], "defaultMode": "acceptEdits"},
  "hooks": {
    "PreToolUse": [
      {"matcher": "Agent|Task", "hooks": [{"type": "command", "command": "cavemem hook pre-agent"}]},
      {"matcher": "Agent|Task", "hooks": [{"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook enforce-agent-baseline || true"}, {"type": "command", "command": "other-plugin check", "timeout": 7}]},
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "b.sh"}, {"type": "command", "command": "a.sh"}]}
    ],
    "SubagentStop": [{"hooks": [{"type": "command", "command": "cavemem hook subagent-stop"}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "afplay ~/.claude/hooks/choo.mp3"}]}, {"matcher": "", "hooks": []}],
    "SessionStart": [{"matcher": "startup", "hooks": [{"type": "command", "command": "cavemem hook session-start"}]}]
  }
}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runRegister(t, path); err != nil {
		t.Fatal(err)
	}
	assertAllRegistered(t, path)
	got, _ := os.ReadFile(path)
	if want, have := withoutFlowHooks(t, []byte(in)), withoutFlowHooks(t, got); !reflect.DeepEqual(want, have) {
		w, _ := json.MarshalIndent(want, "", "  ")
		h, _ := json.MarshalIndent(have, "", "  ")
		t.Fatalf("the merge changed what other tools own:\nwant %s\ngot  %s", w, h)
	}
	for _, lit := range []string{"12345678901234567890", "1e-7", `"<a & b>"`} {
		if !strings.Contains(string(got), lit) {
			t.Errorf("%s not written as read:\n%s", lit, got)
		}
	}
}

func TestRegisterHooksTwiceIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if _, err := runRegister(t, path); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	out, err := runRegister(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, " already present\n"); got != registrationCount() {
		t.Fatalf("want %d already-present lines, got %d:\n%s", registrationCount(), got, out)
	}
	second, _ := os.ReadFile(path)
	if !bytes.Equal(first, second) {
		t.Fatalf("second run changed the file:\n%s\n---\n%s", first, second)
	}
	if b := backups(t, filepath.Dir(path)); len(b) != 0 {
		t.Fatalf("an unchanged file needs no backup; got %v", b)
	}
}

func TestRegisterHooksRefusesMalformed(t *testing.T) {
	for name, body := range map[string]string{
		"syntax":     `{"hooks": {`,
		"not-object": `[]`,
		"hooks-type": `{"hooks": []}`,
		"event-type": `{"hooks": {"Stop": {}}}`,
		"allow-type": `{"permissions": {"allow": "x"}}`,
		"trailing":   `{} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if checkSettings(path) == nil {
				t.Fatal("checkSettings accepted a file registerHooks cannot merge into")
			}
			if _, err := runRegister(t, path); err == nil {
				t.Fatal("registerHooks accepted it")
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Fatalf("file modified: %q", got)
			}
			ents, _ := os.ReadDir(filepath.Dir(path))
			if len(ents) != 1 {
				t.Fatalf("refusal left files behind: %v", ents)
			}
		})
	}
}

// TestRunSetupRegisterHooksRefusesMalformedBeforeInstalling: the refusal is the global preflight,
// so a malformed settings.json leaves the whole home untouched and exits non-zero.
func TestRunSetupRegisterHooksRefusesMalformedBeforeInstalling(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude/settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo, _ := filepath.Abs("../../..")
	env := map[string]string{"HOME": home, "FLOW_SETUP_REPO_ROOT": repo, "SETUP_REAL_HOME": "/nonexistent-real-home"}
	var out, errb bytes.Buffer
	code := runFakeSetup([]string{"global", "--register-hooks"}, func(k string) string { return env[k] }, &out, &errb)
	if code == 0 {
		t.Fatalf("exit 0 on a malformed settings.json\n%s%s", out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "ERROR: "+path) {
		t.Fatalf("refusal does not name the file:\n%s", errb.String())
	}
	ents, _ := os.ReadDir(filepath.Join(home, ".claude"))
	if len(ents) != 1 {
		t.Fatalf("install steps ran before the refusal: %v", ents)
	}
}

// TestHookChecksMatchTheirSnippets: the merge writes from regs, the warning prints the snippet,
// so each reg's command, matcher and timeout must be the ones its snippet shows.
func TestHookChecksMatchTheirSnippets(t *testing.T) {
	for _, c := range hookChecks {
		if !strings.Contains(c.snippet, strings.ReplaceAll(hookCommand(c.identifier), `"`, `\"`)) {
			t.Errorf("%s: snippet lacks the command", c.label)
		}
		for _, r := range c.regs {
			if r.matcher != "" && !strings.Contains(c.snippet, `"matcher": "`+r.matcher+`"`) {
				t.Errorf("%s: snippet lacks matcher %q", c.label, r.matcher)
			}
			hasT := strings.Contains(c.snippet, `"timeout"`)
			if (r.timeout > 0) != hasT || (hasT && !strings.Contains(c.snippet, `"timeout": `+strconv.Itoa(r.timeout))) {
				t.Errorf("%s: snippet and reg disagree on timeout %d", c.label, r.timeout)
			}
		}
	}
}

// --- runSetup end to end, in process ---
//
// Every case runs runSetup against a temp HOME with a getenv map, so nothing reads or writes the
// operator's home, and with setupFakes for its subprocesses: `go build -o dest` writes a stub
// flow to dest, and `git rev-parse` answers from linkedWorktrees. The real build and git, and
// the hooks the installer registers actually running, are covered by stats/internal/setuptest
// (integration).

// fakeGuard is the stub `go build` writes.
const fakeGuard = "#!/bin/sh\n# fake flow build\n"

// linkedWorktrees maps a fixtureWorktree to its main checkout's git common dir.
var linkedWorktrees sync.Map

// setupFakes is s with its subprocesses answered in process.
func setupFakes(s *installer) *installer {
	s.exec = func(c core.Call) core.Result {
		switch {
		case c.Name == "go" && len(c.Args) > 0 && c.Args[0] == "build":
			for i, a := range c.Args {
				if a == "-o" && i+1 < len(c.Args) {
					if err := os.WriteFile(c.Args[i+1], []byte(fakeGuard), 0o755); err != nil {
						return core.Result{Err: err}
					}
					return core.Result{}
				}
			}
		case c.Name == "git" && len(c.Args) > 2 && c.Args[0] == "-C" && c.Args[2] == "rev-parse":
			common, ok := linkedWorktrees.Load(c.Args[1])
			if !ok {
				return core.Result{Code: 128, Stderr: []byte("fatal: not a git repository\n")}
			}
			if slices.Contains(c.Args, "--git-common-dir") {
				return core.Result{Stdout: []byte(common.(string) + "\n")}
			}
			return core.Result{Stdout: []byte(common.(string) + "/worktrees/wt\n")}
		}
		return core.Result{Code: 2, Stderr: []byte(fmt.Sprintf("unexpected %s %v\n", c.Name, c.Args))}
	}
	return s
}

// runFakeSetup is runSetup with setupFakes.
func runFakeSetup(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	s := setupFakes(&installer{repo: getenv("FLOW_SETUP_REPO_ROOT"), stdout: stdout, stderr: stderr})
	return s.run(args, getenv)
}

// repoRoot is this checkout, the parent of stats/.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeFile(t *testing.T, p string, mode os.FileMode, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // WriteFile's mode is umask-masked
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fixtureRepo is a minimal agents repo the test fully controls.
func fixtureRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "stats"), 0o755); err != nil { // goBuild's working directory
		t.Fatal(err)
	}
	files := map[string]string{
		"skills/demo-skill/SKILL.md": "# demo skill\n",
		"CLAUDE.md":                  "# fixture CLAUDE.md\n",
		"rules/agent-baseline.md":    "# fixture agent baseline\n\nBODY-BASELINE\n",
	}
	for p, body := range files {
		writeFile(t, filepath.Join(d, p), 0o644, body)
	}
	return d
}

// install runs `flow setup args...` from repo into home and returns the exit code and the combined
// output. extra adds environment entries (SETUP_REAL_HOME).
func install(t *testing.T, repo, home string, extra map[string]string, args ...string) (int, string) {
	t.Helper()
	env := map[string]string{
		"HOME":                 home,
		"FLOW_SETUP_REPO_ROOT": repo,
		"FLOW_SETUP_ARGV0":     "setup.sh",
		"FLOW_STATE_DIR":       t.TempDir(),
	}
	for k, v := range extra {
		env[k] = v
	}
	var out bytes.Buffer
	code := runFakeSetup(args, func(k string) string { return env[k] }, &out, &out)
	return code, out.String()
}

func mustInstall(t *testing.T, repo, home string, args ...string) string {
	t.Helper()
	code, out := install(t, repo, home, nil, args...)
	if code != 0 {
		t.Fatalf("setup %v exited %d:\n%s", args, code, out)
	}
	return out
}

func mustContain(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s: missing %q", what, w)
		}
	}
}

func mustNotContain(t *testing.T, what, text string, bad ...string) {
	t.Helper()
	for _, b := range bad {
		if strings.Contains(text, b) {
			t.Errorf("%s: carries %q and must not", what, b)
		}
	}
}

func mustSymlink(t *testing.T, ps ...string) {
	t.Helper()
	for _, p := range ps {
		if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is not a symlink", p)
		}
	}
}

func mustExecutable(t *testing.T, ps ...string) {
	t.Helper()
	for _, p := range ps {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s is not an executable file", p)
		}
	}
}

func mustBeAbsent(t *testing.T, ps ...string) {
	t.Helper()
	for _, p := range ps {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s exists and must not", p)
		}
	}
}

// entries is the sorted non-dot entry names of dir.
func entries(dir string) []string {
	es, _ := os.ReadDir(dir)
	var names []string
	for _, e := range es {
		if !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestSetupGlobalInstallsFixtureRepo(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	out := mustInstall(t, repo, home, "global")
	t.Run("the baseline is the only rules file and CLAUDE.md is not written", func(t *testing.T) {
		rules := filepath.Join(home, ".claude/rules")
		if got := entries(rules); !slices.Equal(got, []string{"agent-baseline.md"}) {
			t.Errorf("installed rules = %v, want only agent-baseline.md", got)
		}
		mustSymlink(t, filepath.Join(rules, "agent-baseline.md"))
		mustBeAbsent(t, filepath.Join(home, ".claude/CLAUDE.md"))
	})
	t.Run("hooks are built and an unregistered one is reported with its snippet", func(t *testing.T) {
		mustExecutable(t, filepath.Join(home, ".claude/hooks/flow-guard-hook"))
		mustBeAbsent(t, filepath.Join(home, ".claude/hooks/enforce-agent-baseline.py"))
		mustContain(t, "the install output", out,
			"dispatch-tracker hook is installed but NOT registered",
			"block-unsafe-commands hook is installed but NOT registered",
			`.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true`,
			`.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true`)
	})
	t.Run("the Antigravity half installs too", func(t *testing.T) {
		ag := filepath.Join(home, ".gemini/config")
		mustSymlink(t, filepath.Join(home, ".claude/skills/demo-skill"), filepath.Join(ag, "skills/demo-skill"), filepath.Join(ag, "rules/agent-baseline.md"))
		mustExecutable(t, filepath.Join(ag, "hooks/flow-guard-hook"), filepath.Join(home, ".local/bin/flow-guard"))
		mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "BODY-BASELINE")
		mustContain(t, "hooks.json", readFile(t, filepath.Join(ag, "hooks.json")), "flow-dispatch-tracker")
	})
	t.Run("no retired harness directory is written", func(t *testing.T) {
		mustBeAbsent(t, filepath.Join(home, ".cursor"), filepath.Join(home, ".codex"))
	})
}

func TestSetupGlobalLeavesRetiredHarnessDirsAlone(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".cursor/rules/old.mdc"), 0o644, "old cursor rule\n")
	writeFile(t, filepath.Join(home, ".codex/AGENTS.md"), 0o644, "old codex block\n")
	mustInstall(t, fixtureRepo(t), home, "global")
	if got := readFile(t, filepath.Join(home, ".cursor/rules/old.mdc")); got != "old cursor rule\n" {
		t.Errorf("~/.cursor was written: %q", got)
	}
	if got := readFile(t, filepath.Join(home, ".codex/AGENTS.md")); got != "old codex block\n" {
		t.Errorf("~/.codex was written: %q", got)
	}
	if got := entries(filepath.Join(home, ".cursor")); !slices.Equal(got, []string{"rules"}) {
		t.Errorf("~/.cursor gained entries: %v", got)
	}
}

func TestSetupGlobalInstallsTheRealRepo(t *testing.T) {
	repo, home := repoRoot(t), t.TempDir()
	mustInstall(t, repo, home, "global")

	t.Run("every skill links and resolves", func(t *testing.T) {
		var want []string
		for _, dir := range []string{"skills"} {
			for _, n := range entries(filepath.Join(repo, dir)) {
				if isDir(filepath.Join(repo, dir, n)) {
					want = append(want, n)
				}
			}
		}
		slices.Sort(want)
		skills := filepath.Join(home, ".claude/skills")
		got := entries(skills)
		if !slices.Equal(got, want) || len(want) == 0 {
			t.Errorf("installed skills = %v, want %v", got, want)
		}
		for _, n := range got {
			if !isLink(filepath.Join(skills, n)) || !isDir(filepath.Join(skills, n)) {
				t.Errorf("%s is not a resolvable symlink to a directory", n)
			}
		}
	})
	t.Run("no symlink dangles", func(t *testing.T) {
		_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type()&fs.ModeSymlink != 0 && !exists(p) {
				t.Errorf("dangling symlink %s", p)
			}
			return nil
		})
	})
	t.Run("the rules reach both harnesses", func(t *testing.T) {
		const rule = "Scope names the module moved"
		mustContain(t, "the linked rules", readFile(t, filepath.Join(home, ".claude/rules/agent-baseline.md")), rule)
		mustContain(t, "AGENTS.md", readFile(t, filepath.Join(home, ".gemini/config/AGENTS.md")), rule)
	})
	t.Run("the flow-<effort> agents install without model and without forking tools", func(t *testing.T) {
		agents := filepath.Join(home, ".claude/agents")
		for _, effort := range []string{"low", "medium", "high", "xhigh"} {
			link := filepath.Join(agents, "flow-"+effort+".md")
			mustSymlink(t, link)
			b := readFile(t, link)
			if !regexp.MustCompile(`(?m)^effort: ` + effort + `$`).MatchString(b) {
				t.Errorf("%s frontmatter missing 'effort: %s'", link, effort)
			}
			if regexp.MustCompile(`(?m)^model: `).MatchString(b) {
				t.Errorf("%s frontmatter carries a 'model:' line", link)
			}
			if !regexp.MustCompile(`(?m)^tools: `).MatchString(b) {
				t.Errorf("%s frontmatter has no 'tools:' allowlist", link)
			} else if regexp.MustCompile(`(?m)^tools: .*(Agent|Task)`).MatchString(b) {
				t.Errorf("%s 'tools:' grants Agent or Task: a dispatched role must not fork", link)
			}
		}
		if got := len(entries(agents)); got != 4 {
			t.Errorf("%d agents installed, want 4", got)
		}
	})
}

func TestSetupMovesAPreexistingSkillDirOutOfTheSkillsTree(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	stale := filepath.Join(home, ".claude/skills/demo-skill")
	writeFile(t, filepath.Join(stale, "SKILL.md"), 0o644, "# stale copy\nSENTINEL-PREEXISTING-SKILL\n")
	mustInstall(t, repo, home, "global")
	mustSymlink(t, stale)
	// `<name>.bak` beside it would still be found by a SKILL.md walk: two loadable skills of one name.
	mustBeAbsent(t, stale+".bak")
	kept, _ := filepath.Glob(filepath.Join(home, ".claude/skills-backup/demo-skill-*/SKILL.md"))
	if len(kept) != 1 {
		t.Fatalf("want one preserved copy outside the skills tree, got %v", kept)
	}
	mustContain(t, "the preserved copy", readFile(t, kept[0]), "SENTINEL-PREEXISTING-SKILL")
	mustNotContain(t, "the linked skill", readFile(t, filepath.Join(stale, "SKILL.md")), "SENTINEL-PREEXISTING-SKILL")
}

func TestSetupChecksTheRegisteredHooksTimeout(t *testing.T) {
	home := t.TempDir()
	settings := filepath.Join(home, ".claude/settings.json")
	writeFile(t, settings, 0o644, `{"hooks":{"PreToolUse":[
  {"matcher":"*","hooks":[{"type":"command","command":"\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true"}]},
  {"matcher":"Agent|Task","hooks":[{"type":"command","command":"\"$HOME/.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true","timeout":300}]}
]}}`)
	out := mustInstall(t, fixtureRepo(t), home, "global")
	mustContain(t, "the install output", out, "block-unsafe-commands hook is registered in "+settings+` without "timeout": 300`)
	mustNotContain(t, "the install output", out, "dispatch-tracker hook is registered in")
}

func TestSetupAntigravityInstallsSkillsRulesAndHooks(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	mustInstall(t, repo, home, "antigravity")
	ag := filepath.Join(home, ".gemini/config")
	mustSymlink(t, filepath.Join(ag, "skills/demo-skill"), filepath.Join(ag, "rules/agent-baseline.md"))
	mustExecutable(t, filepath.Join(ag, "hooks/flow-guard-hook"), filepath.Join(home, ".local/bin/flow-guard"))
	mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "BODY-BASELINE")
	var hooks map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ag, "hooks.json"))), &hooks); err != nil {
		t.Fatalf("hooks.json invalid JSON: %v", err)
	}
	for _, k := range []string{"flow-dispatch-tracker", "flow-block-unsafe-commands"} {
		if _, ok := hooks[k]; !ok {
			t.Errorf("hooks.json missing %q", k)
		}
	}
	mustBeAbsent(t, filepath.Join(home, ".claude"))
}

func TestSetupAntigravityKeepsUserContentAndRefusesBadJSON(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	ag := filepath.Join(home, ".gemini/config")
	writeFile(t, filepath.Join(ag, "AGENTS.md"), 0o644, "# My personal notes\n")
	writeFile(t, filepath.Join(ag, "hooks.json"), 0o644, `{"my-custom-hook":{"PreInvocation":[{"type":"command","command":"echo hi"}]}}`+"\n")
	mustInstall(t, repo, home, "antigravity")
	mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "# My personal notes", claudeMDBegin)
	var hooks map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ag, "hooks.json"))), &hooks); err != nil {
		t.Fatalf("hooks.json invalid JSON: %v", err)
	}
	for k, want := range map[string]bool{"my-custom-hook": true, "flow-dispatch-tracker": true} {
		if _, ok := hooks[k]; ok != want {
			t.Errorf("hooks.json key %q present = %v, want %v", k, ok, want)
		}
	}

	bad := t.TempDir()
	writeFile(t, filepath.Join(bad, ".gemini/config/hooks.json"), 0o644, "{not json")
	if code, _ := install(t, repo, bad, nil, "antigravity"); code == 0 {
		t.Error("a malformed hooks.json was not refused")
	}
	mustBeAbsent(t, filepath.Join(bad, ".gemini/config/skills"))
}

// fixtureWorktree returns a linked worktree of main with main's files, registered in
// linkedWorktrees so the fake `git rev-parse` names main's .git as its common dir.
func fixtureWorktree(t *testing.T, main string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "wt")
	if err := os.CopyFS(wt, os.DirFS(main)); err != nil {
		t.Fatal(err)
	}
	realMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	linkedWorktrees.Store(wt, filepath.Join(realMain, ".git"))
	t.Cleanup(func() { linkedWorktrees.Delete(wt) })
	return wt
}

func TestSetupRefusesALinkedWorktreeIntoTheRealHome(t *testing.T) {
	main := fixtureRepo(t)
	wt := fixtureWorktree(t, main)
	realMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	asReal := map[string]string{"SETUP_REAL_HOME": home}

	for _, mode := range []string{"global", "antigravity"} {
		code, out := install(t, wt, home, asReal, mode)
		if code == 0 {
			t.Errorf("%s from a linked worktree exited 0", mode)
		}
		mustContain(t, mode+" refusal", out, filepath.Join(realMain, "setup.sh")+" "+mode)
	}
	mustBeAbsent(t, filepath.Join(home, ".claude"), filepath.Join(home, ".gemini"))

	if code, out := install(t, main, home, asReal, "global"); code != 0 {
		t.Fatalf("global from the main checkout exited %d:\n%s", code, out)
	}
	mustInstall(t, wt, t.TempDir(), "global") // a sandboxed home is not the operator's
}

// homeFiles maps every file and link under home, by relative path, to its content or link target.
func homeFiles(t *testing.T, home string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(home, p)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			out[rel], err = os.Readlink(p)
			return err
		}
		out[rel] = readFile(t, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSetupGlobalRemovesTheClaudeBlock(t *testing.T) {
	const block = claudeMDBegin + "\nold rules\n" + claudeMDEnd + "\n"
	for _, c := range []struct{ name, before, after string }{
		{"text before and after", "# Mine\r\n\nABOVE  \n\n", "\n\nBELOW without a final newline"},
		{"nothing else", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, home := fixtureRepo(t), t.TempDir()
			target := filepath.Join(home, ".claude/CLAUDE.md")
			original := c.before + block + c.after
			writeFile(t, target, 0o640, original)
			// The first install's copy, older than the text above: the removal needs its own.
			writeFile(t, target+".flow.bak", 0o640, "first install\n")

			mustInstall(t, repo, home, "global")
			if got := readFile(t, target); got != c.before+c.after {
				t.Errorf("CLAUDE.md = %q, want %q", got, c.before+c.after)
			}
			copies, _ := filepath.Glob(target + ".*-*.bak")
			if len(copies) != 1 || readFile(t, copies[0]) != original {
				t.Fatalf("backups = %v, want one holding the original", copies)
			}
			for _, p := range []string{target, copies[0]} {
				if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o640 {
					t.Errorf("%s does not keep mode 640", p)
				}
			}
			after := homeFiles(t, home)
			mustInstall(t, repo, home, "global")
			if got := homeFiles(t, home); !reflect.DeepEqual(got, after) {
				t.Errorf("a second run changed the home:\n%q\nwant\n%q", got, after)
			}
		})
	}

	t.Run("no block", func(t *testing.T) {
		home := t.TempDir()
		target := filepath.Join(home, ".claude/CLAUDE.md")
		writeFile(t, target, 0o644, "# Mine\n")
		mustInstall(t, fixtureRepo(t), home, "global")
		if got := readFile(t, target); got != "# Mine\n" {
			t.Errorf("CLAUDE.md changed: %q", got)
		}
		if copies, _ := filepath.Glob(target + ".*"); len(copies) != 0 {
			t.Errorf("an untouched file was backed up: %v", copies)
		}
	})

	t.Run("a symlinked file is written through", func(t *testing.T) {
		home := t.TempDir()
		real, target := filepath.Join(home, "dotfiles/CLAUDE.md"), filepath.Join(home, ".claude/CLAUDE.md")
		writeFile(t, real, 0o644, "# Mine\n"+block)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, target); err != nil {
			t.Fatal(err)
		}
		mustInstall(t, fixtureRepo(t), home, "global")
		mustSymlink(t, target)
		if got := readFile(t, real); got != "# Mine\n" {
			t.Errorf("the link's target = %q", got)
		}
	})
}

func TestSetupMalformedDelimitersAbortWithTheTargetUntouched(t *testing.T) {
	repo := fixtureRepo(t)
	b, e := claudeMDBegin, claudeMDEnd
	for _, c := range []struct{ name, body, hint string }{
		// End above begin counts 1 and 1, which is what made it dangerous.
		{"reversed", "# My own notes\nkeep-me-above\n\n" + e + "\ngenerated-looking content\n" + b + "\n\n# More\nkeep-me-below\n", "not one begin followed by one end"},
		{"duplicated", "# My own notes\n\n" + b + "\nfirst block\n" + e + "\n\n" + b + "\nsecond block\n" + e + "\n", ""},
		// The installer matches LF-terminated lines, so CRLF markers count zero and would append.
		{"crlf", "# My own notes\r\n\r\n" + b + "\r\nold block\r\n" + e + "\r\n", "Convert the file to LF endings"},
		// A lone marker once took the append branch, which never converges (1/0 became 2/1 became 3/2).
		{"lone begin", "# My own notes\n\n" + b + "\nhalf a block\n", ""},
		{"lone end", "# My own notes\n\nhalf a block\n" + e + "\n", ""},
	} {
		for _, run := range []struct{ command, file string }{
			{"global", ".claude/CLAUDE.md"},
			{"global", ".gemini/config/AGENTS.md"},
			{"antigravity", ".gemini/config/AGENTS.md"},
		} {
			t.Run(c.name+" in "+run.file+" under "+run.command, func(t *testing.T) {
				home := t.TempDir()
				target := filepath.Join(home, run.file)
				writeFile(t, target, 0o644, c.body)
				code, out := install(t, repo, home, nil, run.command)
				if code == 0 {
					t.Error("the run did not abort")
				}
				mustContain(t, "the abort", out, c.hint)
				if got := homeFiles(t, home); !reflect.DeepEqual(got, map[string]string{run.file: c.body}) {
					t.Errorf("the refused run wrote into the home: %q", got)
				}
			})
		}
	}
}

func TestSetupAgentsMDRunsConverge(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	target := filepath.Join(home, ".gemini/config/AGENTS.md")
	var run2 string
	for run := 1; run <= 3; run++ {
		mustInstall(t, repo, home, "global")
		body := readFile(t, target)
		if n := strings.Count(body, claudeMDBegin+"\n"); n != 1 {
			t.Errorf("run %d: %d begin markers", run, n)
		}
		if n := strings.Count(body, claudeMDEnd+"\n"); n != 1 {
			t.Errorf("run %d: %d end markers", run, n)
		}
		if run == 2 {
			run2 = body
		}
		if run == 3 && body != run2 {
			t.Error("run 3 changed AGENTS.md from run 2")
		}
	}
}

func TestSetupKeepsHandWrittenContentModeAndFirstBackup(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	target := filepath.Join(home, ".gemini/config/AGENTS.md")
	// Mode 640 matches nothing the installer creates on its own, so a wholesale rewrite or a
	// redirect-made backup cannot land on it by accident.
	original := "# My own global instructions\n\nHANDWRITTEN-ABOVE.\n"
	writeFile(t, target, 0o640, original)

	mustInstall(t, repo, home, "global")
	if got := readFile(t, target+".flow.bak"); got != original {
		t.Errorf("the pre-install backup is not the original: %q", got)
	}
	// Content after the end marker is what the reversed-delimiter defect destroyed.
	f, err := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nHANDWRITTEN-BELOW.\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	var run2 string
	for run := 2; run <= 3; run++ {
		mustInstall(t, repo, home, "global")
		body := readFile(t, target)
		mustContain(t, "AGENTS.md", body, "HANDWRITTEN-ABOVE", "HANDWRITTEN-BELOW")
		for _, p := range []string{target, target + ".flow.bak"} {
			if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 {
				t.Errorf("run %d: %s mode %o, want 640", run, p, fi.Mode().Perm())
			}
		}
		if got := readFile(t, target+".flow.bak"); got != original {
			t.Errorf("run %d overwrote the pre-install backup: %q", run, got)
		}
		if run == 2 {
			run2 = body
		} else if body != run2 {
			t.Error("run 3 changed the file from run 2")
		}
	}
}

func TestSetupBacksUpUserTextAroundABlockItRefreshes(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	target := filepath.Join(home, ".gemini/config/AGENTS.md")
	original := "# Mine\n" + claudeMDBegin + "\nold rules\n" + claudeMDEnd + "\n"
	writeFile(t, target, 0o644, original)
	mustInstall(t, repo, home, "global")
	if got := readFile(t, target+".flow.bak"); got != original {
		t.Errorf("the backup is not the original: %q", got)
	}
}

func TestSetupRefusesABadBaselineBeforeInstallingAnything(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, baseline string){
		"unreadable": func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		},
		"empty":                    func(t *testing.T, p string) { writeFile(t, p, 0o644, "\n \n") },
		"holding an end delimiter": func(t *testing.T, p string) { writeFile(t, p, 0o644, "# Rules\n"+claudeMDEnd+"\n") },
		"holding a delimiter":      func(t *testing.T, p string) { writeFile(t, p, 0o644, "# Rules\n"+claudeMDBegin+"\n") },
	} {
		for _, mode := range []string{"global", "antigravity"} {
			t.Run(name+" "+mode, func(t *testing.T) {
				repo, home := fixtureRepo(t), t.TempDir()
				breakIt(t, filepath.Join(repo, "rules/agent-baseline.md"))
				code, out := install(t, repo, home, nil, mode)
				if code == 0 {
					t.Error("the run did not abort")
				}
				mustContain(t, "the abort", out, "agent-baseline.md")
				if got, _ := os.ReadDir(home); len(got) != 0 {
					t.Errorf("the refused run wrote into the home: %v", got)
				}
			})
		}
	}
}

func TestSetupReinstallPrunesDeletedSourceLinks(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	doomed := map[string]string{
		"skills/doomed-skill/SKILL.md": "---\nname: doomed-skill\n---\nbody\n",
		"agents/doomed-agent.md":       "---\nname: doomed-agent\n---\nbody\n",
	}
	for p, body := range doomed {
		writeFile(t, filepath.Join(repo, p), 0o644, body)
	}
	mustInstall(t, repo, home, "global")
	links := []string{".claude/skills/doomed-skill", ".claude/agents/doomed-agent.md"}
	for _, l := range links {
		mustSymlink(t, filepath.Join(home, l))
	}
	// What an install that still had rules/global.mdc left behind.
	for _, l := range []string{".claude/rules/global.md", ".gemini/config/rules/global.md"} {
		if err := os.Symlink(filepath.Join(repo, "rules/global.mdc"), filepath.Join(home, l)); err != nil {
			t.Fatal(err)
		}
		links = append(links, l)
	}

	// What an install that still had commands-claude/ left behind.
	commands := filepath.Join(home, ".claude/commands")
	if err := os.MkdirAll(commands, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "commands-claude/flow.md"), filepath.Join(commands, "flow.md")); err != nil {
		t.Fatal(err)
	}
	links = append(links, ".claude/commands/flow.md")

	// The user's own: a real file, and a BROKEN symlink pointing outside the repo, which looks like
	// a stale installer link unless the prune checks where it points.
	writeFile(t, filepath.Join(commands, "my-own-note.md"), 0o644, "mine\n")
	if err := os.Symlink(filepath.Join(t.TempDir(), "not-mounted/thing.md"), filepath.Join(commands, "user-own-broken.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, "skills/doomed-skill")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"agents/doomed-agent.md"} {
		if err := os.Remove(filepath.Join(repo, p)); err != nil {
			t.Fatal(err)
		}
	}
	mustInstall(t, repo, home, "global")

	for _, l := range links {
		mustBeAbsent(t, filepath.Join(home, l))
	}
	if !isRegular(filepath.Join(commands, "my-own-note.md")) {
		t.Error("a real file the user put there was pruned")
	}
	mustSymlink(t, filepath.Join(commands, "user-own-broken.md"), filepath.Join(home, ".claude/skills/demo-skill"))
}

func TestSetupRefusesRetiredModes(t *testing.T) {
	repo := fixtureRepo(t)
	for _, mode := range []string{"cursor", "codex", "all", "skills", "claude-code"} {
		t.Run(mode, func(t *testing.T) {
			home, proj := t.TempDir(), t.TempDir()
			code, out := install(t, repo, home, nil, mode, proj)
			if code == 0 {
				t.Error("exited 0")
			}
			mustContain(t, "the refusal", out, "Choose: global")
			if got := entries(proj); len(got) != 0 {
				t.Errorf("wrote into the project: %v", got)
			}
			if got := entries(home); len(got) != 0 {
				t.Errorf("wrote into the home: %v", got)
			}
		})
	}
}

func TestSetupInstallsTheGuardBinaryAndLeavesTheUsersOwnFiles(t *testing.T) {
	repo, home := fixtureRepo(t), t.TempDir()
	bin := filepath.Join(home, ".local/bin")
	own := "#!/bin/sh\necho mine\n"
	writeFile(t, filepath.Join(bin, "mine.sh"), 0o755, own)

	mustInstall(t, repo, home, "global")
	mustExecutable(t, filepath.Join(bin, "flow-guard"))
	if got := readFile(t, filepath.Join(bin, "mine.sh")); got != own {
		t.Errorf("an unrelated file changed: %q", got)
	}

	// A regular file in flow-guard's place is replaced by the symlink to flow; a re-run leaves it.
	other := t.TempDir()
	writeFile(t, filepath.Join(other, ".local/bin/flow-guard"), 0o755, "#!/bin/sh\necho users own flow-guard\n")
	mustInstall(t, repo, other, "global")
	link := filepath.Join(other, ".local/bin/flow-guard")
	if to, err := os.Readlink(link); err != nil || to != "flow" {
		t.Errorf("flow-guard = %q, %v; want a symlink to flow", to, err)
	}
	before, _ := os.Lstat(link)
	mustInstall(t, repo, other, "global")
	if after, _ := os.Lstat(link); !os.SameFile(before, after) {
		t.Errorf("a re-run replaced the flow-guard symlink")
	}
}

// A failed build of flow leaves the real flow-guard in place rather than swapping it for a link at
// a flow that was not built.
func TestInstallGuardBinaryKeepsFlowGuardWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "flow-guard"), 0o755, "old guard\n")
	var out bytes.Buffer
	s := &installer{repo: t.TempDir(), stdout: &out, stderr: &out}
	s.exec = func(core.Call) core.Result { return core.Result{Code: 1, Stderr: []byte("build failed\n")} }
	s.installGuardBinary(bin)
	if _, err := os.Readlink(filepath.Join(bin, "flow-guard")); err == nil {
		t.Fatalf("flow-guard became a link after a failed build: %s", out.String())
	}
	if got := readFile(t, filepath.Join(bin, "flow-guard")); got != "old guard\n" {
		t.Errorf("flow-guard = %q, want the old guard kept", got)
	}
}
