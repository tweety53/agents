package gitops

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// The throwaway-worktree guard replaces three bash fences: the mutation
// create fence in skills/flow/sdd-dispatch.md and the slot create and
// fold-back-and-remove fences in skills/flow/review-panel-optional-slots.md (at ae805186).
// Each test runs the fence as it stood at ae805186 (Decision:
// parity-ref-on-main) and the guard over identical fixtures, and asserts the
// trees they leave are the same.

// twFence is the n-th ```bash fence after marker in the file at ae805186,
// with each placeholder replaced by its value.
func twFence(t *testing.T, doc, marker string, n int, repl ...string) string {
	t.Helper()
	src := guardtest.HistoricalFile(t, "../../../..", "ae805186", doc)
	s := string(src)
	i := strings.Index(s, marker)
	if i < 0 {
		t.Fatalf("%s at ae805186 carries no %q", doc, marker)
	}
	fences := regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(s[i:], n)
	if len(fences) < n {
		t.Fatalf("%s at ae805186 carries fewer than %d fences after %q", doc, n, marker)
	}
	return strings.NewReplacer(repl...).Replace(fences[n-1][1])
}

// twRepo is a committed repository whose working tree carries every kind of
// uncommitted change the create fence has to carry over: an unstaged edit, a
// staged addition, a staged rename, a deletion, untracked files at the root
// and in a new directory, and an ignored .superpowers/sdd.
func twRepo(t *testing.T) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "wt")
	guardtest.Mkdir(t, wt)
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.WriteFile(t, wt+"/.gitignore", ".superpowers/\n")
	guardtest.WriteFile(t, wt+"/a.txt", "a\n")
	guardtest.WriteFile(t, wt+"/b.txt", "b\n")
	guardtest.WriteFile(t, wt+"/old.txt", "moved\n")
	guardtest.WriteExec(t, wt+"/bin/run.sh", "#!/bin/sh\necho run\n")
	guardtest.GitRun(t, wt, "add", "-A")
	guardtest.GitRun(t, wt, "commit", "-q", "-m", "base")
	guardtest.WriteFile(t, wt+"/a.txt", "a edited\n")
	guardtest.WriteFile(t, wt+"/staged.txt", "staged\n")
	guardtest.GitRun(t, wt, "add", "staged.txt")
	guardtest.GitRun(t, wt, "mv", "old.txt", "new.txt")
	guardtest.GitRun(t, wt, "rm", "-q", "b.txt")
	guardtest.WriteFile(t, wt+"/top.txt", "untracked\n")
	guardtest.WriteFile(t, wt+"/u/deep/x.txt", "untracked deep\n")
	guardtest.WriteFile(t, wt+"/.superpowers/sdd/dispatch.md", "bundle\n")
	guardtest.WriteFile(t, wt+"/.superpowers/sdd/reproducers/r.sh", "repro\n")
	return wt
}

// twTree is every file under root but .git: its path, mode and content.
func twTree(t *testing.T, root string) string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, rel+" "+info.Mode().String()+" "+string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return strings.Join(out, "")
}

func twBash(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), guardtest.FixtureGitEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fence: %v\n%s", err, out)
	}
}

func twGuard(t *testing.T, args ...string) {
	t.Helper()
	var out, errb bytes.Buffer
	run, ok := core.Registry["throwaway-worktree"]
	if !ok {
		t.Fatal("no throwaway-worktree guard registered")
	}
	if rc := run(args, core.Env{Getenv: os.Getenv}, &out, &errb); rc != 0 {
		t.Fatalf("throwaway-worktree %v: exit %d\nstdout:\n%s\nstderr:\n%s", args, rc, out.String(), errb.String())
	}
}

func twStatus(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command(guardtest.FixtureGit, "-C", dir, "status", "--porcelain").Output()
	if err != nil {
		t.Fatalf("git status in %s: %v", dir, err)
	}
	return string(out)
}

func TestThrowawayWorktreeCreate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, marker, placeholder string
		sdd                            bool
	}{
		{"slot --sdd", "skills/flow/review-panel-optional-slots.md", "## The throwaway worktree", "<worktree>-<slot>-<round>", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bashWT := twRepo(t)
			twBash(t, twFence(t, tc.doc, tc.marker, 1, tc.placeholder, bashWT+"-copy", "<worktree>", bashWT))
			goWT := twRepo(t)
			args := []string{"create", goWT, goWT + "-copy"}
			if tc.sdd {
				args = append(args, "--sdd")
			}
			twGuard(t, args...)

			want, got := twTree(t, bashWT+"-copy"), twTree(t, goWT+"-copy")
			if got != want {
				t.Errorf("copy tree differs from the fence's\ngot:\n%s\nwant:\n%s", got, want)
			}
			if w, g := twStatus(t, bashWT+"-copy"), twStatus(t, goWT+"-copy"); g != w {
				t.Errorf("copy status differs from the fence's\ngot:\n%s\nwant:\n%s", g, w)
			}
			for _, f := range []string{"a.txt", "new.txt", "staged.txt", "top.txt", "u/deep/x.txt"} {
				if _, err := os.Stat(goWT + "-copy/" + f); err != nil {
					t.Errorf("copy lacks %s: %v", f, err)
				}
			}
			for _, f := range []string{"b.txt", "old.txt"} {
				if _, err := os.Stat(goWT + "-copy/" + f); err == nil {
					t.Errorf("copy still carries %s", f)
				}
			}
			_, err := os.Stat(goWT + "-copy/.superpowers/sdd/dispatch.md")
			if tc.sdd != (err == nil) {
				t.Errorf("--sdd=%v but .superpowers/sdd/dispatch.md present=%v", tc.sdd, err == nil)
			}
		})
	}
}

// TestThrowawayWorktreeCreateCopiesTheChangeDirectory pins that create
// carries the worktree's spectre/changes/ into the copy: gitignored, neither
// the diff nor the untracked entries carry it (kan-1104 self-review, F3).
func TestThrowawayWorktreeCreateCopiesTheChangeDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		tracked bool
		files   []string
	}{
		{"ignored", false, []string{"spectre/changes/demo/tasks.md", "spectre/changes/demo/patches/a.diff"}},
		{"tracked", true, []string{"spectre/changes/demo/proposal.md", "spectre/changes/demo/tasks.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wt := filepath.Join(t.TempDir(), "wt")
			guardtest.Mkdir(t, wt)
			guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
			guardtest.WriteFile(t, wt+"/a.txt", "a\n")
			if tc.tracked {
				guardtest.WriteFile(t, wt+"/.gitignore", ".superpowers/\n")
				guardtest.WriteFile(t, wt+"/spectre/changes/demo/proposal.md", "proposal\n")
			} else {
				guardtest.WriteFile(t, wt+"/.gitignore", ".superpowers/\nspectre/changes/\n")
			}
			guardtest.GitRun(t, wt, "add", "-A")
			guardtest.GitRun(t, wt, "commit", "-q", "-m", "base")
			guardtest.WriteFile(t, wt+"/spectre/changes/demo/tasks.md", "tasks\n")
			if !tc.tracked {
				guardtest.WriteFile(t, wt+"/spectre/changes/demo/patches/a.diff", "diff\n")
			}
			twGuard(t, "create", wt, wt+"-copy")
			for _, f := range tc.files {
				want, err := os.ReadFile(wt + "/" + f)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(wt + "-copy/" + f); err != nil || !bytes.Equal(got, want) {
					t.Errorf("copy's %s: %q, %v; want %q", f, got, err, want)
				}
			}
			if _, err := os.Stat(wt + "-copy/spectre/changes/changes"); err == nil {
				t.Error("copy carries spectre/changes/changes")
			}
		})
	}
}

// twFoldFixture is twRepo plus a detached copy whose .superpowers/sdd holds
// a newer report, an older one, an empty one, a new reproducer and a file
// the fold-back never reads.
func twFoldFixture(t *testing.T) (wt, cp string) {
	t.Helper()
	wt = twRepo(t)
	cp = wt + "-mutation-1"
	guardtest.GitRun(t, wt, "worktree", "add", "-q", "--detach", cp, "HEAD")
	old, now := time.Unix(1_700_000_000, 0), time.Unix(1_700_000_100, 0)
	for _, f := range []struct {
		path, body string
		at         time.Time
	}{
		{wt + "/.superpowers/sdd/panel-report-a.md", "wt a\n", old},
		{cp + "/.superpowers/sdd/panel-report-a.md", "copy a newer\n", now},
		{wt + "/.superpowers/sdd/panel-report-c.md", "wt c newer\n", now},
		{cp + "/.superpowers/sdd/panel-report-c.md", "copy c\n", old},
		{cp + "/.superpowers/sdd/panel-report-b.md", "copy b only\n", old},
		{cp + "/.superpowers/sdd/panel-report-e.md", "", now},
		{cp + "/.superpowers/sdd/reproducers/new.sh", "copy repro\n", now},
		{cp + "/.superpowers/sdd/other.md", "never folded\n", now},
	} {
		guardtest.WriteFile(t, f.path, f.body)
		if err := os.Chtimes(f.path, f.at, f.at); err != nil {
			t.Fatal(err)
		}
	}
	return wt, cp
}

func TestThrowawayWorktreeRemoveFoldBack(t *testing.T) {
	t.Parallel()
	for _, foldBack := range []bool{true, false} {
		name := "remove"
		if foldBack {
			name = "remove --fold-back"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bashWT, bashCP := twFoldFixture(t)
			fence := "git -C <worktree> worktree remove --force <worktree>-<slot>-<round>\n"
			if foldBack {
				fence = twFence(t, "skills/flow/review-panel-optional-slots.md", "## The throwaway worktree", 2, "<worktree>-<slot>-<round>", bashCP, "<worktree>", bashWT)
			} else {
				fence = strings.NewReplacer("<worktree>-<slot>-<round>", bashCP, "<worktree>", bashWT).Replace(fence)
			}
			twBash(t, fence)
			goWT, goCP := twFoldFixture(t)
			args := []string{"remove", goWT, goCP}
			if foldBack {
				args = append(args, "--fold-back")
			}
			twGuard(t, args...)

			want, got := twTree(t, bashWT+"/.superpowers/sdd"), twTree(t, goWT+"/.superpowers/sdd")
			if got != want {
				t.Errorf("worktree's .superpowers/sdd differs from the fence's\ngot:\n%s\nwant:\n%s", got, want)
			}
			if _, err := os.Stat(goCP); err == nil {
				t.Errorf("copy %s still exists", goCP)
			}
			list, err := exec.Command(guardtest.FixtureGit, "-C", goWT, "worktree", "list", "--porcelain").Output()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(list), goCP) {
				t.Errorf("git still lists the copy:\n%s", list)
			}
			b, _ := os.ReadFile(goWT + "/.superpowers/sdd/panel-report-a.md")
			if want := map[bool]string{true: "copy a newer\n", false: "wt a\n"}[foldBack]; string(b) != want {
				t.Errorf("panel-report-a.md = %q, want %q", b, want)
			}
		})
	}
}

// A mutation copy holds the context bundle and implementer report its
// gated reviewer reads after the copy is gone: --fold-back carries both back
// under the same newer-than rule, and still leaves any other file behind.
func TestThrowawayWorktreeFoldBackCarriesTheGroupBundle(t *testing.T) {
	t.Parallel()
	wt := twRepo(t)
	cp := wt + "-mutation-2"
	guardtest.GitRun(t, wt, "worktree", "add", "-q", "--detach", cp, "HEAD")
	guardtest.WriteFile(t, cp+"/.superpowers/sdd/dispatch-context-group-2.md", "group 2 bundle\n")
	guardtest.WriteFile(t, cp+"/.superpowers/sdd/implementer-report-2.md", "group 2 report\n")
	guardtest.WriteFile(t, cp+"/.superpowers/sdd/task-3.diff", "never folded\n")
	twGuard(t, "remove", wt, cp, "--fold-back")
	for name, want := range map[string]string{
		"dispatch-context-group-2.md": "group 2 bundle\n",
		"implementer-report-2.md":     "group 2 report\n",
	} {
		if b, err := os.ReadFile(wt + "/.superpowers/sdd/" + name); err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", name, b, err, want)
		}
	}
	if _, err := os.Stat(wt + "/.superpowers/sdd/task-3.diff"); err == nil {
		t.Error("task-3.diff was folded back; only the named patterns are")
	}
}

func TestThrowawayWorktreeFoldBackCarriesFrames(t *testing.T) {
	t.Parallel()
	wt := twRepo(t)
	cp := wt + "-mutation-3"
	guardtest.GitRun(t, wt, "worktree", "add", "-q", "--detach", cp, "HEAD")
	fr := "/.superpowers/sdd/demo-frames/"
	guardtest.WriteFile(t, cp+fr+"render.cjs", "render\n")
	guardtest.WriteFile(t, cp+fr+"sub/a.png", "png a\n")
	guardtest.WriteFile(t, cp+fr+"empty.png", "")
	guardtest.WriteFile(t, cp+fr+"kept.png", "copy kept\n")
	guardtest.WriteFile(t, wt+fr+"kept.png", "worktree kept\n")
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(wt+fr+"kept.png", later, later); err != nil {
		t.Fatal(err)
	}
	twGuard(t, "remove", wt, cp, "--fold-back")
	for name, want := range map[string]string{
		"render.cjs": "render\n",
		"sub/a.png":  "png a\n",
		"kept.png":   "worktree kept\n",
	} {
		if b, err := os.ReadFile(wt + fr + name); err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", name, b, err, want)
		}
	}
	if _, err := os.Stat(wt + fr + "empty.png"); err == nil {
		t.Error("empty.png was folded back; only non-empty files are")
	}
}

// A failed fold-back still exits 2 but never leaves the copy registered: the
// fence removed the copy whatever the fold-back did.
func TestThrowawayWorktreeRemoveFoldBackFailureStillRemoves(t *testing.T) {
	t.Parallel()
	wt, cp := twFoldFixture(t)
	// A file where the fold-back needs the reproducers directory makes its
	// MkdirAll fail.
	if err := os.RemoveAll(wt + "/.superpowers/sdd/reproducers"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wt+"/.superpowers/sdd/reproducers", []byte("not a dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if rc := core.Registry["throwaway-worktree"]([]string{"remove", wt, cp, "--fold-back"}, core.Env{Getenv: os.Getenv}, &out, &errb); rc != 2 {
		t.Fatalf("exit %d, want 2\nstderr:\n%s", rc, errb.String())
	}
	if _, err := os.Stat(cp); err == nil {
		t.Errorf("copy %s still exists after a failed fold-back", cp)
	}
	list, err := exec.Command(guardtest.FixtureGit, "-C", wt, "worktree", "list", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(list), cp) {
		t.Errorf("git still lists the copy:\n%s", list)
	}
}

// TestThrowawayWorktreeFoldBackMovesARootReport pins kan-1119's self-review
// F2: a non-empty panel report written at the copy's root or the worktree's
// root is folded into <worktree>/.superpowers/sdd/ — copied from the copy,
// moved from the worktree — and an empty one is left where it is.
func TestThrowawayWorktreeFoldBackMovesARootReport(t *testing.T) {
	t.Parallel()
	wt, cp := twFoldFixture(t)
	for p, body := range map[string]string{
		cp + "/panel-report-0-mutation.md":      "copy root\n",
		wt + "/panel-report-0-failure-modes.md": "wt root\n",
		wt + "/panel-report-0-primary.md":       "",
	} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	twGuard(t, "remove", wt, cp, "--fold-back")
	for name, want := range map[string]string{"panel-report-0-mutation.md": "copy root\n", "panel-report-0-failure-modes.md": "wt root\n"} {
		if b, err := os.ReadFile(wt + "/.superpowers/sdd/" + name); err != nil || string(b) != want {
			t.Errorf("%s folded = %q (%v), want %q", name, b, err, want)
		}
	}
	if _, err := os.Stat(wt + "/panel-report-0-failure-modes.md"); err == nil {
		t.Errorf("the worktree-root report was copied, not moved")
	}
	if _, err := os.Stat(wt + "/panel-report-0-primary.md"); err != nil {
		t.Errorf("the empty root report was not left in place: %v", err)
	}
	if _, err := os.Stat(wt + "/.superpowers/sdd/panel-report-0-primary.md"); err == nil {
		t.Errorf("an empty root report was folded")
	}
}

// TestThrowawayWorktreeFoldBackDropsAHeldRootReport pins that a worktree-root
// panel report the sdd copy already holds is removed, not left at the root.
func TestThrowawayWorktreeFoldBackDropsAHeldRootReport(t *testing.T) {
	t.Parallel()
	wt, cp := twFoldFixture(t)
	f := wt + "/panel-report-c.md"
	if err := os.WriteFile(f, []byte("stale root c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_600_000_000, 0)
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	twGuard(t, "remove", wt, cp, "--fold-back")
	if _, err := os.Stat(f); err == nil {
		t.Errorf("a held worktree-root report was left at the root")
	}
	if b, _ := os.ReadFile(wt + "/.superpowers/sdd/panel-report-c.md"); string(b) != "wt c newer\n" {
		t.Errorf("held sdd report = %q, want %q", b, "wt c newer\n")
	}
}

// TestThrowawayWorktreeCopyCarriesTheFlowBase pins that a copy is checked out
// on its own flow-copy/<dir> branch carrying the source branch's flowBase, so
// a tool reading branch.<current>.flowBase in the copy resolves the change's
// base, and that remove deletes that branch (kan-1090 self-review, F14).
func TestThrowawayWorktreeCopyCarriesTheFlowBase(t *testing.T) {
	t.Parallel()
	git := func(dir string, args ...string) (string, error) {
		out, err := exec.Command(guardtest.FixtureGit, append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	src := func(t *testing.T, base string) string {
		wt := filepath.Join(t.TempDir(), "wt")
		guardtest.Mkdir(t, wt)
		guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
		guardtest.WriteFile(t, wt+"/a.txt", "a\n")
		guardtest.GitRun(t, wt, "add", "-A")
		guardtest.GitRun(t, wt, "commit", "-q", "-m", "base")
		guardtest.GitRun(t, wt, "checkout", "-q", "-b", "spectre/x")
		if base != "" {
			guardtest.GitRun(t, wt, "config", "branch.spectre/x.flowBase", base)
		}
		return wt
	}
	t.Run("flowBase carried", func(t *testing.T) {
		t.Parallel()
		wt := src(t, "feature/t")
		cp := wt + "-copy"
		twGuard(t, "create", wt, cp)
		if b, _ := git(cp, "rev-parse", "--abbrev-ref", "HEAD"); b != "flow-copy/wt-copy" {
			t.Errorf("copy on %q, want flow-copy/wt-copy", b)
		}
		if v, _ := git(cp, "config", "--get", "branch.flow-copy/wt-copy.flowBase"); v != "feature/t" {
			t.Errorf("copy flowBase %q, want feature/t", v)
		}
		twGuard(t, "remove", wt, cp)
		if _, err := git(wt, "rev-parse", "--verify", "-q", "refs/heads/flow-copy/wt-copy"); err == nil {
			t.Error("remove left the flow-copy branch")
		}
		if _, err := git(wt, "config", "--get", "branch.flow-copy/wt-copy.flowBase"); err == nil {
			t.Error("remove left the flow-copy branch's config")
		}
	})
	t.Run("no flowBase", func(t *testing.T) {
		t.Parallel()
		wt := src(t, "")
		cp := wt + "-copy"
		twGuard(t, "create", wt, cp)
		if b, _ := git(cp, "rev-parse", "--abbrev-ref", "HEAD"); b != "flow-copy/wt-copy" {
			t.Errorf("copy on %q, want flow-copy/wt-copy", b)
		}
		if v, err := git(cp, "config", "--get", "branch.flow-copy/wt-copy.flowBase"); err == nil {
			t.Errorf("copy records flowBase %q, want none", v)
		}
	})
	t.Run("stale branch reset", func(t *testing.T) {
		t.Parallel()
		wt := src(t, "feature/t")
		guardtest.GitRun(t, wt, "branch", "flow-copy/wt-copy")
		guardtest.WriteFile(t, wt+"/b.txt", "b\n")
		guardtest.GitRun(t, wt, "add", "-A")
		guardtest.GitRun(t, wt, "commit", "-q", "-m", "next")
		cp := wt + "-copy"
		twGuard(t, "create", wt, cp)
		h, _ := git(wt, "rev-parse", "HEAD")
		if c, _ := git(cp, "rev-parse", "HEAD"); c != h {
			t.Errorf("copy at %s, want the source HEAD %s", c, h)
		}
	})
	t.Run("old detached copy removes", func(t *testing.T) {
		t.Parallel()
		wt := src(t, "feature/t")
		cp := wt + "-copy"
		guardtest.GitRun(t, wt, "worktree", "add", "-q", "--detach", cp, "HEAD")
		twGuard(t, "remove", wt, cp)
		if _, err := os.Stat(cp); err == nil {
			t.Error("the detached copy survived remove")
		}
	})
}

// TestThrowawayWorktreeCreateClonesBuildState pins that create carries the
// worktree's ignored build state -- build/ at any depth, .gradle/, .kotlin/
// and node_modules/ -- into the copy as real directories, so the copy's first
// Gradle or npm run starts warm; an ignored directory of any other name stays
// behind.
func TestThrowawayWorktreeCreateClonesBuildState(t *testing.T) {
	t.Parallel()
	wt := filepath.Join(t.TempDir(), "wt")
	guardtest.Mkdir(t, wt)
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.WriteFile(t, wt+"/.gitignore", "build/\n.gradle/\n.kotlin/\nnode_modules/\nout/\n")
	guardtest.WriteFile(t, wt+"/sub/a.txt", "a\n")
	guardtest.GitRun(t, wt, "add", "-A")
	guardtest.GitRun(t, wt, "commit", "-q", "-m", "base")
	files := []string{"build/x", "sub/build/y", ".gradle/z", ".kotlin/k", "node_modules/m"}
	for _, f := range files {
		guardtest.WriteFile(t, wt+"/"+f, f+"\n")
	}
	guardtest.WriteFile(t, wt+"/out/o", "o\n")
	twGuard(t, "create", wt, wt+"-copy")
	for _, f := range files {
		if got, err := os.ReadFile(wt + "-copy/" + f); err != nil || string(got) != f+"\n" {
			t.Errorf("copy's %s: %q, %v; want %q", f, got, err, f+"\n")
		}
	}
	if st, err := os.Lstat(wt + "-copy/node_modules"); err != nil || !st.IsDir() {
		t.Errorf("copy's node_modules is not a directory: %v, %v", st, err)
	}
	if _, err := os.Stat(wt + "-copy/build/build"); err == nil {
		t.Error("copy carries build/build")
	}
	if _, err := os.Stat(wt + "-copy/out"); err == nil {
		t.Error("copy carries the ignored out/")
	}
}

// twBuildStateRepo is a committed repository ignoring ignore, with every
// file of files written in its working tree after the commit.
func twBuildStateRepo(t *testing.T, ignore string, files ...string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "wt")
	guardtest.Mkdir(t, wt)
	guardtest.FixtureRepo(t, wt, guardtest.RepoShape{})
	guardtest.WriteFile(t, wt+"/.gitignore", ignore)
	guardtest.WriteFile(t, wt+"/a.txt", "a\n")
	guardtest.GitRun(t, wt, "add", "-A")
	guardtest.GitRun(t, wt, "commit", "-q", "-m", "base")
	for _, f := range files {
		guardtest.WriteFile(t, wt+"/"+f, f+"\n")
	}
	return wt
}

// TestThrowawayWorktreeCreateDropsATornClone pins that a clone that fails
// part-way leaves no half-copied directory in the copy: its first build
// would start from a torn cache.
func TestThrowawayWorktreeCreateDropsATornClone(t *testing.T) {
	t.Parallel()
	wt := twBuildStateRepo(t, "build/\n", "build/ok", "build/locked")
	if err := os.Chmod(wt+"/build/locked", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(wt+"/build/locked", 0o644) })
	twGuard(t, "create", wt, wt+"-copy")
	if _, err := os.Lstat(wt + "-copy/build"); err == nil {
		t.Error("copy keeps the half-cloned build/")
	}
}

// TestThrowawayWorktreeCreateSkipsASymlinkedBuildDir pins that a symlinked
// node_modules, listed by a slash-less ignore pattern, never reaches the copy
// as a link to the shared directory, which the copy's `npm ci` would empty.
func TestThrowawayWorktreeCreateSkipsASymlinkedBuildDir(t *testing.T) {
	t.Parallel()
	wt := twBuildStateRepo(t, "node_modules\n")
	shared := filepath.Join(t.TempDir(), "shared")
	guardtest.WriteFile(t, shared+"/m", "m\n")
	if err := os.Symlink(shared, wt+"/node_modules"); err != nil {
		t.Fatal(err)
	}
	twGuard(t, "create", wt, wt+"-copy")
	if _, err := os.Lstat(wt + "-copy/node_modules"); err == nil {
		t.Error("copy carries the symlinked node_modules")
	}
}
