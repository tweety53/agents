package setuptest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/smoke"
)

func (g *group) runSetupArgs(repo, home string, args ...string) {
	g.t.Helper()
	proj := filepath.Join(g.dir, "cwd")
	if err := setupRefusal(home, proj); err != nil {
		g.t.Fatal(err)
	}
	mkdirAll(g.t, proj)
	g.log = filepath.Join(g.dir, fmt.Sprintf("log-%d-args.txt", g.seq))
	f, err := os.Create(g.log)
	if err != nil {
		g.t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(runCtx)
	if dl, ok := g.t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(runCtx, dl.Add(-5*time.Second))
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(repo, "setup.sh"), args...)
	cmd.Dir = proj
	cmd.Env = append(withHome(os.Environ(), home), g.env...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	g.rc = 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			g.t.Fatalf("cannot run setup.sh: %v", err)
		}
		g.rc = ee.ExitCode()
	}
}

func TestSkillsOnlySyncAntigravity(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()

	g.runSetupArgs(repoRoot, home, "skills", "antigravity")
	g.assertRCZero("skills antigravity succeeds", g.rc, g.log)

	dest := filepath.Join(home, ".gemini/config/skills")
	ents, err := os.ReadDir(filepath.Join(repoRoot, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() || e.Name()[0] == '.' {
			continue
		}
		link := filepath.Join(dest, e.Name())
		g.assertSymlink("skill "+e.Name()+" is linked", link)
		target, err := os.Readlink(link)
		if err != nil {
			t.Fatal(err)
		}
		g.assertEq("skill "+e.Name()+" points into repo", filepath.Join(repoRoot, "skills", e.Name())+"/", target)
	}

	g.assertAbsent("no ~/.claude created", filepath.Join(home, ".claude"))
	g.assertAbsent("no ~/.local/bin created", filepath.Join(home, ".local/bin"))
	g.assertAbsent("no rules linked under ~/.gemini/config", filepath.Join(home, ".gemini/config/rules"))
}

func TestSkillsOnlySyncClaudeCode(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	home := g.newHome()

	g.runSetupArgs(fixture, home, "skills", "claude-code")
	g.assertRCZero("skills claude-code succeeds", g.rc, g.log)

	g.assertSymlink("demo-skill is linked", filepath.Join(home, ".claude/skills/demo-skill"))
	g.assertAbsent("no CLAUDE.md written", filepath.Join(home, ".claude/CLAUDE.md"))
	g.assertAbsent("no rules installed", filepath.Join(home, ".claude/rules"))
	g.assertAbsent("no commands installed", filepath.Join(home, ".claude/commands"))
	g.assertAbsent("no agents installed", filepath.Join(home, ".claude/agents"))
	g.assertAbsent("no hooks installed", filepath.Join(home, ".claude/hooks"))
	g.assertAbsent("no shims installed", filepath.Join(home, ".local/bin"))
}

func TestSkillsOnlyPrunesDeletedSkillAndKeepsUserEntries(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	fx := filepath.Join(g.dir, "fixture-repo-skills-prune")
	if err := makeFixtureRepo(fx, false); err != nil {
		t.Fatal(err)
	}
	g.seedFile(filepath.Join(fx, "skills/doomed-skill/SKILL.md"), 0o644, "---\nname: doomed-skill\n---\nbody\n")
	home := g.newHome()

	g.runSetupArgs(fx, home, "skills", "antigravity")
	g.assertRCZero("first skills sync succeeds", g.rc, g.log)
	dest := filepath.Join(home, ".gemini/config/skills")
	g.assertSymlink("doomed-skill is linked", filepath.Join(dest, "doomed-skill"))

	// User-owned directory and broken external symlink must survive pruning.
	g.seedFile(filepath.Join(dest, "my-skill/SKILL.md"), 0o644, "mine\n")
	if err := os.Symlink(filepath.Join(g.dir, "elsewhere/other-skill"), filepath.Join(dest, "external-broken")); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(filepath.Join(fx, "skills/doomed-skill")); err != nil {
		t.Fatal(err)
	}
	g.runSetupArgs(fx, home, "skills", "antigravity")
	g.assertRCZero("re-sync after deletion succeeds", g.rc, g.log)
	g.assertAbsent("stale skill link is pruned", filepath.Join(dest, "doomed-skill"))
	g.assertSymlink("live skill link survives", filepath.Join(dest, "demo-skill"))
	g.assertFileExists("user skill survives", filepath.Join(dest, "my-skill/SKILL.md"))
	g.assertSymlink("user external broken symlink survives", filepath.Join(dest, "external-broken"))
}

func TestSkillsOnlyValidationAndRefusals(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)

	home := g.newHome()
	g.runSetupArgs(fixture, home, "skills")
	g.assertRCNonzero("skills without harness exits non-zero", g.rc)
	g.assertContains("usage names antigravity", g.log, "antigravity")

	home = g.newHome()
	g.runSetupArgs(fixture, home, "skills", "nonexistent")
	g.assertRCNonzero("skills with unknown harness exits non-zero", g.rc)
	g.assertContains("unknown harness lists choices", g.log, "antigravity")

	home = g.newHome()
	g.runSetupArgs(fixture, home, "skills", "antigravity", "--register-hooks")
	g.assertRCNonzero("--register-hooks refused for skills", g.rc)
	g.assertContains("refusal mentions global only", g.log, "--register-hooks applies to global only")
}

func TestSkillsOnlyRefusedFromLinkedWorktree(t *testing.T) {
	smoke.Heavy(t)
	g := newGroup(t)
	main := filepath.Join(g.dir, "fixture-skills-main")
	if err := makeFixtureRepo(main, false); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(g.dir, "fixture-skills-wt")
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
	g.runSetupArgs(wt, home, "skills", "antigravity")
	g.assertRCNonzero("skills from linked worktree into real home refused", g.rc)
	g.assertContains("refusal names main checkout command", g.log, filepath.Join(main, "setup.sh")+" skills antigravity")
	g.assertAbsent("nothing linked into real home", filepath.Join(home, ".gemini/config/skills"))

	g.runSetupArgs(main, home, "skills", "antigravity")
	g.assertRCZero("skills from main checkout succeeds", g.rc, g.log)
}
