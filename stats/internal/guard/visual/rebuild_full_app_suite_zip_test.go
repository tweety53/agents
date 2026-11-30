package visual

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// TestRebuildFullAppSuiteZip carries the cases of the retired
// scripts/test-rebuild-full-app-suite-zip.sh. Every step runs twice, on twin
// projects: through the Go guard and through the bash at 8c54d6d3, whose
// resolve-visual-screenshots.sh sibling is the live shim. Each step asserts
// the harness's expectation and byte-for-byte stdout/stderr/exit parity, with
// each twin's root written as <P>.
func TestRebuildFullAppSuiteZip(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip is not on PATH")
	}
	repo, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	bashDir := t.TempDir()
	guardtest.WriteExec(t, filepath.Join(bashDir, "rebuild-full-app-suite-zip.sh"),
		string(guardtest.HistoricalFile(t, repo, "8c54d6d3", "scripts/rebuild-full-app-suite-zip.sh")))
	// The bash's sibling, now run through the bootstrap.
	guardtest.WriteExec(t, filepath.Join(bashDir, "resolve-visual-screenshots.sh"), "#!/bin/sh\nexec '"+filepath.Join(repo, "scripts/flow-guard")+"' resolve-visual-screenshots \"$@\"\n")
	environ := append(os.Environ(), "FLOW_GUARD_CACHE_DIR="+guardtest.GuardCache(t), "FLOW_GUARD_REPO_ROOT="+repo)
	getenv := func(k string) string {
		for i := len(environ) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(environ[i], k+"="); ok {
				return v
			}
		}
		return ""
	}

	type twin struct{ root string }
	newTwin := func(t *testing.T) twin {
		p := t.TempDir()
		guardtest.WriteFile(t, filepath.Join(p, ".flow/project.md"), "# p\n\n## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `screenshots` | `shots` |\n")
		guardtest.WriteFile(t, filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/a.png"), "a")
		guardtest.WriteFile(t, filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/b.png"), "b")
		guardtest.WriteFile(t, filepath.Join(p, "shots/other.spec.ts-snapshots/c.png"), "c")
		return twin{p}
	}
	type res struct {
		rc          int
		out, errOut string
	}
	runGo := func(p string, args ...string) res {
		var o, e bytes.Buffer
		rc := core.Registry["rebuild-full-app-suite-zip"](args, core.Env{Getenv: getenv, Environ: func() []string { return environ }, Dir: p}, &o, &e)
		return res{rc, strings.ReplaceAll(o.String(), p, "<P>"), strings.ReplaceAll(e.String(), p, "<P>")}
	}
	runBash := func(t *testing.T, p string, args ...string) res {
		cmd := exec.Command("bash", append([]string{filepath.Join(bashDir, "rebuild-full-app-suite-zip.sh")}, args...)...)
		cmd.Dir, cmd.Env = p, environ
		var o, e bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &e
		rc := 0
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatal(err)
			}
			rc = ee.ExitCode()
		}
		// The port spells its usage as a flow-guard call.
		errOut := strings.ReplaceAll(e.String(), "usage: rebuild-full-app-suite-zip.sh", "usage: flow-guard rebuild-full-app-suite-zip")
		return res{rc, strings.ReplaceAll(o.String(), p, "<P>"), strings.ReplaceAll(errOut, p, "<P>")}
	}
	// rebuild runs one step on both twins: the Go result, after asserting parity.
	rebuild := func(t *testing.T, g, b twin, args func(p string) []string) res {
		t.Helper()
		gr, br := runGo(g.root, args(g.root)...), runBash(t, b.root, args(b.root)...)
		if gr != br {
			t.Fatalf("port %+v\nbash %+v", gr, br)
		}
		return gr
	}
	full := func(p string) []string { return []string{p, p + "/shots"} }
	entries := func(t *testing.T, p string) string {
		t.Helper()
		out, err := exec.Command("unzip", "-Z1", filepath.Join(p, "shots/full-app-suite.zip")).Output()
		if err != nil {
			t.Fatalf("unzip -Z1: %v", err)
		}
		names := strings.Fields(string(out))
		sort.Strings(names)
		return strings.Join(names, " ")
	}
	zipBytes := func(t *testing.T, p string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(p, "shots/full-app-suite.zip"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	both := func(g, b twin, f func(p string)) { f(g.root); f(b.root) }

	t.Run("case 1 the suite's PNGs only", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		if r := rebuild(t, g, b, full); r.rc != 0 || entries(t, g.root) != "a.png b.png" {
			t.Errorf("exit %d, entries %q", r.rc, entries(t, g.root))
		}
	})

	t.Run("case 2 byte-identical rebuild", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		rebuild(t, g, b, full)
		first := zipBytes(t, g.root)
		both(g, b, func(p string) {
			now := time.Now().Add(-time.Hour) // far enough to leave zip's 2-second mtime granularity
			if err := os.Chtimes(filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/a.png"), now, now); err != nil {
				t.Fatal(err)
			}
		})
		rebuild(t, g, b, full)
		if !bytes.Equal(zipBytes(t, g.root), first) {
			t.Error("the rebuild differs")
		}
		if !bytes.Equal(zipBytes(t, g.root), zipBytes(t, b.root)) {
			t.Error("the Go zip differs from the bash zip")
		}
	})

	t.Run("case 3 a gone PNG leaves the zip", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		rebuild(t, g, b, full)
		both(g, b, func(p string) { os.Remove(filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/b.png")) })
		rebuild(t, g, b, full)
		if got := entries(t, g.root); got != "a.png" {
			t.Errorf("entries %q", got)
		}
	})

	t.Run("case 4 nothing to zip", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		rebuild(t, g, b, full)
		both(g, b, func(p string) {
			os.Remove(filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/a.png"))
			os.Remove(filepath.Join(p, "shots/full-app-suite.spec.ts-snapshots/b.png"))
		})
		r := rebuild(t, g, b, full)
		if _, err := os.Stat(filepath.Join(g.root, "shots/full-app-suite.zip")); r.rc != 1 || err == nil {
			t.Errorf("exit %d, zip stat err %v", r.rc, err)
		}
	})

	t.Run("case 5 usage", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		if r := rebuild(t, g, b, func(p string) []string { return []string{p} }); r.rc != 2 {
			t.Errorf("exit %d", r.rc)
		}
	})

	t.Run("case 6 cannot answer keeps the zip", func(t *testing.T) {
		t.Parallel()
		g, b := newTwin(t), newTwin(t)
		rebuild(t, g, b, full)
		both(g, b, func(p string) { guardtest.WriteFile(t, filepath.Join(p, ".flow/project.md"), "# p\n") })
		r := rebuild(t, g, b, full)
		if _, err := os.Stat(filepath.Join(g.root, "shots/full-app-suite.zip")); r.rc != 2 || err != nil {
			t.Errorf("exit %d, zip stat err %v", r.rc, err)
		}
	})

	// The bash twin zips into any root, so the Go port runs alone (kan-1009:
	// a backend main checkout given as the root kept a stray zip).
	t.Run("case 8 a root no PNG lies under", func(t *testing.T) {
		t.Parallel()
		g, other := newTwin(t), t.TempDir()
		r := runGo(g.root, g.root, other)
		if _, err := os.Stat(filepath.Join(other, "full-app-suite.zip")); r.rc != 2 || err == nil || !strings.Contains(r.errOut, "outside <screenshots root>") {
			t.Errorf("exit %d, zip stat err %v, stderr %q; want 2 and no zip", r.rc, err, r.errOut)
		}
	})

	// The bash twin zips into a parent of the configured root, so the Go port
	// runs alone: every PNG lies under the parent too, and a second archive
	// would be written beside the configured one.
	t.Run("case 9 a root other than the configured one", func(t *testing.T) {
		t.Parallel()
		g := newTwin(t)
		r := runGo(g.root, g.root, g.root)
		if _, err := os.Stat(filepath.Join(g.root, "full-app-suite.zip")); r.rc != 2 || err == nil || !strings.Contains(r.errOut, "is not the configured") {
			t.Errorf("exit %d, zip stat err %v, stderr %q; want 2 and no zip", r.rc, err, r.errOut)
		}
	})

	// With no suite PNG (resolver exit 1) a wrong root still keeps its zip:
	// the root is compared before the old zip is removed.
	t.Run("case 9b a wrong root when no suite PNG resolves", func(t *testing.T) {
		t.Parallel()
		g, other := newTwin(t), t.TempDir()
		for _, n := range []string{"a", "b"} {
			if err := os.Remove(filepath.Join(g.root, "shots/full-app-suite.spec.ts-snapshots", n+".png")); err != nil {
				t.Fatal(err)
			}
		}
		guardtest.WriteFile(t, filepath.Join(other, "full-app-suite.zip"), "z")
		r := runGo(g.root, g.root, other)
		if _, err := os.Stat(filepath.Join(other, "full-app-suite.zip")); r.rc != 2 || err != nil || !strings.Contains(r.errOut, "is not the configured") {
			t.Errorf("exit %d, zip stat err %v, stderr %q; want 2 and the zip kept", r.rc, err, r.errOut)
		}
	})

	// The bash twin accepts a relative root, so the Go port runs alone.
	t.Run("case 7 relative screenshots root", func(t *testing.T) {
		t.Parallel()
		g := newTwin(t)
		r := runGo(g.root, g.root, "shots")
		if r.rc != 2 || !strings.Contains(r.errOut, `"shots"`) {
			t.Errorf("exit %d, stderr %q; want 2 naming \"shots\"", r.rc, r.errOut)
		}
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{g.root, filepath.Join(g.root, "shots"), cwd, filepath.Join(cwd, "shots")} {
			if _, err := os.Stat(filepath.Join(d, "full-app-suite.zip")); err == nil {
				t.Errorf("full-app-suite.zip written under %s", d)
			}
		}
	})
}
