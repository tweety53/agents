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
// hook entry plus the permission.
func registrationCount() int {
	n := 0
	for _, c := range hookChecks {
		if c.permission != "" {
			n++
		}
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
      {"matcher": "Edit|Write|MultiEdit|NotebookEdit|Bash", "hooks": [{"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true"}]}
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
	if !strings.Contains(out, `  ✓ set "matcher": "*" on PreToolUse hook block-unsafe-commands`) {
		t.Fatalf("the block-unsafe hook's narrow matcher was not widened:\n%s", out)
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

// withoutFlowHooks is settings b with the permissions hookChecks allow and every hook entry whose
// command runs flow-guard-hook removed, then every group and event that removal empties — what is
// left is the part no flow install owns.
func withoutFlowHooks(t *testing.T, b []byte) any {
	t.Helper()
	v, err := decodeJSON(b)
	if err != nil {
		t.Fatalf("decode: %v\n%s", err, b)
	}
	root := v.(map[string]any)
	if perms, ok := root["permissions"].(map[string]any); ok {
		var allow []any
		for _, a := range perms["allow"].([]any) {
			if !slices.ContainsFunc(hookChecks, func(c hookCheck) bool { return c.permission != "" && a == c.permission }) {
				allow = append(allow, a)
			}
		}
		perms["allow"] = allow
	}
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
// unchanged — every key, value, matcher and array order — and a deleted flow hook gone.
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
	if strings.Contains(string(got), "enforce-agent-baseline") {
		t.Errorf("the deleted flow hook is still registered:\n%s", got)
	}
}

// A registration of a hook flow-guard-hook no longer has is removed: its entry, its group once
// empty, its event once empty. A foreign entry sharing the group stays.
func TestRegisterHooksRemovesDeletedHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	cmd := func(name string) string {
		return `{"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook ` + name + ` || true"}`
	}
	in := `{"hooks": {
    "PreToolUse": [
      {"matcher": "Agent|Task", "hooks": [` + cmd("enforce-agent-baseline") + `]},
      {"matcher": "Agent|Task", "hooks": [` + cmd("enforce-loop-dispatch") + `, {"type": "command", "command": "mine.sh"}]},
      {"hooks": [` + cmd("flow-session-activity") + `]}
    ],
    "PostToolUse": [{"matcher": "Read|Skill", "hooks": [` + cmd("flow-skill-load") + `]}],
    "UserPromptSubmit": [{"hooks": [` + cmd("flow-active-change") + `]}],
    "SessionEnd": [{"hooks": [` + cmd("flow-session-activity") + `]}],
    "SubagentStop": [{"hooks": [` + cmd("await-own-agents") + `]}]
  }}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runRegister(t, path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	s := string(got)
	for _, name := range removedHooks {
		if strings.Contains(s, " hook "+name+" ") {
			t.Errorf("%s still registered:\n%s", name, s)
		}
	}
	for _, want := range []string{"  ✓ removed SubagentStop hook await-own-agents", "  ✓ removed PreToolUse hook enforce-agent-baseline"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q line:\n%s", want, out)
		}
	}
	for _, gone := range []string{`"UserPromptSubmit"`, `"SessionEnd"`} {
		if strings.Contains(s, gone) {
			t.Errorf("emptied event %s kept:\n%s", gone, s)
		}
	}
	if !strings.Contains(s, `"command": "mine.sh"`) {
		t.Errorf("foreign entry sharing a group lost:\n%s", s)
	}
	assertAllRegistered(t, path)
}

// A group that is no object is left as it is, and a deleted
// hook's command ending at its name, with no `|| true`, is still removed.
func TestRegisterHooksRemovesDeletedHooksFromOddShapes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	in := `{"hooks": {
    "PreToolUse": ["x", {"hooks": [{"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook await-own-agents"}]}]
  }}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runRegister(t, path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	s := string(got)
	if strings.Contains(s, "hook await-own-agents") {
		t.Errorf("await-own-agents still registered:\n%s", s)
	}
	for _, want := range []string{`"x"`} {
		if !strings.Contains(s, want) {
			t.Errorf("user value %s lost:\n%s", want, s)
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
		if c.permission != "" {
			if !strings.Contains(c.snippet, `"`+c.permission+`"`) {
				t.Errorf("%s: snippet lacks %q", c.label, c.permission)
			}
			continue
		}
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

// TestLegacyJournalsWarnNamesEachFile: `flow setup global` warns, naming
// each file, while a pre-removal CLI's non-empty journal sits under the
// state root -- nothing replays it any more -- and stays silent for an
// empty one, a .setaside or a .lock.
func TestLegacyJournalsWarnNamesEachFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "proj-1234abcd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"kan-1.journal": "{}\n", "kan-1.journal.stage": "{}\n", "kan-2.journal.record": "{}\n",
		"kan-3.journal": "", "kan-4.journal.setaside": "{}\n", "kan-5.journal.lock": "x",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	warnLegacyJournals(root, &stderr)
	got := stderr.String()
	for _, want := range []string{"kan-1.journal\n", "kan-1.journal.stage\n", "kan-2.journal.record\n"} {
		if !strings.Contains(got, filepath.Join(dir, want)) {
			t.Errorf("warning %q does not name %s", got, want)
		}
	}
	for _, not := range []string{"kan-3", "kan-4", "kan-5"} {
		if strings.Contains(got, not) {
			t.Errorf("warning %q names %s", got, not)
		}
	}
	stderr.Reset()
	warnLegacyJournals(t.TempDir(), &stderr)
	if stderr.Len() != 0 {
		t.Errorf("an empty state root warned: %q", stderr.String())
	}
}

// A hook registered under a narrower matcher than its check's is warned about with the snippet.
func TestWarnUnregisteredHookNamesANarrowMatcher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	in := `{"hooks": {"PreToolUse": [{"matcher": "Edit|Bash", "hooks": [{"type": "command", "command": "` +
		`\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true", "timeout": 300}]}]}}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := &installer{stdout: &out, stderr: &out}
	for _, c := range hookChecks {
		if c.identifier == "block-unsafe-commands" {
			s.warnUnregisteredHook(path, c)
		}
	}
	if !strings.Contains(out.String(), `without "matcher": "*"`) {
		t.Fatalf("no matcher warning:\n%s", out.String())
	}
}

// A narrow-matcher group the user's own hook shares keeps its matcher and that hook; the flow
// entry moves to its own "*" group.
func TestRegisterHooksSplitsASharedNarrowGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	in := `{"hooks": {"PreToolUse": [{"matcher": "Edit|Bash", "hooks": [
  {"type": "command", "command": "mine.sh"},
  {"type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true", "timeout": 300}]}]}}`
	if err := os.WriteFile(path, []byte(in), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runRegister(t, path); err != nil {
		t.Fatal(err)
	}
	assertAllRegistered(t, path)
	b, _ := os.ReadFile(path)
	v, err := decodeJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	groups, _ := v.(map[string]any)["hooks"].(map[string]any)["PreToolUse"].([]any)
	var user, flow map[string]any
	for _, g := range groups {
		m := g.(map[string]any)
		if len(commandObjects(m, "mine.sh")) > 0 {
			user = m
		}
		if len(commandObjects(m, "block-unsafe-commands")) > 0 {
			flow = m
		}
	}
	if user == nil || user["matcher"] != "Edit|Bash" || len(user["hooks"].([]any)) != 1 {
		t.Fatalf("the user's group changed: %s", b)
	}
	if flow == nil || flow["matcher"] != "*" || len(flow["hooks"].([]any)) != 1 {
		t.Fatalf("the flow entry is not alone in a \"*\" group: %s", b)
	}
}

// --- runSetup end to end, in process ---
//
// Every case runs runSetup against a temp HOME with a getenv map, so nothing reads or writes the
// operator's home, and with setupFakes for its subprocesses: `go build -o dest` writes a stub
// flow-guard to dest, and `git rev-parse` answers from linkedWorktrees. The real build and git, and
// the hooks the installer registers actually running, are covered by stats/internal/setuptest
// (integration).

// fakeGuard is the stub `go build` writes; setupFakes' isGuardBuild recognises it.
const fakeGuard = "#!/bin/sh\n# fake flow-guard build\n"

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
	s.isGuardBuild = func(path string) bool {
		b, err := os.ReadFile(path)
		return err == nil && string(b) == fakeGuard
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

// fixtureRepo is a minimal agents repo the test fully controls: the real tree cannot host a rule
// whose body carries a block delimiter or an unterminated frontmatter. badRule adds the former.
func fixtureRepo(t *testing.T, badRule bool) string {
	t.Helper()
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "stats"), 0o755); err != nil { // goBuild's working directory
		t.Fatal(err)
	}
	files := map[string]string{
		"skills/demo-skill/SKILL.md": "# demo skill\n",
		"CLAUDE.md":                  "# fixture CLAUDE.md\n",
		"commands-claude/demo.md":    "# demo command\n",
		// Always-on: the one rule that must install.
		"rules/good-always.mdc": "---\ndescription: fixture always-on rule\nalwaysApply: true\n---\n\n# Good\nBODY-GOOD-ALWAYS\n",
		// Opt-in: declares false, must never install.
		"rules/opt-in-false.mdc": "---\ndescription: fixture opt-in rule\nalwaysApply: false\n---\n\n# OptIn\nBODY-OPT-IN\n",
		// Frontmatter that never closes: the `alwaysApply: true` below is prose, not a declaration.
		"rules/unterminated.mdc": "---\ndescription: fixture unterminated frontmatter\nalwaysApply: true\n\n# Unterminated\nBODY-UNTERMINATED\n",
		// A value that merely starts with `true` must not be read as `true`.
		"rules/tricky-prefix.mdc": "---\ndescription: fixture tricky value\nalwaysApply: true_for_kotlin_only\n---\n\n# Tricky\nBODY-TRICKY-PREFIX\n",
		// An always-on rule carrying a CORE excerpt: the block gets the core plus a pointer.
		"rules/cored.mdc":         "---\ndescription: fixture rule with a core excerpt\nalwaysApply: true\n---\n\n# Cored\n<!-- core -->\nBODY-CORE-EXCERPT\n<!-- /core -->\n\n## Detail\nBODY-AFTER-CORE\n",
		"rules/agent-baseline.md": "# fixture agent baseline\n",
	}
	if badRule {
		files["rules/bad-delimiter.mdc"] = "---\ndescription: fixture rule carrying a delimiter\nalwaysApply: true\n---\n\n# Bad\n" + claudeMDBegin + "\nBODY-BAD-DELIMITER\n"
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
	repo, home := fixtureRepo(t, false), t.TempDir()
	out := mustInstall(t, repo, home, "global")
	block := readFile(t, filepath.Join(home, ".claude/CLAUDE.md"))
	rules := filepath.Join(home, ".claude/rules")

	t.Run("only always-on rules install", func(t *testing.T) {
		// Two, exactly: an opt-in rule sneaking in under a new code path must trip a number.
		want := []string{"agent-baseline.md", "cored.md", "good-always.md"}
		if got := entries(rules); !slices.Equal(got, want) {
			t.Errorf("installed rules = %v, want %v", got, want)
		}
		mustContain(t, "the managed block", block, "BODY-GOOD-ALWAYS")
		mustNotContain(t, "the managed block", block, "BODY-OPT-IN", "BODY-UNTERMINATED", "BODY-TRICKY-PREFIX")
	})
	t.Run("a core excerpt goes in the block and the full text is linked", func(t *testing.T) {
		mustContain(t, "the managed block", block, "BODY-CORE-EXCERPT", "Full rule: `~/.claude/rules/cored.md`.")
		mustNotContain(t, "the managed block", block, "BODY-AFTER-CORE", "<!-- core -->")
		mustSymlink(t, filepath.Join(rules, "cored.md"), filepath.Join(rules, "agent-baseline.md"))
		mustContain(t, "the linked full text", readFile(t, filepath.Join(rules, "cored.md")), "BODY-AFTER-CORE")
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
		mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "Full rule: `~/.gemini/config/rules/cored.md`.")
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
	mustInstall(t, fixtureRepo(t, false), home, "global")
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

	t.Run("every skill and mod links and resolves", func(t *testing.T) {
		var want []string
		for _, dir := range []string{"skills", "mods"} {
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
	t.Run("flow-contracts is a skill, not inlined into the block", func(t *testing.T) {
		mustSymlink(t, filepath.Join(home, ".claude/skills/flow-contracts"))
		for _, f := range []string{"model-policy.md", "core.md"} {
			if !exists(filepath.Join(home, ".claude/skills/flow-contracts", f)) {
				t.Errorf("flow-contracts/%s is not installed", f)
			}
		}
		mustNotContain(t, "the managed block", readFile(t, filepath.Join(home, ".claude/CLAUDE.md")), `PROJECT_KEY="$(basename`)
	})
	t.Run("the global rules are carried whole and linked", func(t *testing.T) {
		block := readFile(t, filepath.Join(home, ".claude/CLAUDE.md"))
		mustContain(t, "the managed block", block, "Commit scope names the module moved")
		mustNotContain(t, "the managed block", block, "Full rule: `~/.claude/rules/")
		mustSymlink(t, filepath.Join(home, ".claude/rules/global.md"))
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
	repo, home := fixtureRepo(t, false), t.TempDir()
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
	out := mustInstall(t, fixtureRepo(t, false), home, "global")
	mustContain(t, "the install output", out, "block-unsafe-commands hook is registered in "+settings+` without "timeout": 300`)
	mustNotContain(t, "the install output", out, "dispatch-tracker hook is registered in")
}

func TestSetupAntigravityInstallsSkillsRulesAndHooks(t *testing.T) {
	repo, home := fixtureRepo(t, false), t.TempDir()
	mustInstall(t, repo, home, "antigravity")
	ag := filepath.Join(home, ".gemini/config")
	mustSymlink(t, filepath.Join(ag, "skills/demo-skill"), filepath.Join(ag, "rules/agent-baseline.md"))
	mustExecutable(t, filepath.Join(ag, "hooks/flow-guard-hook"), filepath.Join(home, ".local/bin/flow-guard"))
	mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "Full rule: `~/.gemini/config/rules/cored.md`.")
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

func TestSetupAntigravityKeepsUserContentPrunesStaleHooksAndRefusesBadJSON(t *testing.T) {
	repo, home := fixtureRepo(t, false), t.TempDir()
	ag := filepath.Join(home, ".gemini/config")
	writeFile(t, filepath.Join(ag, "AGENTS.md"), 0o644, "# My personal notes\n")
	writeFile(t, filepath.Join(ag, "hooks.json"), 0o644, `{"my-custom-hook":{"PreInvocation":[{"type":"command","command":"echo hi"}]},"flow-enforce-agent-baseline":{"PreToolUse":[]}}`+"\n")
	mustInstall(t, repo, home, "antigravity")
	mustContain(t, "AGENTS.md", readFile(t, filepath.Join(ag, "AGENTS.md")), "# My personal notes", claudeMDBegin)
	var hooks map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(ag, "hooks.json"))), &hooks); err != nil {
		t.Fatalf("hooks.json invalid JSON: %v", err)
	}
	for k, want := range map[string]bool{"my-custom-hook": true, "flow-enforce-agent-baseline": false, "flow-dispatch-tracker": true} {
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
	main := fixtureRepo(t, false)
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

	// guard-binary bakes nothing from a linked worktree, in any home.
	other := t.TempDir()
	out := mustInstall(t, wt, other, "guard-binary")
	mustContain(t, "guard-binary output", out, "linked worktree")
	mustBeAbsent(t, filepath.Join(other, ".local/bin/flow-guard"))
}

func TestSetupMalformedDelimitersAbortWithTheTargetUntouched(t *testing.T) {
	repo := fixtureRepo(t, false)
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
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			target := filepath.Join(home, ".claude/CLAUDE.md")
			writeFile(t, target, 0o644, c.body)
			code, out := install(t, repo, home, nil, "global")
			if code == 0 {
				t.Error("the run did not abort")
			}
			mustContain(t, "the abort", out, c.hint)
			if got := readFile(t, target); got != c.body {
				t.Errorf("the target changed:\n%q", got)
			}
			mustBeAbsent(t, target+".flow.bak")
		})
	}
}

func TestSetupGlobalRunsConverge(t *testing.T) {
	repo, home := fixtureRepo(t, false), t.TempDir()
	target := filepath.Join(home, ".claude/CLAUDE.md")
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
			t.Error("run 3 changed CLAUDE.md from run 2")
		}
	}
}

func TestSetupKeepsHandWrittenContentModeAndFirstBackup(t *testing.T) {
	repo, home := fixtureRepo(t, false), t.TempDir()
	target := filepath.Join(home, ".claude/CLAUDE.md")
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
		mustContain(t, "CLAUDE.md", body, "HANDWRITTEN-ABOVE", "HANDWRITTEN-BELOW")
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

func TestSetupAbortsBeforeInstallingAnything(t *testing.T) {
	for _, c := range []struct{ name, file, body, offender string }{
		{"a rule body carrying a delimiter", "", "", "bad-delimiter.mdc"},
		{"an unbalanced core marker", "rules/unbalanced.mdc", "---\ndescription: fixture unbalanced core\nalwaysApply: true\n---\n\n# Unbalanced\n<!-- core -->\nBODY-UNBALANCED\n", "unbalanced.mdc"},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, home := fixtureRepo(t, c.file == ""), t.TempDir()
			if c.file != "" {
				writeFile(t, filepath.Join(repo, c.file), 0o644, c.body)
			}
			code, out := install(t, repo, home, nil, "global")
			if code == 0 {
				t.Error("the run did not abort")
			}
			mustContain(t, "the abort", out, c.offender)
			// A partial install is the worst outcome: rules the block never receives, reproduced
			// identically by every later run.
			for _, p := range []string{".claude/skills", ".claude/commands", ".claude/rules", ".claude/CLAUDE.md"} {
				mustBeAbsent(t, filepath.Join(home, p))
			}
		})
	}
}

func TestSetupReinstallPrunesDeletedSourceLinks(t *testing.T) {
	repo, home := fixtureRepo(t, false), t.TempDir()
	doomed := map[string]string{
		"skills/doomed-skill/SKILL.md": "---\nname: doomed-skill\n---\nbody\n",
		"commands-claude/doomed.md":    "---\nname: /doomed\n---\nbody\n",
		"rules/doomed-rule.mdc":        "---\nalwaysApply: true\n---\nBODY-DOOMED-RULE\n",
		"agents/doomed-agent.md":       "---\nname: doomed-agent\n---\nbody\n",
	}
	for p, body := range doomed {
		writeFile(t, filepath.Join(repo, p), 0o644, body)
	}
	mustInstall(t, repo, home, "global")
	links := []string{".claude/skills/doomed-skill", ".claude/commands/doomed.md", ".claude/rules/doomed-rule.md", ".claude/agents/doomed-agent.md"}
	for _, l := range links {
		mustSymlink(t, filepath.Join(home, l))
	}

	// The user's own: a real file, and a BROKEN symlink pointing outside the repo, which looks like
	// a stale installer link unless the prune checks where it points.
	commands := filepath.Join(home, ".claude/commands")
	writeFile(t, filepath.Join(commands, "my-own-note.md"), 0o644, "mine\n")
	if err := os.Symlink(filepath.Join(t.TempDir(), "not-mounted/thing.md"), filepath.Join(commands, "user-own-broken.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, "skills/doomed-skill")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"commands-claude/doomed.md", "rules/doomed-rule.mdc", "agents/doomed-agent.md"} {
		if err := os.Remove(filepath.Join(repo, p)); err != nil {
			t.Fatal(err)
		}
	}
	mustInstall(t, repo, home, "global")

	for _, l := range links {
		mustBeAbsent(t, filepath.Join(home, l))
	}
	mustNotContain(t, "the managed block", readFile(t, filepath.Join(home, ".claude/CLAUDE.md")), "BODY-DOOMED-RULE")
	if !isRegular(filepath.Join(commands, "my-own-note.md")) {
		t.Error("a real file the user put there was pruned")
	}
	mustSymlink(t, filepath.Join(commands, "user-own-broken.md"), filepath.Join(home, ".claude/skills/demo-skill"), filepath.Join(commands, "demo.md"))
}

func TestSetupRefusesRetiredModes(t *testing.T) {
	repo := fixtureRepo(t, false)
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
	const marker = "# flow script shim — written by setup.sh global; do not edit"
	repo, home := fixtureRepo(t, false), t.TempDir()
	bin := filepath.Join(home, ".local/bin")
	writeFile(t, filepath.Join(bin, "check-plan-shape.sh"), 0o755, "#!/bin/sh\n"+marker+"\nexec '/old/scripts/check-plan-shape.sh' \"$@\"\n")
	writeFile(t, filepath.Join(bin, "flow-guard"), 0o755, "#!/bin/sh\n"+marker+"\nexec '/old/scripts/flow-guard' \"$@\"\n")
	own := "#!/bin/sh\necho mine\n"
	writeFile(t, filepath.Join(bin, "mine.sh"), 0o755, own)

	mustInstall(t, repo, home, "global")
	for _, name := range entries(bin) {
		if strings.Contains(readFile(t, filepath.Join(bin, name)), marker+"\n") {
			t.Errorf("marked shim %s is left", name)
		}
	}
	mustExecutable(t, filepath.Join(bin, "flow-guard"))
	mustBeAbsent(t, filepath.Join(bin, "check-plan-shape.sh"))
	if got := readFile(t, filepath.Join(bin, "mine.sh")); got != own {
		t.Errorf("an unmarked file changed: %q", got)
	}

	// A user's file in flow-guard's place is skipped, never overwritten: the run fails, the file stays.
	other := t.TempDir()
	userOwn := "#!/bin/sh\necho users own flow-guard\n"
	writeFile(t, filepath.Join(other, ".local/bin/flow-guard"), 0o755, userOwn)
	if code, _ := install(t, repo, other, nil, "global"); code != 1 {
		t.Errorf("a user's flow-guard: exit %d, want 1", code)
	}
	if got := readFile(t, filepath.Join(other, ".local/bin/flow-guard")); got != userOwn {
		t.Errorf("the user's flow-guard changed: %q", got)
	}

	// guard-binary (make restart's call) installs flow-guard alone.
	alone := t.TempDir()
	mustInstall(t, repo, alone, "guard-binary")
	mustExecutable(t, filepath.Join(alone, ".local/bin/flow-guard"))
	mustBeAbsent(t, filepath.Join(alone, ".claude"))
}
