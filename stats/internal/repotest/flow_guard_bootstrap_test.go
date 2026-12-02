package repotest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/smoke"
)

// The bootstrap scripts/flow-guard is run for real — through bash, against a
// real source tree and a real `go build` — since the defect it closes is a
// binary that is not the checkout's source, which only a real build shows.
// Two kinds of tree are used: this checkout (the real guards), and a fixture
// whose tiny flow-guard prints a version word and its arguments, so a rebuild
// after a source edit is visible in the guard's own output. No case writes into
// the operator's real cache: this checkout's cases share the package's cache,
// and every fixture has its own.

// noGoPath is a PATH holding bash and the coreutils but no go.
const noGoPath = "/usr/bin:/bin"

// bootstrapRun is one bootstrap call's outcome.
type bootstrapRun struct {
	stdout, stderr string
	rc             int
}

func (r bootstrapRun) out() string { return strings.TrimSpace(r.stdout + r.stderr) }

// runBootstrap runs path (a scripts/flow-guard, or a link to one) from dir
// with env as its whole environment.
func runBootstrap(t *testing.T, dir string, env []string, path string, args ...string) bootstrapRun {
	t.Helper()
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Env = env
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := bootstrapRun{stdout: out.String(), stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.rc = ee.ExitCode()
	case err != nil:
		t.Fatalf("run %s: %v", path, err)
	}
	return r
}

// bootstrapEnv is the test process's environment without anything that would
// steer the bootstrap, plus the Go caches, a dead flow store and cache as the
// FLOW_GUARD_CACHE_DIR ("" sets none); extra entries are appended last.
func bootstrapEnv(cache string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "FLOW_GUARD_CACHE_DIR", "FLOW_GUARD_REPO_ROOT", "GOOS", "GOARCH", "GOFLAGS", "PATH":
			continue
		}
		env = append(env, kv)
	}
	env = append(append(env, goCacheEnv()...), "FLOW_GUARD_TELEMETRY=off", "FLOW_ADDR=http://127.0.0.1:1", "FLOW_RECORDS_ADDR=http://127.0.0.1:1")
	if cache != "" {
		env = append(env, "FLOW_GUARD_CACHE_DIR="+cache)
	}
	return append(env, extra...)
}

// withPath is env carrying path as its PATH.
func withPath(env []string, path string) []string { return append(env, "PATH="+path) }

// writeFile writes body to path, creating its directory.
func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// appendFile appends line to path.
func appendFile(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
}

// copyBootstrap puts this repository's scripts/flow-guard at <root>/scripts/flow-guard:
// a hard link to the package's one copy (pkgDir), already run, so no fixture
// pays macOS's first-exec check of a newly written script.
func copyBootstrap(t *testing.T, root string) string {
	t.Helper()
	p := filepath.Join(root, "scripts", "flow-guard")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(pkgDir, "scripts", "flow-guard"), p); err != nil {
		t.Fatal(err)
	}
	return p
}

// newBootstrapFixture is a fixture checkout whose flow-guard prints "<word> <args…>".
func newBootstrapFixture(t *testing.T, word string) string {
	t.Helper()
	fix := t.TempDir()
	copyBootstrap(t, fix)
	writeFile(t, filepath.Join(fix, "stats/go.mod"), "module fixture\n\ngo 1.21\n", 0o644)
	writeFile(t, filepath.Join(fix, "stats/go.sum"), "", 0o644)
	writeFile(t, filepath.Join(fix, "stats/internal/guard/guard.go"), "package guard\n", 0o644)
	writeFile(t, filepath.Join(fix, "stats/internal/guard/guard_test.go"), "package guard\n", 0o644)
	writeFixtureMain(t, fix, word)
	return fix
}

// writeFixtureMain makes the fixture's flow-guard print "<word> <args…>".
func writeFixtureMain(t *testing.T, fix, word string) {
	t.Helper()
	writeFile(t, filepath.Join(fix, "stats/cmd/flow-guard/main.go"), fmt.Sprintf(
		"package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n)\n\nfunc main() { fmt.Println(%q, strings.Join(os.Args[1:], \" \")) }\n", word), 0o644)
}

// cachedBinaries lists every flow-guard binary under cache.
func cachedBinaries(t *testing.T, cache string) []string {
	t.Helper()
	bins, err := filepath.Glob(filepath.Join(cache, "*", "flow-guard"))
	if err != nil {
		t.Fatal(err)
	}
	return bins
}

// fakeGoBuild is a `go` body whose `build -o <out>` copies /usr/bin/true to
// <out> instead of compiling: for the cases whose subject is the bootstrap's
// rebuild check, cache and failure handling, not what go builds. Cases 4, 12
// and TestFlowGuardBootstrapRepoRootAndCodes keep the real build.
const fakeGoBuild = "while [ $# -gt 0 ]; do [ \"$1\" = -o ] && cp /usr/bin/true \"$2\"; shift; done\n"

// fakeGoPath is path behind a directory whose `go` runs body.
func fakeGoPath(t *testing.T, path, body string) string {
	t.Helper()
	dir := t.TempDir()
	writeStub(t, filepath.Join(dir, "go"), body)
	return dir + ":" + path
}

// loggedGoPath is path behind a fake `go` that appends a line to the returned
// log on every build, then runs extra and fakeGoBuild.
func loggedGoPath(t *testing.T, path, extra string) (string, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "builds")
	return fakeGoPath(t, path, fmt.Sprintf("echo built >> '%s'\n", log)+extra+fakeGoBuild), log
}

// builds is how many builds log records.
func builds(t *testing.T, log string) int {
	t.Helper()
	b, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func goBinary(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH — every case needs a real build")
	}
	return p
}

// TestFlowGuardBootstrap runs scripts/flow-guard against this checkout and
// against fixtures.
func TestFlowGuardBootstrap(t *testing.T) {
	smoke.Heavy(t)
	goBinary(t)
	path := os.Getenv("PATH")

	// Cases 1–3 and 14 run this checkout's own bootstrap against the package's
	// guard cache, which TestMain built through it; they answer from it, with
	// no go on PATH from case 2 on.
	realBoot := filepath.Join(repoRoot(t), "scripts", "flow-guard")
	cache, err := sharedGuardCache()
	if err != nil {
		t.Fatal(err)
	}
	realEnv := bootstrapEnv(cache)

	t.Run("case 1: a flow-guard on PATH is ignored; the checkout-built guard answers", func(t *testing.T) {
		stale := t.TempDir()
		writeFile(t, filepath.Join(stale, "flow-guard"), "#!/bin/sh\necho STALE-BINARY-ANSWERED\nexit 0\n", 0o755)
		r := runBootstrap(t, t.TempDir(), withPath(realEnv, stale+":"+path), realBoot, "close-task")
		if r.rc != 2 || strings.Contains(r.out(), "STALE-BINARY-ANSWERED") || !strings.Contains(r.out(), "usage") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 2: a cached flow-guard answers with no go on PATH", func(t *testing.T) {
		r := runBootstrap(t, t.TempDir(), withPath(realEnv, noGoPath), realBoot, "close-task")
		if r.rc != 2 || !strings.Contains(r.out(), "usage") || strings.Contains(r.out(), "cannot build flow-guard") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 3: reached through a symlink, the bootstrap runs the checkout's cached flow-guard", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "flow-guard")
		if err := os.Symlink(realBoot, link); err != nil {
			t.Fatal(err)
		}
		r := runBootstrap(t, t.TempDir(), withPath(realEnv, noGoPath), link, "check-finish-preflight")
		if r.rc != 2 || !strings.Contains(r.out(), "usage") || strings.Contains(r.out(), "cannot build flow-guard") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 14: ./flow-guard run from scripts/ answers every real guard from the cache", func(t *testing.T) {
		for _, name := range []string{"check-finish-preflight", "close-task", "break-and-prove"} {
			r := runBootstrap(t, filepath.Dir(realBoot), withPath(realEnv, noGoPath), "./flow-guard", name)
			out := r.out()
			if !(strings.HasPrefix(out, name+": ") || strings.HasPrefix(out, "usage:")) || strings.Contains(out, "cannot build flow-guard") {
				t.Errorf("%s: rc=%d out=%s", name, r.rc, out)
			}
		}
	})

	t.Run("case 4: a source edit rebuilds; the edited source answers, not the cached binary", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v1")
		env := withPath(bootstrapEnv(t.TempDir()), path)
		boot := filepath.Join(fix, "scripts", "flow-guard")
		if r := runBootstrap(t, fix, env, boot, "check-x"); r.rc != 0 || r.out() != "v1 check-x" {
			t.Fatalf("4a: rc=%d out=%s", r.rc, r.out())
		}
		writeFixtureMain(t, fix, "v2")
		if r := runBootstrap(t, fix, env, boot, "check-x"); r.rc != 0 || r.out() != "v2 check-x" {
			t.Fatalf("4b: rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 5: a non-test source, go.mod or an added or deleted file rebuilds; a _test.go edit, a make web-dist copy and an unchanged tree do not", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v5")
		goPath, log := loggedGoPath(t, path, "")
		env := withPath(bootstrapEnv(t.TempDir()), goPath)
		boot := filepath.Join(fix, "scripts", "flow-guard")
		call := func(step string, want int) {
			t.Helper()
			if r := runBootstrap(t, fix, env, boot, "check-x"); r.rc != 0 {
				t.Fatalf("%s: rc=%d out=%s", step, r.rc, r.out())
			}
			if got := builds(t, log); got != want {
				t.Fatalf("%s: %d builds, want %d", step, got, want)
			}
		}
		// `make web-dist` writes the embedded policy copy and the SPA build
		// through a rename on every lint and test line; flow-guard embeds
		// neither, so neither rebuilds it.
		for _, dir := range []string{"stats/internal/modelpolicy/embedded", "stats/internal/web/dist"} {
			writeFile(t, filepath.Join(fix, dir, "keep"), "", 0o644)
		}
		call("first call", 1)
		call("unchanged", 1)
		for _, dir := range []string{"stats/internal/modelpolicy/embedded", "stats/internal/web/dist"} {
			tmp := filepath.Join(fix, dir, "copy.tmp")
			writeFile(t, tmp, "x\n", 0o644)
			if err := os.Rename(tmp, filepath.Join(fix, dir, "copy.go")); err != nil {
				t.Fatal(err)
			}
			call("a rename into "+dir, 1)
		}
		appendFile(t, filepath.Join(fix, "stats/internal/guard/guard_test.go"), "// edit\n")
		call("a _test.go edit", 1)
		appendFile(t, filepath.Join(fix, "stats/internal/guard/guard.go"), "// edit\n")
		call("a source edit", 2)
		appendFile(t, filepath.Join(fix, "stats/go.mod"), "// edit\n")
		call("a go.mod edit", 3)
		added := filepath.Join(fix, "stats/internal/records/x.go")
		writeFile(t, added, "package records\n", 0o644)
		call("an added package", 4)
		if err := os.Remove(added); err != nil {
			t.Fatal(err)
		}
		call("a deleted file", 5)
		call("unchanged after the delete", 5)
	})
	t.Run("case 15: checkouts whose stats/ links to one tree share one build", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v15")
		linked := t.TempDir()
		copyBootstrap(t, linked)
		if err := os.Symlink(filepath.Join(fix, "stats"), filepath.Join(linked, "stats")); err != nil {
			t.Fatal(err)
		}
		goPath, log := loggedGoPath(t, path, "")
		env := withPath(bootstrapEnv(t.TempDir()), goPath)
		for _, root := range []string{fix, linked} {
			if r := runBootstrap(t, root, env, filepath.Join(root, "scripts", "flow-guard"), "check-x"); r.rc != 0 {
				t.Fatalf("%s: rc=%d out=%s", root, r.rc, r.out())
			}
		}
		if got := builds(t, log); got != 1 {
			t.Fatalf("%d builds, want 1", got)
		}
	})
	t.Run("case 6: no go and no cached binary exits the cannot-answer code naming the missing go", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v6")
		r := runBootstrap(t, fix, withPath(bootstrapEnv(t.TempDir()), noGoPath), filepath.Join(fix, "scripts", "flow-guard"), "break-and-prove")
		if r.rc != 4 || !strings.HasPrefix(r.out(), "break-and-prove: cannot build flow-guard from ") || !strings.HasSuffix(r.out(), "no go on PATH") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 7: a failed build exits the cannot-answer code, shows go's error on stderr, caches nothing", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v7")
		writeFile(t, filepath.Join(fix, "stats/cmd/flow-guard/main.go"), "package main\n\nfunc main() { undefined() }\n", 0o644)
		cache := t.TempDir()
		r := runBootstrap(t, fix, withPath(bootstrapEnv(cache), path), filepath.Join(fix, "scripts", "flow-guard"), "break-and-prove")
		if r.rc != 4 || r.stdout != "" || !strings.Contains(r.stderr, "undefined") ||
			!strings.Contains(r.stderr, "break-and-prove: could not build flow-guard from") || len(cachedBinaries(t, cache)) != 0 {
			t.Fatalf("rc=%d stdout=%q stderr=%s cached=%v", r.rc, r.stdout, r.stderr, cachedBinaries(t, cache))
		}
	})
	t.Run("case 8: with no FLOW_GUARD_CACHE_DIR, XDG_CACHE_HOME or HOME the bootstrap exits the cannot-answer code", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v8")
		r := runBootstrap(t, fix, []string{"PATH=" + path}, filepath.Join(fix, "scripts", "flow-guard"), "break-and-prove")
		if r.rc != 4 || !strings.Contains(r.out(), "no cache location") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 9: the default cache is ${XDG_CACHE_HOME}/flow-guard/<checkout>/flow-guard", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v9")
		xdg := t.TempDir()
		r := runBootstrap(t, fix, withPath(bootstrapEnv("", "XDG_CACHE_HOME="+xdg), fakeGoPath(t, path, fakeGoBuild)), filepath.Join(fix, "scripts", "flow-guard"), "check-x")
		if bins := cachedBinaries(t, filepath.Join(xdg, "flow-guard")); r.rc != 0 || len(bins) != 1 {
			t.Fatalf("rc=%d out=%s bins=%v", r.rc, r.out(), bins)
		}
	})
	t.Run("case 10: a checkout without stats/ exits the cannot-answer code", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v10")
		if err := os.RemoveAll(filepath.Join(fix, "stats")); err != nil {
			t.Fatal(err)
		}
		r := runBootstrap(t, fix, withPath(bootstrapEnv(t.TempDir()), path), filepath.Join(fix, "scripts", "flow-guard"), "break-and-prove")
		if r.rc != 4 || !strings.Contains(r.out(), "no stats/ source tree") {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
	t.Run("case 11: a source edited mid-build is rebuilt on the next call", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v11")
		once := filepath.Join(t.TempDir(), "edited")
		goPath, log := loggedGoPath(t, path, fmt.Sprintf("[ -e '%s' ] || { : > '%s'; printf '// edited mid-build\\n' >> '%s'; }\n",
			once, once, filepath.Join(fix, "stats/cmd/flow-guard/main.go")))
		env := withPath(bootstrapEnv(t.TempDir()), goPath)
		boot := filepath.Join(fix, "scripts", "flow-guard")
		for i, want := range []int{1, 2, 2} {
			if r := runBootstrap(t, fix, env, boot, "check-x"); r.rc != 0 || builds(t, log) != want {
				t.Fatalf("call %d: rc=%d out=%s builds=%d, want %d", i+1, r.rc, r.out(), builds(t, log), want)
			}
		}
	})
	t.Run("case 12: a cross-compile environment neither breaks its own call nor poisons the cache", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v12")
		other, otherArch := "darwin", "amd64"
		if runtime.GOOS == "darwin" {
			other = "linux"
		}
		if runtime.GOARCH == "amd64" {
			otherArch = "arm64"
		}
		base := withPath(bootstrapEnv(t.TempDir()), path)
		boot := filepath.Join(fix, "scripts", "flow-guard")
		first := runBootstrap(t, fix, append(base, "GOOS="+other, "GOARCH="+otherArch, "GOFLAGS=-trimpath"), boot, "check-x")
		second := runBootstrap(t, fix, base, boot, "check-x")
		if first.rc != 0 || first.out() != "v12 check-x" || second.rc != 0 || second.out() != "v12 check-x" {
			t.Fatalf("first rc=%d out=%s; second rc=%d out=%s", first.rc, first.out(), second.rc, second.out())
		}
	})
	t.Run("case 13: a failed rename exits the cannot-answer code naming the install", func(t *testing.T) {
		t.Parallel()
		fix := newBootstrapFixture(t, "v13")
		goPath := fakeGoPath(t, path, "while [ $# -gt 0 ]; do [ \"$1\" = -o ] && cp /usr/bin/true \"$2\" && chmod 555 \"$(dirname \"$2\")\"; shift; done\n")
		cache := t.TempDir()
		r := runBootstrap(t, fix, withPath(bootstrapEnv(cache), goPath), filepath.Join(fix, "scripts", "flow-guard"), "break-and-prove")
		dirs, _ := os.ReadDir(cache)
		for _, d := range dirs {
			_ = os.Chmod(filepath.Join(cache, d.Name()), 0o755)
		}
		if r.rc != 4 || !strings.Contains(r.out(), "break-and-prove: could not install flow-guard into") || len(cachedBinaries(t, cache)) != 0 {
			t.Fatalf("rc=%d out=%s", r.rc, r.out())
		}
	})
}

// TestFlowGuardBootstrapRepoRootAndCodes pins what the bootstrap adds over
// scripts/lib/flow-guard.sh: FLOW_GUARD_REPO_ROOT reaches the guard as the
// physical checkout root, over any inherited value, and a call that cannot
// derive the binary exits its guard's own cannot-answer code after a
// "<name>:" opening.
func TestFlowGuardBootstrapRepoRootAndCodes(t *testing.T) {
	smoke.Heavy(t)
	path := os.Getenv("PATH")
	goBinary(t)
	fix := newBootstrapFixture(t, "root")
	writeFile(t, filepath.Join(fix, "stats/cmd/flow-guard/main.go"),
		"package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() { fmt.Println(os.Getenv(\"FLOW_GUARD_REPO_ROOT\")) }\n", 0o644)
	physical, err := filepath.EvalSymlinks(fix)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(fix, alias); err != nil {
		t.Fatal(err)
	}
	env := withPath(bootstrapEnv(t.TempDir()), path)

	t.Run("the physical checkout root reaches the guard", func(t *testing.T) {
		r := runBootstrap(t, alias, env, filepath.Join(alias, "scripts", "flow-guard"), "check-x")
		if r.rc != 0 || r.out() != physical {
			t.Fatalf("rc=%d out=%q, want %q", r.rc, r.out(), physical)
		}
	})
	t.Run("an inherited FLOW_GUARD_REPO_ROOT is replaced by the bootstrap's own root", func(t *testing.T) {
		r := runBootstrap(t, alias, append(env, "FLOW_GUARD_REPO_ROOT=/inherited/root"), filepath.Join(alias, "scripts", "flow-guard"), "check-x")
		if r.rc != 0 || r.out() != physical {
			t.Fatalf("rc=%d out=%q, want %q", r.rc, r.out(), physical)
		}
	})
	for _, c := range []struct {
		name string
		code int
	}{{"break-and-prove", 4}, {"check-dev-stack-fresh", 2}} {
		t.Run(c.name+" cannot answer with no go and nothing cached", func(t *testing.T) {
			fresh := newBootstrapFixture(t, "codes")
			r := runBootstrap(t, fresh, withPath(bootstrapEnv(t.TempDir()), noGoPath), filepath.Join(fresh, "scripts", "flow-guard"), c.name)
			if r.rc != c.code || r.stdout != "" || !strings.HasPrefix(r.stderr, c.name+": ") {
				t.Fatalf("rc=%d (want %d) stdout=%q stderr=%q", r.rc, c.code, r.stdout, r.stderr)
			}
		})
	}
}

// TestFlowGuardBootstrapStampsItsStart: the bootstrap exports FLOW_GUARD_START,
// its bash's $EPOCHREALTIME taken before any hashing or build, for flow-guard's
// bootstrap_ms; an inherited stamp -- a CwdCheckout re-exec through another
// worktree's bootstrap -- is kept, so the whole chain counts.
func TestFlowGuardBootstrapStampsItsStart(t *testing.T) {
	smoke.Heavy(t)
	path := os.Getenv("PATH")
	goBinary(t)
	if out, err := exec.Command("bash", "-c", `printf %s "${EPOCHREALTIME:-}"`).Output(); err != nil || len(out) == 0 {
		t.Skip("the bash on PATH has no $EPOCHREALTIME: the bootstrap stamps nothing")
	}
	fix := newBootstrapFixture(t, "stamp")
	writeFile(t, filepath.Join(fix, "stats/cmd/flow-guard/main.go"),
		"package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() { fmt.Println(os.Getenv(\"FLOW_GUARD_START\")) }\n", 0o644)
	env := withPath(bootstrapEnv(t.TempDir()), path)
	script := filepath.Join(fix, "scripts", "flow-guard")

	before := float64(time.Now().UnixMicro()) / 1e6
	r := runBootstrap(t, fix, env, script, "check-x")
	got, err := strconv.ParseFloat(strings.Replace(r.out(), ",", ".", 1), 64)
	if r.rc != 0 || err != nil || got < before || got > float64(time.Now().UnixMicro())/1e6 {
		t.Fatalf("rc=%d out=%q, want an $EPOCHREALTIME stamp taken during the call", r.rc, r.out())
	}
	if r := runBootstrap(t, fix, append(env, "FLOW_GUARD_START=123.5"), script, "check-x"); r.rc != 0 || r.out() != "123.5" {
		t.Fatalf("inherited: rc=%d out=%q, want the inherited 123.5", r.rc, r.out())
	}
}

// TestFlowGuardBootstrapInvocations: every way the bootstrap is reached — an
// absolute path, a path relative to the caller's directory, a chain of
// symlinks (relative and absolute hops), and setup.sh's PATH shim — finds the
// same physical checkout, under a path with a space in it, and leaves the
// guard in the caller's own logical working directory.
func TestFlowGuardBootstrapInvocations(t *testing.T) {
	smoke.Heavy(t)
	path := os.Getenv("PATH")
	goBinary(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fix := filepath.Join(parent, "a checkout")
	if err := os.Rename(newBootstrapFixture(t, "inv"), fix); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(fix, "stats/cmd/flow-guard/main.go"),
		"package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() { wd, _ := os.Getwd(); fmt.Println(os.Getenv(\"FLOW_GUARD_REPO_ROOT\") + \"|\" + wd) }\n", 0o644)
	boot := filepath.Join(fix, "scripts", "flow-guard")

	links := filepath.Join(parent, "link dir")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(links, boot)
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"rel": rel, "abs": boot, "chain": "rel"} {
		if err := os.Symlink(target, filepath.Join(links, name)); err != nil {
			t.Fatal(err)
		}
	}
	shims := filepath.Join(parent, "shim dir")
	writeFile(t, filepath.Join(shims, "flow-guard"), "#!/bin/sh\nexec '"+boot+"' \"$@\"\n", 0o755)

	caller := filepath.Join(parent, "caller dir")
	if err := os.MkdirAll(caller, 0o755); err != nil {
		t.Fatal(err)
	}
	callerAlias := filepath.Join(parent, "caller alias")
	if err := os.Symlink(caller, callerAlias); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()

	for _, c := range []struct{ name, dir, cmd string }{
		{"absolute", caller, boot},
		{"relative", filepath.Join(fix, "stats"), "../scripts/flow-guard"},
		{"relative from scripts/", filepath.Join(fix, "scripts"), "./flow-guard"},
		{"relative symlink", caller, filepath.Join(links, "rel")},
		{"absolute symlink", caller, filepath.Join(links, "abs")},
		{"symlink to a symlink", caller, filepath.Join(links, "chain")},
		{"symlink called by a relative path", links, "./chain"},
		{"PATH shim", caller, ""},
		{"from a symlinked working directory", callerAlias, boot},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := withPath(bootstrapEnv(cache, "PWD="+c.dir), path)
			cmd, args := c.cmd, []string{"check-x"}
			if cmd == "" {
				env = withPath(bootstrapEnv(cache, "PWD="+c.dir), shims+":"+path)
				cmd, args = "/bin/sh", []string{"-c", "flow-guard check-x"}
			}
			r := runBootstrap(t, c.dir, env, cmd, args...)
			if want := fix + "|" + c.dir; r.rc != 0 || r.out() != want {
				t.Fatalf("rc=%d out=%q, want %q", r.rc, r.out(), want)
			}
		})
	}
}
