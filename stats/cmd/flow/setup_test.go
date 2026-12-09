package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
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
	for _, gone := range []string{`"PostToolUse"`, `"UserPromptSubmit"`, `"SessionEnd"`} {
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
	code := runSetup([]string{"global", "--register-hooks"}, func(k string) string { return env[k] }, &out, &errb)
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
