package main

// `flow setup <global|antigravity> [--register-hooks]` — the installer behind setup.sh, which only
// builds this binary from its own checkout and execs it (FLOW_SETUP_REPO_ROOT names that checkout,
// FLOW_SETUP_ARGV0 the path setup.sh was invoked as).
//
//	./setup.sh global                         # user-level install (~/.claude + ~/.gemini/config)
//	./setup.sh global --register-hooks        # …and merge Claude Code hook registrations into settings.json
//	./setup.sh antigravity                    # Antigravity CLI user-level install only (~/.gemini/config)
//
// Exit 0 is a complete install; 1 is a refusal (an "ERROR:" line) or a run that SKIPPED an item.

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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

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
	skipped        int // items that could not be linked; a skip is never a complete install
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
	// A run that could not link something is not a successful install, and a caller (CI, a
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
func readable(p string) bool { return syscall.Access(p, 0x4) == nil }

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

// linkInto symlinks src at dest. An existing symlink is replaced. Anything else already at dest — a
// real file or a stale copied directory — is moved aside with a warning first: a link over a
// directory would nest inside it and leave the stale copy shadowing the install, and over a file it
// would destroy hand-written content. Success is only ever reported for a link actually created.
//
// Where "aside" is depends on what is being displaced:
//
//   - A FILE goes to `<dest>.bak`, safe because the harness globs `agents/*.md` and
//     `rules/*.md`, and `.bak` falls outside both globs.
//   - A DIRECTORY goes to a sibling `<parent>-backup/<name>-<timestamp>/`, OUTSIDE the scanned
//     tree: a skills directory is discovered by walking the tree for SKILL.md, so a
//     `flow-start.bak/` would stay live alongside the symlink — two loadable skills declaring the
//     same name.
func (s *installer) linkInto(src, dest, label string) {
	if isLink(dest) {
		if err := os.Remove(dest); err != nil {
			s.die("rm: %s: %v", dest, err)
		}
	} else if _, err := os.Lstat(dest); err == nil {
		var backup string
		if isDir(dest) {
			backup = filepath.Join(filepath.Dir(dest)+"-backup", filepath.Base(dest)+"-"+time.Now().Format("20060102-150405"))
			if err := os.MkdirAll(filepath.Dir(backup), 0o777); err != nil {
				s.die("mkdir: %s: %v", filepath.Dir(backup), err)
			}
		} else {
			backup = dest + ".bak"
		}
		if exists(backup) {
			s.warn("%s already exists and %s is taken — SKIPPED, nothing linked; move one aside and re-run", dest, backup)
			s.skipped++
			return
		}
		if err := os.Rename(dest, backup); err != nil {
			s.die("mv: %s: %v", dest, err)
		}
		s.warn("%s already existed — moved to %s before symlinking", dest, backup)
	}
	if err := os.Symlink(src, dest); err != nil {
		s.die("ln: %s: %v", dest, err)
	}
	fmt.Fprintf(s.stdout, "  ✓ symlinked %s\n", label)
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

// pruneStaleLinks removes symlinks in dir whose target no longer exists and whose stored target
// lies inside this repo. Installs are additive, so an entry deleted from this repo would otherwise
// leave its link behind — still matched by the harness's globs, offered and invoked. A link the
// user made to anywhere else is left alone however broken it looks: broken "at this moment" may be
// a volume that is not mounted. readlink, not realpath: the target does not exist to resolve.
func (s *installer) pruneStaleLinks(dir string) {
	if !isDir(dir) {
		return
	}
	if !readable(dir) {
		s.warn("cannot read %s — skipping the stale-link prune (fix its permissions and re-run)", dir)
		return
	}
	// `dir/*` then `dir/.[!.]*`: the visible entries first, then the hidden ones.
	ents, _ := os.ReadDir(dir)
	var visible, hidden []string
	for _, e := range ents {
		switch n := e.Name(); {
		case !strings.HasPrefix(n, "."):
			visible = append(visible, n)
		case !strings.HasPrefix(n, ".."):
			hidden = append(hidden, n)
		}
	}
	removed := 0
	for _, name := range append(visible, hidden...) {
		p := filepath.Join(dir, name)
		if !isLink(p) || exists(p) {
			continue
		}
		target, _ := os.Readlink(p)
		if !strings.HasPrefix(target, s.repo+"/") {
			continue
		}
		_ = os.Remove(p)
		removed++
		s.info("Pruned stale link %s (its source in this repo no longer exists)", name)
	}
	if removed > 0 {
		s.info("Pruned %d stale link(s) from %s", removed, dir)
	}
}

func (s *installer) mkdirAll(dir string) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		s.die("mkdir: %s: %v", dir, err)
	}
}

// linkEntries links every entry of srcDir accepted by keep into dest, the shell glob's order;
// a directory's link target carries the glob's trailing slash, as `dir/*/` yields it.
func (s *installer) linkEntries(srcDir, dest string, keep func(string) bool, dirs bool) {
	paths := glob(srcDir)
	if dirs { // `dir/*/` sorts its matches with the slash: "flow-x/" before "flow/"
		sort.Slice(paths, func(i, j int) bool { return paths[i]+"/" < paths[j]+"/" })
	}
	for _, p := range paths {
		if dirs {
			if !isDir(p) {
				continue
			}
			s.linkInto(p+"/", filepath.Join(dest, filepath.Base(p)), filepath.Base(p))
		} else if keep(p) && isRegular(p) {
			s.linkInto(p, filepath.Join(dest, filepath.Base(p)), filepath.Base(p))
		}
	}
}

func isMD(p string) bool { return strings.HasSuffix(p, ".md") }

func (s *installer) installSkills(dest string) {
	s.info("Installing project skills into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkEntries(filepath.Join(s.repo, "skills"), dest, nil, true)
}

func (s *installer) installAgents(dest string) {
	src := filepath.Join(s.repo, "agents")
	if !isDir(src) {
		return
	}
	s.info("Installing agent definitions into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkEntries(src, dest, isMD, false)
}

func (s *installer) baselinePath() string {
	return filepath.Join(s.repo, "rules", "agent-baseline.md")
}

// installRules links the baseline, the only rules file, into dest.
func (s *installer) installRules(dest string) {
	s.info("Installing the rules into %s", dest)
	s.mkdirAll(dest)
	s.pruneStaleLinks(dest)
	s.linkInto(s.baselinePath(), filepath.Join(dest, "agent-baseline.md"), "agent-baseline.md")
}

// copyFile is `cp` (a new file takes the source's mode under the umask) or, with preserve,
// `cp -p` (mode and modification time kept exactly).
func (s *installer) copyFile(src, dst string, preserve bool) {
	b, err := os.ReadFile(src)
	if err != nil {
		s.die("cp: %s: %v", src, err)
	}
	fi, _ := os.Stat(src)
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err == nil {
		_, err = f.Write(b)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil && preserve {
		if err = os.Chmod(dst, fi.Mode().Perm()); err == nil {
			err = os.Chtimes(dst, time.Now(), fi.ModTime())
		}
	}
	if err != nil {
		s.die("cp: %s: %v", dst, err)
	}
}

// --- the managed block ---

// renderManagedBlock wraps the baseline in the flow delimiters. It refuses a baseline that is
// unreadable, empty or holds a delimiter: inlined, a delimiter would make the next run die on a file
// the installer itself wrote.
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

// backupOnce keeps a copy of file as it was before flow first modified it, written once and never
// again: re-copying would replace the user's own pre-install file with the previous generated
// state. Mode and time are kept, so a 600 file of personal instructions never gains a wider copy.
func (s *installer) backupOnce(file string) {
	if exists(file + ".flow.bak") {
		s.info("Keeping the existing pre-install copy at %s.flow.bak", file)
	} else {
		s.copyFile(file, file+".flow.bak", true)
	}
}

// preflightManagedBlock refuses, before any step of the run writes, a parent that is not a
// directory, a target that is a directory or unreadable, and delimiters that are not one block.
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
	s.readManagedBlock(target)
}

// readManagedBlock returns target's content, nil when it does not exist, and the byte span of its
// flow block, both delimiter lines included; start is -1 when it holds none. Anything but one begin
// line above one end line is refused: the stray delimiter may sit in content the user wants to keep.
func (s *installer) readManagedBlock(target string) (raw []byte, start, end int) {
	raw, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, -1, -1
	}
	if err != nil {
		s.die("cannot read %s to look for the managed flow block: %v", target, err)
	}
	start, end = -1, -1
	var begins, ends []string
	crlf, off := 0, 0
	for i, l := range strings.SplitAfter(string(raw), "\n") {
		next := off + len(l)
		switch strings.TrimSuffix(l, "\n") {
		case claudeMDBegin + "\r", claudeMDEnd + "\r":
			crlf++
		case claudeMDBegin:
			begins = append(begins, strconv.Itoa(i+1))
			start = off
		case claudeMDEnd:
			ends = append(ends, strconv.Itoa(i+1))
			end = next
		}
		off = next
	}
	if crlf > 0 {
		s.die("%s has CRLF line endings on its flow delimiters (%d marker line(s)).\n"+
			"  This installer matches the markers as LF-terminated lines. Convert the file to LF endings\n"+
			"  (e.g. `perl -pi -e 's/\\r\\n/\\n/' \"%s\"`) and re-run.", target, crlf, target)
	}
	if len(begins) == 0 && len(ends) == 0 || len(begins) == 1 && len(ends) == 1 && start < end {
		return raw, start, end
	}
	none := func(v []string) string {
		if len(v) == 0 {
			return "none"
		}
		return strings.Join(v, ",")
	}
	s.die("flow delimiters in %s are not one begin followed by one end\n"+
		"  %s at line(s): %s\n"+
		"  %s at line(s): %s\n"+
		"  Reconcile the file by hand — leave exactly one begin above exactly one end, or\n"+
		"  remove both markers — then re-run this installer.", target, claudeMDBegin, none(begins), claudeMDEnd, none(ends))
	return nil, -1, -1
}

// removeManagedBlock deletes the flow block from target, after a timestamped copy, and leaves every
// other byte as it is. Claude Code loads ~/.claude/rules/ itself, so a block there is a second copy.
func (s *installer) removeManagedBlock(target string) {
	raw, start, end := s.readManagedBlock(target)
	if start < 0 {
		return
	}
	// Not backupOnce: its copy dates from the first install and may lack the user's later notes.
	backup := target + "." + time.Now().Format("20060102-150405") + ".bak"
	s.copyFile(target, backup, true)
	s.swapInto(target, string(raw[:start])+string(raw[end:]))
	s.info("Removed the managed flow block from %s (previous copy: %s)", target, backup)
}

// installManagedBlock rewrites only the flow block of target, or appends one when it holds none.
func (s *installer) installManagedBlock(target, block string) {
	s.mkdirAll(filepath.Dir(target))
	raw, start, end := s.readManagedBlock(target)
	switch {
	case len(raw) == 0:
		if err := os.WriteFile(target, []byte(block), 0o666); err != nil {
			s.die("cannot write %s: %v", target, err)
		}
		s.info("Wrote managed flow block to %s", target)
	case start < 0:
		s.backupOnce(target)
		s.swapInto(target, string(raw)+"\n"+block)
		s.info("Appended managed flow block to %s (pre-install copy: %s.flow.bak)", target, target)
	default:
		if start > 0 || end < len(raw) { // else the installer created the file: nothing to back up
			s.backupOnce(target)
		}
		s.swapInto(target, string(raw[:start])+block+string(raw[end:]))
		s.info("Refreshed managed flow block in %s", target)
	}
}

// swapInto replaces target by a same-directory rename, never an in-place truncate a concurrent
// reader could see torn. The swap file takes the target's mode, so the rename changes only the
// content; a failure before the rename leaves the target untouched. A symlinked target is written
// through.
func (s *installer) swapInto(target, content string) {
	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	}
	fi, err := os.Stat(target)
	if err != nil {
		s.die("cannot stat %s: %v", target, err)
	}
	swap := filepath.Join(filepath.Dir(target), fmt.Sprintf(".%s.swap.%d", filepath.Base(target), os.Getpid()))
	defer os.Remove(swap)
	f, err := os.OpenFile(swap, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err == nil {
		_, err = f.WriteString(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		err = os.Rename(swap, target)
	}
	if err != nil {
		s.die("cannot rewrite %s: %v", target, err)
	}
}

// --- global ---

// installGuardBinary builds cmd/flow into bin (~/.local/bin, already on PATH) and makes
// bin/flow-guard a symlink to it, so the `flow-guard <name>` the skills cite runs the guard runner
// of the binary built from this checkout, refreshed by every reinstall. A regular file in the
// symlink's place is replaced. A failed build leaves flow-guard as it was: swapped to a link at a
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
	s.preflightManagedBlock(filepath.Join(agDir, "AGENTS.md"))
	if err := checkAntigravityHooksJSON(filepath.Join(agDir, "hooks.json")); err != nil {
		s.die("%v", err)
	}
	if register {
		if err := checkSettings(settings); err != nil {
			s.die("%v", err)
		}
	}

	s.installSkills(filepath.Join(home, ".claude/skills"))
	s.pruneStaleLinks(filepath.Join(home, ".claude/commands")) // left by the retired command wrappers
	s.installAgents(filepath.Join(home, ".claude/agents"))
	s.installRules(filepath.Join(home, ".claude/rules"))
	s.removeManagedBlock(claudeMD) // after the link, so the rules are never absent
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
	s.preflightManagedBlock(managed)
	if err := checkAntigravityHooksJSON(hooksJSON); err != nil {
		s.die("%v", err)
	}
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
	s.pruneStaleLinks(hooksDir)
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return fmt.Errorf("encode %s: %v", path, err)
	}
	tmp := fmt.Sprintf("%s.swap.%d", path, os.Getpid())
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %v", path, err)
	}
	return nil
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
	s.pruneStaleLinks(filepath.Join(claudeDir, "hooks"))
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

var snippetTimeout = regexp.MustCompile(`"timeout": *([0-9]+)`)

// warnUnregisteredHook prints a blank line, the check's warning lines, its snippet and a blank line
// when config does not name its identifier (a missing config included). A snippet pinning
// `"timeout": N` also pins the registered entry's timeout: when no command entry naming the
// identifier carries exactly N, the timeout warning and the snippet are printed instead, since a
// harness default below the hook's own budget kills it mid-check. A registered hook prints nothing,
// and "unregistered" never fails the install: the printed snippet is the user's whole remedy.
func (s *installer) warnUnregisteredHook(config string, c hookCheck) {
	warning := c.warning
	if isRegular(config) {
		b, err := os.ReadFile(config)
		if err != nil {
			s.die("cannot read %s while checking it for the %s hook (%v).\n"+
				"  Its answer decides whether the hook is registered, and guessing 'no' or 'yes'\n"+
				"  would print the wrong remedy.", config, c.label, err)
		}
		if bytes.Contains(b, []byte(c.identifier)) {
			v, _ := decodeJSON(b)
			m := snippetTimeout.FindStringSubmatch(c.snippet)
			if m == nil {
				return
			}
			want, _ := strconv.ParseFloat(m[1], 64)
			if hasTimeout(v, c.identifier, want) {
				return
			}
			warning = []string{
				fmt.Sprintf("  ⚠ The %s hook is registered in %s without \"timeout\": %s,", c.label, config, m[1]),
				"    so the harness may kill it mid-check. Register it as:"}
		}
	}
	fmt.Fprintln(s.stdout)
	for _, l := range warning {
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
// written sorted. Nothing changed: nothing written. A change: a timestamped copy of the file first,
// then a temp file in the same directory, re-read and checked, renamed into place. A symlinked
// settings.json is written through to its target.
func registerHooks(path string, out io.Writer) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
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
	mode := os.FileMode(0o644)
	if existed {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		mode = fi.Mode().Perm()
		backup := path + "." + time.Now().Format("20060102-150405") + ".bak"
		if err := os.WriteFile(backup, b, mode); err != nil {
			return fmt.Errorf("cannot back %s up to %s: %v — not modified", path, backup, err)
		}
		fmt.Fprintf(out, "  ✓ previous copy kept at %s\n", backup)
	}
	enc, err := encodeJSON(root)
	if err != nil {
		return fmt.Errorf("encode %s: %v — not modified", path, err)
	}
	check, err := settingsRoot(enc)
	if err != nil || mergeRegistrations(check, io.Discard) {
		return fmt.Errorf("the merged %s did not read back as written (%v) — not modified", path, err)
	}
	return writeAtomic(path, enc, mode)
}

// writeAtomic writes b to a temp file beside path and renames it into place, so a reader never
// sees a half-written file.
func writeAtomic(path string, b []byte, mode os.FileMode) error {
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
