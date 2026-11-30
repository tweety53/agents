// rebuildfullappsuitezip.go is rebuild-full-app-suite-zip.sh ported to Go
// (KAN-1020).
//
// rebuild-full-app-suite-zip.sh — rebuild <screenshots root>/full-app-suite.zip
// from exactly the PNGs full-app-suite.spec.ts produced. The rebuild lived only
// as inline bash in step 8 of skills/flow/visual-verify-verifier.md, so an
// in-run recapture never ran it and kan-1003's zip went stale twice; the
// verifier, the in-run fix loop (skills/flow/verify-fix-loop.md) and the base
// sync's recapture (skills/flow/sync-onto-base.md) all call this one script.
//
// Usage: rebuild-full-app-suite-zip.sh <worktree> <screenshots root>
//
// The PNG list is `resolve-visual-screenshots.sh <worktree> full-app-suite.spec.ts`.
// The old zip is removed first, so the archive never keeps a PNG the suite no
// longer produces. Every PNG's mtime is pinned to 1980-01-01 before zipping,
// since the zip stores it: a rebuild over unchanged images is byte-identical
// and commits nothing.
//
// Exit 0 the zip is written; 1 the resolver matched no PNG (nothing written);
// 2 cannot answer — a usage error, a relative <screenshots root> (it would land
// under the caller's working directory), a resolved PNG outside <screenshots
// root> (another checkout's root), a <screenshots root>
// other than the one the project's `screenshots` resolves to (a parent would
// write a second archive), the resolver's own exit 2, or a failing zip.
//
// The resolver, resolve-visual-screenshots, runs in this same binary
// (RunSibling). The archive is still Info-ZIP's `zip -q -X -j -@`, never
// archive/zip, whose headers differ: the first rebuild after the port would
// otherwise commit a different zip over unchanged images (decision zip-via-exec).

package visual

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The contract below moved here from the header of the deleted
// scripts/rebuild-full-app-suite-zip.sh shim (KAN-1058).
//
// flow-guard rebuild-full-app-suite-zip — rebuild <screenshots root>/full-app-suite.zip
// from exactly the PNGs full-app-suite.spec.ts produced.
//
// Usage: flow-guard rebuild-full-app-suite-zip <worktree> <screenshots root>
//
// Exit 0 the zip is written; 1 the resolver matched no PNG (nothing written);
// 2 cannot answer — a usage error, a relative <screenshots root> (it would land
// under the caller's working directory), a resolved PNG outside <screenshots
// root> (another checkout's root), a <screenshots root>
// other than the one the project's `screenshots` resolves to (a parent would
// write a second archive), the resolver's own exit 2, or a failing zip.
//
// The mechanism, and its full contract, is
// stats/internal/guard/visual/rebuildfullappsuitezip.go; its test is
// stats/internal/guard/visual/rebuild_full_app_suite_zip_test.go.

func init() { core.Registry["rebuild-full-app-suite-zip"] = rebuildFullAppSuiteZip }

func rebuildFullAppSuiteZip(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: flow-guard rebuild-full-app-suite-zip <worktree> <screenshots root>")
		core.Reason(env, "usage")
		return 2
	}
	if !filepath.IsAbs(args[1]) {
		fmt.Fprintf(stderr, "rebuild-full-app-suite-zip: <screenshots root> %q is relative — pass it resolved the way flow-guard resolve-visual-screenshots resolves it\n", args[1])
		core.Reason(env, "screenshots-root-is-relative")
		return 2
	}
	abs := func(p string) string {
		if env.Dir != "" && !filepath.IsAbs(p) {
			return filepath.Join(env.Dir, p)
		}
		return p
	}
	zipPath := args[1] + "/full-app-suite.zip"

	resolve := core.RunSibling(env, "resolve-visual-screenshots", args[0], "full-app-suite.spec.ts")
	resolve.Env = core.ChildEnv(env)
	resolve.Stderr = stderr
	out, err := resolve.Output()
	list, rc := strings.TrimRight(string(out), "\n"), core.ExitCode(err)
	// A resolver that cannot answer (exit 2) leaves the old zip alone: only a resolved list replaces it.
	if rc == 2 {
		core.Reason(env, "resolver-cannot-answer")
		return 2
	}
	// A root no resolved PNG lies under is the wrong root: zipping there
	// leaves a stray archive in another checkout (kan-1009 wrote one into
	// the backend main checkout). Refused before the old zip is touched.
	if rc == 0 {
		for _, png := range strings.Split(list, "\n") {
			if !strings.HasPrefix(abs(png), filepath.Clean(args[1])+"/") {
				fmt.Fprintf(stderr, "rebuild-full-app-suite-zip: %s lies outside <screenshots root> %s — pass `screenshots` resolved the way flow-guard resolve-visual-screenshots resolves it\n", png, args[1])
				core.Reason(env, "lies-outside-screenshots-root")
				return 2
			}
		}
	}
	// Every PNG also lies under any parent of the configured root, so a
	// parent passed as the root would write a second archive beside the
	// configured one, and with no suite PNG (exit 1) would delete a zip that
	// is not this suite's: the root must be the one `screenshots` resolves
	// to. The resolver exited 0 or 1, so the configured root resolves.
	if want, _ := rvsSearchRoot(env, args[0], io.Discard); filepath.Clean(want) != filepath.Clean(args[1]) {
		fmt.Fprintf(stderr, "rebuild-full-app-suite-zip: <screenshots root> %s is not the configured `screenshots` root %s\n", args[1], want)
		core.Reason(env, "not-the-configured-root")
		return 2
	}
	os.Remove(abs(zipPath))
	if rc != 0 {
		core.Reason(env, "resolver-failed")
		return rc
	}
	epoch := time.Date(1980, 1, 1, 0, 0, 0, 0, time.Local)
	for _, png := range strings.Split(list, "\n") {
		// touch -t: creates a missing file; a failure exits as xargs did, 123.
		f, err := os.OpenFile(abs(png), os.O_CREATE|os.O_WRONLY, 0o666)
		if err == nil {
			f.Close()
			err = os.Chtimes(abs(png), epoch, epoch)
		}
		if err != nil {
			fmt.Fprintf(stderr, "rebuild-full-app-suite-zip: cannot pin the mtime of %s: %v\n", png, err)
			core.Reason(env, "cannot-pin-the-mtime")
			return 123
		}
	}
	zipBin := "zip"
	if p, ok := core.LookPath(env, "zip"); ok {
		zipBin = p
	}
	zip := exec.Command(zipBin, "-q", "-X", "-j", "-@", zipPath)
	zip.Dir, zip.Env = env.Dir, core.ChildEnv(env)
	zip.Stdin = strings.NewReader(list + "\n")
	zip.Stdout, zip.Stderr = stdout, stderr
	if zip.Run() != nil {
		core.Reason(env, "zip-failed")
		return 2
	}
	return 0
}
