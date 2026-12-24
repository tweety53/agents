package main

// `flow setup <global|antigravity> [--register-hooks]` — the installer behind setup.sh, which only
// builds this binary from its own checkout and execs it (FLOW_SETUP_REPO_ROOT names that checkout,
// FLOW_SETUP_ARGV0 the path setup.sh was invoked as).
//
//	./setup.sh global                         # user-level install (~/.claude + ~/.gemini/config)
//	./setup.sh global --register-hooks        # …and merge Claude Code hook registrations into settings.json
//	./setup.sh antigravity                    # Antigravity CLI user-level install only (~/.gemini/config)
//
// Exit 0 is a complete install; 1 is a refusal (an "ERROR:" line) or a run that skipped a build.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

const (
	claudeMDBegin = "<!-- flow:begin -->"
	claudeMDEnd   = "<!-- flow:end -->"
)

// setupDie is a refusal: runSetup prints it as an ERROR line and exits 1, as setup.sh's die did.
type setupDie string

type installer struct {
	repo           string
	exec           func(core.Call) core.Result // the git and go builds it runs
	stdout, stderr io.Writer
	skipped        int // binaries that could not be built; a skip is never a complete install
}

func (s *installer) die(format string, a ...any) { panic(setupDie(fmt.Sprintf(format, a...))) }
func (s *installer) info(format string, a ...any) {
	fmt.Fprintf(s.stdout, "→ %s\n", fmt.Sprintf(format, a...))
}
func (s *installer) warn(format string, a ...any) {
	fmt.Fprintf(s.stderr, "  ⚠ %s\n", fmt.Sprintf(format, a...))
}
func (s *installer) say(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(s.stdout, l)
	}
}

func runSetup(deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	s := &installer{
		repo:   getenv("FLOW_SETUP_REPO_ROOT"),
		exec:   deps.exec(),
		stdout: stdout,
		stderr: stderr,
	}
	return s.run(args, getenv)
}

// run is `flow setup args...` with s's repo, streams and seams.
func (s *installer) run(args []string, getenv func(string) string) (code int) {
	stdout, stderr := s.stdout, s.stderr
	defer func() {
		if r := recover(); r != nil {
			msg, ok := r.(setupDie)
			if !ok {
				panic(r)
			}
			fmt.Fprintf(stderr, "ERROR: %s\n", msg)
			code = 1
		}
	}()
	removeBootstrapBuild(getenv)
	// start-daemon is `make restart`'s start step (setup_daemon.go); it installs nothing, so it
	// needs no checkout.
	if len(args) > 0 && args[0] == "start-daemon" {
		return runStartDaemon(args[1:], getenv, stdout, stderr)
	}
	if s.repo == "" {
		s.die("flow setup runs through <agents repo>/setup.sh, which names the checkout to install from")
	}
	register := false
	var pos []string
	for _, a := range args {
		if a == "--register-hooks" {
			register = true
		} else {
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		s.die("Usage: %s global [--register-hooks] | antigravity", getenv("FLOW_SETUP_ARGV0"))
	}
	if len(pos) > 1 {
		s.die("Unknown harness '%s'. Choose: global | antigravity (no project directory)", strings.Join(pos, " "))
	}
	if !isDir(filepath.Join(s.repo, "skills")) {
		s.die("skills/ directory not found at %s", filepath.Join(s.repo, "skills"))
	}
	switch pos[0] {
	case "global":
		s.refuseLinkedWorktreeIntoRealHome(getenv, "global")
		s.installGlobal(getenv("HOME"), register)
	case "antigravity":
		if register {
			s.die("--register-hooks applies to global only: antigravity writes hooks.json directly")
		}
		s.refuseLinkedWorktreeIntoRealHome(getenv, "antigravity")
		s.installAntigravity(getenv("HOME"))
	default:
		s.die("Unknown harness '%s'. Choose: global | antigravity (no project directory)", pos[0])
	}
	// A run that could not build something is not a successful install, and a caller (CI, a
	// Makefile, a human reading $?) must be able to tell without parsing the output.
	if s.skipped > 0 {
		return 1
	}
	return 0
}

// removeBootstrapBuild deletes the temporary directory setup.sh built this binary into — first
// thing, so a refusal leaves nothing behind either; a running binary may be unlinked. Only a
// directory named flow-setup.* holding this very executable is ever removed.
func removeBootstrapBuild(getenv func(string) string) {
	if getenv("FLOW_SETUP_REPO_ROOT") == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "flow" || !strings.HasPrefix(filepath.Base(filepath.Dir(exe)), "flow-setup.") {
		return
	}
	_ = os.RemoveAll(filepath.Dir(exe))
}

// linkedWorktreeCommonDir is the main checkout's git common dir when s.repo is a linked worktree,
// "" for a main checkout or a directory git cannot read.
func (s *installer) linkedWorktreeCommonDir() string {
	common := s.exec(core.Call{Name: "git", Args: []string{"-C", s.repo, "rev-parse", "--path-format=absolute", "--git-common-dir"}})
	if common.Err != nil || common.Code != 0 {
		return ""
	}
	gitDir := s.exec(core.Call{Name: "git", Args: []string{"-C", s.repo, "rev-parse", "--absolute-git-dir"}})
	c := strings.TrimSpace(string(common.Stdout))
	if strings.TrimSpace(string(gitDir.Stdout)) == c {
		return ""
	}
	return c
}

// refuseLinkedWorktreeIntoRealHome: a global install into the operator's own home links it into
// this checkout, so from a linked worktree every session's rules break the moment cleanup removes
// it. A sandboxed $HOME — every test and sandbox-diff run — is not the operator's and installs as
// before. The home is the password database's, SETUP_REAL_HOME standing in for it in a test.
func (s *installer) refuseLinkedWorktreeIntoRealHome(getenv func(string) string, mode string) {
	realHome := getenv("SETUP_REAL_HOME")
	if realHome == "" {
		if u, err := user.Current(); err == nil {
			realHome = u.HomeDir
		}
	}
	if getenv("HOME") != realHome {
		return
	}
	if c := s.linkedWorktreeCommonDir(); c != "" {
		s.die("%s is a linked worktree — a global install from it breaks when it is removed. Run from the main checkout: %s/setup.sh %s", s.repo, filepath.Dir(c), mode)
	}
}

// --- filesystem predicates, each the bash test it replaces ---

func isDir(p string) bool     { fi, err := os.Stat(p); return err == nil && fi.IsDir() }            // [[ -d ]]
func isRegular(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().IsRegular() } // [[ -f ]]
func exists(p string) bool    { _, err := os.Stat(p); return err == nil }                           // [[ -e ]]
func isLink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// glob lists dir's non-hidden entries in name order, as the shell's `dir/*` does.
func glob(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// --- links ---

// link is one symlink of the install: dest points at src.
type link struct{ src, dest string }

// refuseOccupied refuses the run when a path to link holds anything but a symlink: replacing it
// would destroy the user's own file or directory.
func (s *installer) refuseOccupied(links []link) {
	var occupied []string
	for _, l := range links {
		fi, err := os.Lstat(l.dest)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			s.die("cannot check %s: %v", l.dest, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			occupied = append(occupied, l.dest)
		}
	}
	if len(occupied) > 0 {
		s.die("a real file or directory is where the installer links — nothing was installed.\n"+
			"  Move it aside, then re-run:\n  %s", strings.Join(occupied, "\n  "))
	}
}

// linkAll creates every link in dir, replacing a symlink already at its path.
func (s *installer) linkAll(dir string, links []link) {
	s.mkdirAll(dir)
	for _, l := range links {
		if isLink(l.dest) {
			if err := os.Remove(l.dest); err != nil {
				s.die("rm: %s: %v", l.dest, err)
			}
		}
		if err := os.Symlink(l.src, l.dest); err != nil {
			s.die("ln: %s: %v", l.dest, err)
		}
		fmt.Fprintf(s.stdout, "  ✓ symlinked %s\n", filepath.Base(l.dest))
	}
}

// finishBanner closes an install mode. A run that skipped an item is not a complete install and
// must not look like one; the count is taken since the baseline so each mode reports its own skips.
func (s *installer) finishBanner(label string, before int) {
	if n := s.skipped - before; n > 0 {
		fmt.Fprintf(s.stdout, "⚠ %s setup completed with %d skipped — see the warnings above. Those items are NOT installed.\n", label, n)
	} else {
		fmt.Fprintf(s.stdout, "✅ %s setup complete.\n", label)
	}
}

func (s *installer) mkdirAll(dir string) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		s.die("mkdir: %s: %v", dir, err)
	}
}

func (s *installer) skillLinks(dest string) []link {
	var out []link
	for _, p := range glob(filepath.Join(s.repo, "skills")) {
		if isDir(p) {
			out = append(out, link{p + "/", filepath.Join(dest, filepath.Base(p))})
		}
	}
	return out
}

func (s *installer) agentLinks(dest string) []link {
	var out []link
	for _, p := range glob(filepath.Join(s.repo, "agents")) {
		if strings.HasSuffix(p, ".md") && isRegular(p) {
			out = append(out, link{p, filepath.Join(dest, filepath.Base(p))})
		}
	}
	return out
}

// ruleLinks links the baseline, the only rules file.
func (s *installer) ruleLinks(dest string) []link {
	return []link{{s.baselinePath(), filepath.Join(dest, "agent-baseline.md")}}
}

func (s *installer) installSkills(dest string) {
	s.info("Installing project skills into %s", dest)
	s.linkAll(dest, s.skillLinks(dest))
}

func (s *installer) installAgents(dest string) {
	s.info("Installing agent definitions into %s", dest)
	s.linkAll(dest, s.agentLinks(dest))
}

func (s *installer) installRules(dest string) {
	s.info("Installing the rules into %s", dest)
	s.linkAll(dest, s.ruleLinks(dest))
}

func (s *installer) baselinePath() string {
	return filepath.Join(s.repo, "rules", "agent-baseline.md")
}

// --- the managed block ---

// renderManagedBlock wraps the baseline in the flow delimiters. It refuses a baseline that is
// unreadable, empty or holds a delimiter: inlined, a delimiter would end or restart the block
// early, and the next run would replace the wrong span.
func (s *installer) renderManagedBlock() string {
	file := s.baselinePath()
	raw, err := os.ReadFile(file)
	if err != nil {
		s.die("cannot read the rules in %s: %v", file, err)
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		s.die("%s is empty, so no rules would be installed", file)
	}
	if strings.Contains(body, claudeMDBegin) || strings.Contains(body, claudeMDEnd) {
		s.die("%s contains a flow block delimiter. Remove it, then re-run.", file)
	}
	return claudeMDBegin + "\n" +
		"<!-- Generated by agents/setup.sh. Do not edit inside this block: it is\n" +
		"     rewritten on every install. Put your own notes outside the delimiters. -->\n\n" +
		body + "\n\n" + claudeMDEnd + "\n"
}

// preflightManagedBlock refuses, before any step of the run writes, a parent that is not a
// directory and a target that is a directory or unreadable.
func (s *installer) preflightManagedBlock(target string) {
	dir := filepath.Dir(target)
	if exists(dir) && !isDir(dir) {
		s.die("%s exists but is not a directory. That path must be the harness's\n"+
			"  configuration directory. Move or remove the file, then re-run.", dir)
	}
	if isDir(target) {
		s.die("%s is a directory, but it must be the harness's\n"+
			"  agent instruction FILE. Move the directory aside, then re-run.", target)
	}
	s.readManagedBlocks(target)
}

// span is the byte range [start, end) of a flow block, both delimiter lines included.
type span struct{ start, end int }

// readManagedBlocks returns target's content, nil when it does not exist, and its complete flow
// blocks: the last LF-terminated begin line before the first end line after it. Any other marker is
// the user's text.
func (s *installer) readManagedBlocks(target string) ([]byte, []span) {
	raw, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		s.die("cannot read %s to look for the managed flow block: %v", target, err)
	}
	return raw, managedBlocks(raw)
}

// managedBlocks finds the complete flow blocks of raw.
func managedBlocks(raw []byte) []span {
	var blocks []span
	start, off := -1, 0
	for _, l := range strings.SplitAfter(string(raw), "\n") {
		next := off + len(l)
		switch strings.TrimSuffix(l, "\n") {
		case claudeMDBegin:
			start = off
		case claudeMDEnd:
			if start >= 0 {
				blocks = append(blocks, span{start, next})
				start = -1
			}
		}
		off = next
	}
	return blocks
}

// removeManagedBlocks deletes every complete flow block from target and leaves every other byte as
// it is. Claude Code loads ~/.claude/rules/ itself, so a block there is a second copy. When the
// markers left behind would pair up, and the next run delete the text between them, it removes
// nothing.
func (s *installer) removeManagedBlocks(target string) {
	raw, blocks := s.readManagedBlocks(target)
	if len(blocks) == 0 {
		return
	}
	var kept []byte
	from := 0
	for _, b := range blocks {
		kept = append(kept, raw[from:b.start]...)
		from = b.end
	}
	kept = append(kept, raw[from:]...)
	if len(managedBlocks(kept)) > 0 {
		s.warn("%s left as it is: without its flow block, the stray %s above it and %s below it\n"+
			"    would read as a flow block around your own text. Remove the stray lines, then re-run.", target, claudeMDBegin, claudeMDEnd)
		return
	}
	s.rewrite(target, kept)
	s.info("Removed the managed flow block from %s", target)
}

// installManagedBlock rewrites only the first complete flow block of target, or appends one when it
// holds none.
func (s *installer) installManagedBlock(target, block string) {
	s.mkdirAll(filepath.Dir(target))
	raw, blocks := s.readManagedBlocks(target)
	switch {
	case len(raw) == 0:
		s.rewrite(target, []byte(block))
		s.info("Wrote managed flow block to %s", target)
	case len(blocks) == 0:
		s.rewrite(target, []byte(string(raw)+"\n"+block))
		s.info("Appended managed flow block to %s", target)
	default:
		b := blocks[0]
		s.rewrite(target, []byte(string(raw[:b.start])+block+string(raw[b.end:])))
		s.info("Refreshed managed flow block in %s", target)
	}
}

func (s *installer) rewrite(target string, content []byte) {
	if err := writeAtomic(target, content); err != nil {
		s.die("%v", err)
	}
}

// --- global ---

// installGuardBinary builds cmd/flow into bin (~/.local/bin, already on PATH) and makes
// bin/flow-guard a symlink to it, so the `flow-guard <name>` the skills cite runs the guard runner
// of the binary built from this checkout, refreshed by every reinstall. A failed build leaves flow-guard as it was: swapped to a link at a
// flow that was not built, it would dangle or run a stale binary.
func (s *installer) installGuardBinary(bin string) {
	s.mkdirAll(bin)
	if !s.goBuild(filepath.Join(bin, "flow"), "./cmd/flow", "no `flow-guard <name>` the skills cite runs") {
		return
	}
	link := filepath.Join(bin, "flow-guard")
	if to, err := os.Readlink(link); err == nil && to == "flow" {
		return
	}
	tmp := fmt.Sprintf("%s.%d", link, os.Getpid())
	_ = os.Remove(tmp)
	err := os.Symlink("flow", tmp)
	if err == nil {
		err = os.Rename(tmp, link)
	}
	if err != nil {
		_ = os.Remove(tmp)
		s.die("cannot link %s to flow: %v", link, err)
	}
}

func (s *installer) installGlobal(home string, register bool) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	claudeMD := filepath.Join(home, ".claude/CLAUDE.md")
	settings := filepath.Join(home, ".claude/settings.json")
	s.info("Setting up flow for Claude Code under %s", home)

	// PREFLIGHT — everything that can refuse this run refuses BEFORE the first symlink.
	block := s.renderManagedBlock()
	s.preflightManagedBlock(claudeMD)
	agDir := filepath.Join(home, ".gemini/config")
	s.preflightAntigravity(home)
	s.refuseOccupied(slices.Concat(
		s.skillLinks(filepath.Join(home, ".claude/skills")),
		s.agentLinks(filepath.Join(home, ".claude/agents")),
		s.ruleLinks(filepath.Join(home, ".claude/rules")),
		s.antigravityLinks(home),
	))
	if register {
		if err := checkSettings(settings); err != nil {
			s.die("%v", err)
		}
	}

	s.installSkills(filepath.Join(home, ".claude/skills"))
	s.installAgents(filepath.Join(home, ".claude/agents"))
	s.installRules(filepath.Join(home, ".claude/rules"))
	s.removeManagedBlocks(claudeMD) // after the link, so the rules are never absent
	s.installHooks(filepath.Join(home, ".claude"), register)
	s.installGuardBinary(filepath.Join(home, ".local/bin"))
	s.installAntigravityFiles(home, block)
	s.say("")
	s.finishBanner("Global", before)
	s.say(
		"   Claude Code:",
		"     Skills   → "+home+"/.claude/skills/",
		"     Agents   → "+home+"/.claude/agents/",
		"     Rules    → "+home+"/.claude/rules/agent-baseline.md",
		"     Hooks    → "+home+"/.claude/hooks/ — registered only if settings.json names them.",
		"   Antigravity CLI:",
		"     Skills   → "+agDir+"/skills/ (also registers /flow and /flow-interactive slash commands)",
		"     Rules    → the managed block in "+filepath.Join(agDir, "AGENTS.md"),
		"                and "+agDir+"/rules/agent-baseline.md",
		"     Hooks    → "+agDir+"/hooks/flow-guard-hook + "+filepath.Join(agDir, "hooks.json"),
		"   Scripts  → "+home+"/.local/bin/flow-guard",
		"   Source   → "+s.repo,
		"   Every link above points back into that directory, so global agent behavior",
		"   follows whatever is checked out there. Install from a stable main checkout —",
		"   from a git worktree or feature branch the links break when it is removed.",
	)
}

// installAntigravity is `./setup.sh antigravity`: the Antigravity CLI half alone, plus
// ~/.local/bin/flow-guard.
func (s *installer) installAntigravity(home string) {
	if home == "" {
		s.die("HOME must be set")
	}
	before := s.skipped
	agDir := filepath.Join(home, ".gemini/config")
	managed := filepath.Join(agDir, "AGENTS.md")
	hooksJSON := filepath.Join(agDir, "hooks.json")

	block := s.renderManagedBlock()
	s.preflightAntigravity(home)
	s.refuseOccupied(s.antigravityLinks(home))
	s.installAntigravityFiles(home, block)
	s.installGuardBinary(filepath.Join(home, ".local/bin"))
	s.say("")
	s.finishBanner("Antigravity CLI", before)
	s.say(
		"   Skills   → "+agDir+"/skills/ (also registers /flow and /flow-interactive slash commands)",
		"   Rules    → the managed block in "+managed,
		"              and "+agDir+"/rules/agent-baseline.md",
		"   Hooks    → "+agDir+"/hooks/flow-guard-hook + "+hooksJSON,
		"   Scripts  → "+home+"/.local/bin/flow-guard",
		"   Source   → "+s.repo,
	)
}

// preflightAntigravity refuses the ~/.gemini/config files the install could not write into.
func (s *installer) preflightAntigravity(home string) {
	agDir := filepath.Join(home, ".gemini/config")
	s.preflightManagedBlock(filepath.Join(agDir, "AGENTS.md"))
	if err := checkAntigravityHooksJSON(filepath.Join(agDir, "hooks.json")); err != nil {
		s.die("%v", err)
	}
}

// antigravityLinks is every link `./setup.sh antigravity` creates, ~/.local/bin/flow-guard included.
func (s *installer) antigravityLinks(home string) []link {
	agDir := filepath.Join(home, ".gemini/config")
	return slices.Concat(
		s.skillLinks(filepath.Join(agDir, "skills")),
		s.ruleLinks(filepath.Join(agDir, "rules")),
		[]link{{"flow", filepath.Join(home, ".local/bin/flow-guard")}},
	)
}

// installAntigravityFiles installs skills (which Antigravity CLI also exposes as slash commands),
// rules (AGENTS.md + rules/), and hooks (hooks/flow-guard-hook + hooks.json) under ~/.gemini/config.
func (s *installer) installAntigravityFiles(home, block string) {
	agDir := filepath.Join(home, ".gemini/config")
	s.info("Setting up flow for Antigravity CLI under %s", agDir)
	s.installSkills(filepath.Join(agDir, "skills"))
	s.installRules(filepath.Join(agDir, "rules"))
	s.installAntigravityHooks(agDir)
	s.installManagedBlock(filepath.Join(agDir, "AGENTS.md"), block)
}

func antigravityHookCommand(name string) string {
	return `"$HOME/.gemini/config/hooks/flow-guard-hook" hook ` + name + " || true"
}

func checkAntigravityHooksJSON(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if isDir(path) {
		return fmt.Errorf("%s is a directory, not a hooks.json file — move it aside and re-run", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %v", path, err)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil || root == nil {
		return fmt.Errorf("%s is not a valid JSON object — fix it by hand and re-run", path)
	}
	return nil
}

func (s *installer) installAntigravityHooks(agDir string) {
	hooksDir := filepath.Join(agDir, "hooks")
	s.info("Installing Antigravity CLI hooks into %s", hooksDir)
	s.mkdirAll(hooksDir)
	s.goBuild(filepath.Join(hooksDir, "flow-guard-hook"), "./cmd/flow-guard-hook", "every hook registered on it lets its event through")
	hooksJSON := filepath.Join(agDir, "hooks.json")
	if err := mergeAntigravityHooksJSON(hooksJSON); err != nil {
		s.die("%v", err)
	}
	s.info("Updated Antigravity CLI hook registrations in %s", hooksJSON)
}

func antigravityFlowHooks() map[string]any {
	grouped := func(matcher, name string) []any {
		return []any{map[string]any{
			"matcher": matcher,
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": antigravityHookCommand(name),
				"timeout": 300,
			}},
		}}
	}
	return map[string]any{
		"flow-dispatch-tracker": map[string]any{
			"PreToolUse": grouped("invoke_subagent", "dispatch-tracker"),
		},
		"flow-block-unsafe-commands": map[string]any{
			"PreToolUse": grouped("edit_file|write_file|run_command", "block-unsafe-commands"),
		},
	}
}

func mergeAntigravityHooksJSON(path string) error {
	root := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &root); err != nil || root == nil {
			return fmt.Errorf("%s is not a valid JSON object — fix it by hand and re-run", path)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot read %s: %v", path, err)
	}
	for k, v := range antigravityFlowHooks() {
		root[k] = v
	}
	enc, err := encodeJSON(root)
	if err != nil {
		return fmt.Errorf("encode %s: %v", path, err)
	}
	return writeAtomic(path, enc)
}

// hookReg is one registration a check's snippet describes: a command entry under event, in a
// group carrying matcher ("" for none), with timeout (0 for none).
type hookReg struct {
	event, matcher string
	timeout        int
}

// hookCheck is one registration check: identifier is what a registered entry's command contains; warning lines name the settings file as {settings}.
type hookCheck struct {
	identifier, label string
	warning           []string
	snippet           string
	regs              []hookReg // the hook entries the snippet registers
}

func hookCommand(name string) string {
	return `"$HOME/.claude/hooks/flow-guard-hook" hook ` + name + " || true"
}

var hookChecks = func() []hookCheck {
	return []hookCheck{
		{identifier: "dispatch-tracker", label: "dispatch-tracker",
			warning: []string{
				"  ⚠ The dispatch-tracker hook is installed but NOT registered, so nothing yet enforces",
				"    that subagent dispatches carry the rules, nor records their rows. Add this to \"hooks\" in {settings}:"},
			snippet: `
    "PreToolUse": [
      {
        "matcher": "Agent|Task",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true", "timeout": 300 }
        ]
      }
    ],
    "SubagentStop": [
      {
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook dispatch-tracker || true", "timeout": 300 }
        ]
      }
    ]`,
			regs: []hookReg{{event: "PreToolUse", matcher: "Agent|Task", timeout: 300}, {event: "SubagentStop", timeout: 300}}},
		{identifier: "block-unsafe-commands", label: "block-unsafe-commands",
			warning: []string{
				"  ⚠ The block-unsafe-commands hook is installed but NOT registered, so nothing yet stops",
				"    an agent editing, staging or committing in a main checkout on its default branch.",
				"    Add this entry to \"PreToolUse\" in {settings}:"},
			snippet: `
      {
        "matcher": "*",
        "hooks": [
          { "type": "command", "command": "\"$HOME/.claude/hooks/flow-guard-hook\" hook block-unsafe-commands || true", "timeout": 300 }
        ]
      }`,
			regs: []hookReg{{event: "PreToolUse", matcher: "*", timeout: 300}}},
	}
}()

// installHooks builds the hook binary into <claudeDir>/hooks and checks each registration in
// settings.json, printing the snippet for any it lacks. settings.json is the user's own file, so it
// is edited only on --register-hooks, which merges the registrations in first (and the checks then
// print nothing).
func (s *installer) installHooks(claudeDir string, register bool) {
	s.info("Installing hooks into %s/hooks", claudeDir)
	s.mkdirAll(filepath.Join(claudeDir, "hooks"))
	s.goBuild(filepath.Join(claudeDir, "hooks/flow-guard-hook"), "./cmd/flow-guard-hook", "every hook registered on it lets its event through")
	settings := filepath.Join(claudeDir, "settings.json")
	if register {
		if err := registerHooks(settings, s.stdout); err != nil {
			s.die("%v", err)
		}
	}
	for _, c := range hookChecks {
		s.warnUnregisteredHook(settings, c)
	}
}

// goBuild builds pkg from this checkout's stats/ to dest — cmd/flow-guard-hook, the binary every
// registration runs directly as `"<dest>" hook <name> || true`, and cmd/flow, the `flow` on PATH
// that `flow-guard` links to. Each is built only from the main checkout this installer runs in, and every
// landing there is followed by this reinstall, so it needs no staleness check. The build goes to a
// pid-named file renamed into place, so nothing execs a half-written binary; GOOS, GOARCH and
// GOFLAGS are removed, so a cross-compiling shell never installs a foreign binary. A failed build
// warns with lost, what its absence costs, and leaves any earlier binary; it reports whether dest
// was built.
func (s *installer) goBuild(dest, pkg, lost string) bool {
	if _, err := exec.LookPath("go"); err != nil {
		s.warn("no go on PATH — %s not built, so %s", dest, lost)
		s.skipped++
		return false
	}
	tmp := fmt.Sprintf("%s.%d", dest, os.Getpid())
	r := s.exec(core.Call{
		Name: "go",
		Args: []string{"build", "-o", tmp, pkg},
		Dir:  filepath.Join(s.repo, "stats"),
		Env:  withoutEnv(os.Environ(), "GOOS", "GOARCH", "GOFLAGS"),
	})
	_, _ = s.stdout.Write(r.Stdout)
	_, _ = s.stderr.Write(r.Stderr)
	if r.Err == nil && r.Code == 0 {
		if err := os.Rename(tmp, dest); err == nil {
			s.info("Built %s", dest)
			return true
		}
	}
	_ = os.Remove(tmp)
	s.warn("could not build %s from %s/stats — %s", dest, s.repo, lost)
	s.skipped++
	return false
}

func withoutEnv(env []string, names ...string) []string {
	var out []string
next:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// warnUnregisteredHook prints a blank line, the check's warning lines, its snippet and a blank line
// when config does not name its identifier (a missing config included). A registered hook prints
// nothing, and "unregistered" never fails the install: the printed snippet is the user's whole
// remedy.
func (s *installer) warnUnregisteredHook(config string, c hookCheck) {
	if isRegular(config) {
		b, err := os.ReadFile(config)
		if err != nil {
			s.die("cannot read %s while checking it for the %s hook (%v).\n"+
				"  Its answer decides whether the hook is registered, and guessing 'no' or 'yes'\n"+
				"  would print the wrong remedy.", config, c.label, err)
		}
		if bytes.Contains(b, []byte(c.identifier)) {
			return
		}
	}
	fmt.Fprintln(s.stdout)
	for _, l := range c.warning {
		fmt.Fprintln(s.stdout, strings.ReplaceAll(l, "{settings}", config))
	}
	fmt.Fprintf(s.stdout, "%s\n\n", c.snippet)
}

// hasTimeout reports whether any object anywhere in v whose "command" names identifier carries
// "timeout" equal to want.
func hasTimeout(v any, identifier string, want float64) bool {
	for _, o := range commandObjects(v, identifier) {
		if n, ok := o["timeout"].(json.Number); ok {
			if f, err := n.Float64(); err == nil && f == want {
				return true
			}
		}
	}
	return false
}

// --- --register-hooks ---

// checkSettings refuses a settings.json registerHooks could not merge into — before any install
// step runs, so a refusal leaves the whole home untouched. A missing file is fine.
func checkSettings(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read %s: %v — --register-hooks refuses to merge into it", path, err)
	}
	if _, err := settingsRoot(b); err != nil {
		return fmt.Errorf("%s %v — --register-hooks refuses to rewrite it. Fix the file and re-run; it was not modified", path, err)
	}
	return nil
}

// settingsRoot decodes settings.json, requiring an object whose "hooks" (an object of arrays) and
// "permissions.allow" (an array) have the shapes a merge appends to.
func settingsRoot(b []byte) (map[string]any, error) {
	v, err := decodeJSON(b)
	if err != nil {
		return nil, fmt.Errorf("is not valid JSON (%v)", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("is not a JSON object")
	}
	if h, ok := root["hooks"]; ok {
		hooks, ok := h.(map[string]any)
		if !ok {
			return nil, errors.New(`has a "hooks" that is not an object`)
		}
		for k, groups := range hooks {
			if _, ok := groups.([]any); !ok {
				return nil, fmt.Errorf(`has a "hooks.%s" that is not an array`, k)
			}
		}
	}
	if p, ok := root["permissions"]; ok {
		perms, ok := p.(map[string]any)
		if !ok {
			return nil, errors.New(`has a "permissions" that is not an object`)
		}
		if a, ok := perms["allow"]; ok {
			if _, ok := a.([]any); !ok {
				return nil, errors.New(`has a "permissions.allow" that is not an array`)
			}
		}
	}
	return root, nil
}

// registerHooks merges every registration of hookChecks into the settings file at path, printing
// one line per registration. A hook entry counts as present when an object under its event names
// the hook in its "command" (its timeout is set when the registration pins one it lacks); the
// permission when permissions.allow holds it. Everything else in the file — every foreign key,
// hook and matcher, every array in its order, every number as written — is kept; object keys are
// written sorted. Nothing changed: nothing written.
func registerHooks(path string, out io.Writer) error {
	b, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot read %s: %v — --register-hooks refuses to merge into it", path, err)
	}
	root := map[string]any{}
	if existed {
		if root, err = settingsRoot(b); err != nil {
			return fmt.Errorf("%s %v — --register-hooks refuses to rewrite it. Fix the file and re-run; it was not modified", path, err)
		}
	}
	fmt.Fprintf(out, "→ Registering hooks in %s\n", path)
	if !mergeRegistrations(root, out) {
		return nil
	}
	enc, err := encodeJSON(root)
	if err != nil {
		return fmt.Errorf("encode %s: %v — not modified", path, err)
	}
	return writeAtomic(path, enc)
}

// writeAtomic writes b to a temp file beside path and renames it into place, so a reader never
// sees a half-written file. An existing file keeps its mode; a symlinked one is written through.
func writeAtomic(path string, b []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	} else if to, lerr := os.Readlink(path); lerr == nil && errors.Is(err, os.ErrNotExist) {
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(path), to)
		}
		return writeAtomic(to, b) // a dangling link: create the file it names
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot stat %s: %v — not modified", path, err)
	}
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".%s.tmp.%d", filepath.Base(path), os.Getpid()))
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return fmt.Errorf("cannot write %s: %v — %s not modified", tmp, err, path)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("cannot rename %s onto %s: %v — not modified", tmp, path, err)
	}
	return nil
}

// mergeRegistrations applies every registration to root, reporting each, and says whether any
// changed it.
func mergeRegistrations(root map[string]any, out io.Writer) bool {
	changed := false
	for _, c := range hookChecks {
		for _, r := range c.regs {
			hooks := object(root, "hooks")
			groups, _ := hooks[r.event].([]any)
			found := commandObjects(groups, c.identifier)
			switch {
			case len(found) == 0:
				entry := map[string]any{"type": "command", "command": hookCommand(c.identifier)}
				if r.timeout > 0 {
					entry["timeout"] = json.Number(strconv.Itoa(r.timeout))
				}
				group := map[string]any{"hooks": []any{entry}}
				if r.matcher != "" {
					group["matcher"] = r.matcher
				}
				hooks[r.event] = append(groups, group)
				fmt.Fprintf(out, "  ✓ added %s hook %s\n", r.event, c.identifier)
				changed = true
			case r.timeout > 0 && !hasTimeout(groups, c.identifier, float64(r.timeout)):
				for _, o := range found {
					o["timeout"] = json.Number(strconv.Itoa(r.timeout))
				}
				fmt.Fprintf(out, "  ✓ set \"timeout\": %d on %s hook %s\n", r.timeout, r.event, c.identifier)
				changed = true
			default:
				fmt.Fprintf(out, "  – %s hook %s already present\n", r.event, c.identifier)
			}
		}
	}
	return changed
}

// commandObjects lists every object under v whose "command" names identifier.
func commandObjects(v any, identifier string) []map[string]any {
	var out []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if cmd, ok := v["command"].(string); ok && strings.Contains(cmd, identifier) {
			out = append(out, v)
		}
		for _, e := range v {
			out = append(out, commandObjects(e, identifier)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, commandObjects(e, identifier)...)
		}
	}
	return out
}

// object returns the object at key k of o, adding an empty one when absent.
func object(o map[string]any, k string) map[string]any {
	if v, ok := o[k].(map[string]any); ok {
		return v
	}
	v := map[string]any{}
	o[k] = v
	return v
}

// decodeJSON decodes b keeping every number as written (json.Number), refusing trailing data.
func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the top-level value")
	}
	return v, nil
}

// encodeJSON writes v indented by two spaces, as Claude Code writes settings.json, with no HTML
// escaping and a closing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return buf.Bytes(), err
}
