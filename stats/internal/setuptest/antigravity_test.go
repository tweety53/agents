package setuptest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tweety53/agents/stats/internal/smoke"
)

func TestAntigravityInstallsSkillsRulesAndHooksOnly(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()

	g.runSetupArgs(repoRoot, home, "antigravity")
	g.assertRCZero("antigravity setup succeeds", g.rc, g.log)

	agDir := filepath.Join(home, ".gemini/config")
	g.assertSymlink("flow skill linked", filepath.Join(agDir, "skills/flow"))
	g.assertSymlink("be-brief full rule linked", filepath.Join(agDir, "rules-full/be-brief.md"))
	g.assertSymlink("agent-baseline linked", filepath.Join(agDir, "rules-full/agent-baseline.md"))
	g.assertExecutable("flow-guard-hook built", filepath.Join(agDir, "hooks/flow-guard-hook"))
	g.assertFileExists("AGENTS.md written", filepath.Join(agDir, "AGENTS.md"))
	g.assertContains("AGENTS.md points Full rule at rules-full", filepath.Join(agDir, "AGENTS.md"), "~/.gemini/config/rules-full/")
	g.assertFileExists("hooks.json written", filepath.Join(agDir, "hooks.json"))

	b, err := os.ReadFile(filepath.Join(agDir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]any
	if err := json.Unmarshal(b, &hooks); err != nil {
		t.Fatalf("hooks.json invalid JSON: %v", err)
	}
	for _, k := range []string{
		"flow-enforce-agent-baseline",
		"flow-enforce-loop-dispatch",
		"flow-block-unsafe-commands",
		"flow-active-change",
		"flow-session-activity",
		"flow-skill-load",
	} {
		if _, ok := hooks[k]; !ok {
			t.Errorf("hooks.json missing %q", k)
		}
	}

	g.assertAbsent("no ~/.claude created", filepath.Join(home, ".claude"))
	g.assertAbsent("no ~/.local/bin created", filepath.Join(home, ".local/bin"))
}

func TestAntigravityPreservesUserContentAndRefusesBadHooksJSON(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()
	agDir := filepath.Join(home, ".gemini/config")

	g.seedFile(filepath.Join(agDir, "AGENTS.md"), 0o644, "# My personal notes\n")
	g.seedFile(filepath.Join(agDir, "hooks.json"), 0o644, `{"my-custom-hook":{"PreInvocation":[{"type":"command","command":"echo hi"}]}}`+"\n")

	g.runSetupArgs(fixture, home, "antigravity")
	g.assertRCZero("antigravity over existing user files succeeds", g.rc, g.log)
	g.assertContains("user AGENTS.md content preserved", filepath.Join(agDir, "AGENTS.md"), "# My personal notes")
	g.assertContains("managed block appended", filepath.Join(agDir, "AGENTS.md"), begin)

	b, err := os.ReadFile(filepath.Join(agDir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]any
	if err := json.Unmarshal(b, &hooks); err != nil {
		t.Fatalf("hooks.json invalid JSON: %v", err)
	}
	if _, ok := hooks["my-custom-hook"]; !ok {
		t.Errorf("user hook key my-custom-hook was lost")
	}
	if _, ok := hooks["flow-enforce-agent-baseline"]; !ok {
		t.Errorf("flow hook key missing after merge")
	}

	// Malformed hooks.json must refuse before writing anything.
	badHome := g.newHome()
	badAG := filepath.Join(badHome, ".gemini/config")
	g.seedFile(filepath.Join(badAG, "hooks.json"), 0o644, "{not json")
	g.runSetupArgs(fixture, badHome, "antigravity")
	g.assertRCNonzero("malformed hooks.json refused", g.rc)
	g.assertAbsent("nothing linked on preflight refusal", filepath.Join(badAG, "skills"))
}

func TestAntigravityRefusedFromLinkedWorktree(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	main := filepath.Join(g.dir, "fixture-ag-main")
	if err := makeFixtureRepo(main, false); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(g.dir, "fixture-ag-wt")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "fixture"},
		{"worktree", "add", "-q", wt},
	} {
		if out, err := exec.Command("git", append([]string{"-C", main}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	home := g.newHome()
	g.env = []string{"SETUP_REAL_HOME=" + home}
	g.runSetupArgs(wt, home, "antigravity")
	g.assertRCNonzero("antigravity from linked worktree refused", g.rc)
	g.assertContains("refusal names main checkout command", g.log, filepath.Join(main, "setup.sh")+" antigravity")
	g.assertAbsent("nothing linked into real home", filepath.Join(home, ".gemini/config/skills"))

	g.runSetupArgs(main, home, "antigravity")
	g.assertRCZero("antigravity from main checkout succeeds", g.rc, g.log)
}

func TestGlobalInstallsBothClaudeCodeAndAntigravity(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()

	g.runSetup(fixture, home, "global", "")
	g.assertRCZero("global succeeds", g.rc, g.log)

	// Claude Code
	g.assertSymlink("claude skill linked", filepath.Join(home, ".claude/skills/demo-skill"))
	g.assertFileExists("claude CLAUDE.md written", filepath.Join(home, ".claude/CLAUDE.md"))
	g.assertExecutable("claude hook binary built", filepath.Join(home, ".claude/hooks/flow-guard-hook"))

	// Antigravity
	g.assertSymlink("antigravity skill linked", filepath.Join(home, ".gemini/config/skills/demo-skill"))
	g.assertSymlink("antigravity agent-baseline linked", filepath.Join(home, ".gemini/config/rules-full/agent-baseline.md"))
	g.assertFileExists("antigravity AGENTS.md written", filepath.Join(home, ".gemini/config/AGENTS.md"))
	g.assertExecutable("antigravity hook binary built", filepath.Join(home, ".gemini/config/hooks/flow-guard-hook"))
	g.assertFileExists("antigravity hooks.json written", filepath.Join(home, ".gemini/config/hooks.json"))
}

func TestClaudeCodeWithoutProjectDirInstallsUserLevelOnly(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()

	g.runSetupArgs(fixture, home, "claude-code")
	g.assertRCZero("claude-code without project dir succeeds", g.rc, g.log)

	g.assertSymlink("claude skill linked", filepath.Join(home, ".claude/skills/demo-skill"))
	g.assertFileExists("claude CLAUDE.md written", filepath.Join(home, ".claude/CLAUDE.md"))
	g.assertExecutable("claude hook binary built", filepath.Join(home, ".claude/hooks/flow-guard-hook"))
	g.assertExecutable("flow-guard shim written", filepath.Join(home, ".local/bin/flow-guard"))
	g.assertAbsent("no ~/.gemini created", filepath.Join(home, ".gemini"))
	g.assertAbsent("no project .claude created in cwd", filepath.Join(g.dir, "cwd/.claude"))
}
