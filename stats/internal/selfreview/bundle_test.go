package selfreview

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// fakeGit answers every Output call with canned stdout, recording the
// invocations; calls whose repo is in failOn report an error instead, the
// way a missing ref, a missing path or an absent repository fails git.
type fakeGit struct {
	responses map[string]string
	failOn    map[string]bool
	calls     []string
}

func (f *fakeGit) Output(repo string, args ...string) ([]byte, error) {
	invoked := repo + " " + strings.Join(args, " ")
	f.calls = append(f.calls, invoked)
	if f.failOn[invoked] {
		return nil, errors.New("git failed: " + invoked)
	}
	if out, ok := f.responses[invoked]; ok {
		return []byte(out), nil
	}
	return nil, errors.New("git has no canned answer for: " + invoked)
}

// gitAt answers repo's git calls with the canned stdout keyed by the args
// joined with spaces; every other call fails, as a missing ref does.
func gitAt(repo string, answers map[string]string) *fakeGit {
	responses := map[string]string{}
	for args, out := range answers {
		responses[repo+" "+args] = out
	}
	return &fakeGit{responses: responses, failOn: map[string]bool{}}
}

// writeChangeDir writes the change's files under the change directory in
// repo, as a /flow run keeps them.
func writeChangeDir(t *testing.T, repo, name string, files map[string]string) {
	t.Helper()
	for file, body := range files {
		path := filepath.Join(repo, "spectre/changes", name, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBundleAssemblyRendersStoreSources(t *testing.T) {
	t.Parallel()
	run := records.Run{
		Change: "demo",
		Dispatches: []records.Dispatch{{
			Seq: 1, Role: "implementer", Model: "sonnet", SessionToken: "mf-demo",
		}},
	}
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{"tasks.md": "# demo tasks\n"})

	bundle, err := Bundle("demo", run, "", false, false, "", "", []string{repo}, nil, gitAt(repo, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	for _, want := range []string{
		"# Self-review context bundle for demo",
		"## .flow/sdd/ledgers/demo.md",
		"## .flow/sdd/reviews/demo-panel.md",
		"## .flow/changes/demo/tasks.md",
		"# demo tasks",
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
	if strings.Contains(bundle, "skipped: .flow/sdd/ledgers/demo.md") {
		t.Errorf("ledger rendered but reported skipped:\n%s", bundle)
	}
	for _, label := range []string{
		".flow/changes/demo/narrative.md",
		".flow/changes/demo/visual-verification.md",
	} {
		if !strings.Contains(bundle, "skipped: "+label+" (absent)") {
			t.Errorf("absent source %q not reported skipped:\n%s", label, bundle)
		}
	}
	if strings.Contains(bundle, "design.md") {
		t.Errorf("design.md is not a bundle source, yet the bundle names it:\n%s", bundle)
	}
	// The labels name the change directory repo-relatively: no absolute
	// repository path may appear anywhere in the bundle.
	if strings.Contains(bundle, repo) {
		t.Errorf("bundle leaks a repository path:\n%s", bundle)
	}
}

func TestBundleAssemblySkipsAbsentSources(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	// A change the store has never heard of renders nothing: the ledger
	// needs dispatch rows and the panel needs any row at all.
	if !strings.Contains(bundle, "found: 0 of 10 sources; skipped: 10 of 10 sources") {
		t.Errorf("summary line wrong:\n%s", bundle)
	}
	if strings.Contains(bundle, "## .flow/sdd/ledgers/demo.md") {
		t.Errorf("no dispatch rows, yet a ledger section rendered:\n%s", bundle)
	}
	if strings.Contains(bundle, "## .flow/sdd/reviews/demo-panel.md") {
		t.Errorf("no rows at all, yet a panel section rendered:\n%s", bundle)
	}
	if !strings.Contains(bundle, "skipped: git log --stat (absent)") {
		t.Errorf("no repository recorded, yet git log resolved:\n%s", bundle)
	}
	if strings.Contains(bundle, "note: repository") {
		t.Errorf("no repository was supplied, yet an unreadable note appeared:\n%s", bundle)
	}
}

// TestBundleAssemblyNotesUnreadableRepo pins the refused-versus-absent
// split: a supplied repository git cannot read at all is named in a note
// line, never folded into the same "skipped (absent)" a change that was
// simply has no directory on disk wears.
func TestBundleAssemblyNotesUnreadableRepo(t *testing.T) {
	t.Parallel()
	bogus := filepath.Join(t.TempDir(), "not-a-repo")

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{bogus}, nil, gitAt(bogus, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if !strings.Contains(bundle, "note: repository "+bogus+" could not be read") {
		t.Errorf("unreadable repository not noted:\n%s", bundle)
	}
	if !strings.Contains(bundle, "skipped: .flow/changes/demo/tasks.md (absent)") {
		t.Errorf("unreadable repository's sources not skipped:\n%s", bundle)
	}
}

// TestBundleGitBudgetCapsSlowRepository pins the bundle's overall git
// budget: an ExecRunner whose Deadline has passed fails every call without
// running git, so Bundle still returns, degraded, naming the unreadable
// repositories.
func TestBundleGitBudgetCapsSlowRepository(t *testing.T) {
	t.Parallel()
	repos := []string{t.TempDir(), t.TempDir()}
	runner := ExecRunner{Deadline: time.Now().Add(-time.Second)}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", repos, nil, runner)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if !strings.Contains(bundle, "could not be read") {
		t.Errorf("degraded bundle does not name the unreadable repositories:\n%s", bundle)
	}
}

// TestUnreadableRepoProbeIsGitDir pins the health probe's command shape:
// `rev-parse --git-dir` answers for any repository, commit-less ones
// included — a mutant probing a ref instead would stamp a false note on a
// valid repository that simply has no commits yet.
func TestUnreadableRepoProbeIsGitDir(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	g := gitAt(repo, map[string]string{"rev-parse --git-dir": repo + "/.git"})

	if _, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g); err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	for _, call := range g.calls {
		if strings.HasPrefix(call, repo+" rev-parse") && call != repo+" rev-parse --git-dir" {
			t.Errorf("health probe issued %q, want rev-parse --git-dir", call)
		}
	}
}

func TestBundleElidesMatrixRowsUnderAnyMatrixHeading(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{
		"tasks.md": "# demo tasks\n",
		"visual-verification.md": "# Visual verification — demo\n\n## Element × property matrices\n\n" +
			"### cardio-add-workout:cardio-add-workout-A1 matrix (A1)\n\n| element | x |\n|---|---|\n| ROW-H3 | 1 |\n\n" +
			"## Matrix\n\n| element | x |\n|---|---|\n| ROW-H2 | 1 |\n\n" +
			"### Departures\n\n| element | departure |\n|---|---|\n| bar | colour |\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, gitAt(repo, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	for _, want := range []string{"### cardio-add-workout:cardio-add-workout-A1 matrix (A1)", "## Matrix", "_(3 matrix rows elided)_", "| bar | colour |"} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
	for _, gone := range []string{"ROW-H3", "ROW-H2"} {
		if strings.Contains(bundle, gone) {
			t.Errorf("bundle still carries matrix row %q:\n%s", gone, bundle)
		}
	}
}

func TestBundleElidesBandsSeamsAndInkSections(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{
		"tasks.md": "# demo tasks\n",
		"visual-verification.md": "# Visual verification — demo\n\nHEADER-LINE\n\n## Verify\n\nVERIFY-LINE\n\n" +
			"## Views\n\n- q2: departure — VERDICT-LINE\n\n" +
			"## Bands and seams (raw summaries)\n\n### q2-answer\n\nBAND-LINE\n\n" +
			"## Ink (runs through each band)\n\nINK-LINE\n\n## Motions\n\nMOTION-LINE\n\n### Q1 sweeps (rows, ink)\n\nSWEEP-LINE\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, gitAt(repo, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	label := ".flow/changes/demo/visual-verification.md"
	for _, want := range []string{"HEADER-LINE", "VERIFY-LINE", "VERDICT-LINE", "MOTION-LINE", "SWEEP-LINE",
		"_(6 lines elided: Bands and seams (raw summaries) — in " + label + ")_",
		"_(4 lines elided: Ink (runs through each band) — in " + label + ")_"} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
	for _, gone := range []string{"BAND-LINE", "INK-LINE", "### q2-answer"} {
		if strings.Contains(bundle, gone) {
			t.Errorf("bundle still carries measurement line %q:\n%s", gone, bundle)
		}
	}
}

func TestBundleElidesMatrixRowsAndPNGStatLines(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{
		"tasks.md": "# demo tasks\n",
		"visual-verification.md": "# Visual verification — demo\n\n### Departures\n\n" +
			"| element | departure |\n|---|---|\n| bar | colour |\n\n" +
			"#### cardio-R1 matrix\n\n| prop | ok |\n|---|---|\n| ROW-ONE | yes |\n```sh\n# FENCED-COMMENT\n```\n| ROW-TWO | yes |\n\n" +
			"### Notes\n\n```md\n#### FENCED-HEADING\n| FENCED-ROW | kept |\n```\n\n## Motions\n",
	})
	g := gitAt(repo, map[string]string{
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
		"merge-base HEAD origin/main":                           "base0\n",
		"log --first-parent --stat base0..HEAD": "commit c1\n\n    feat(demo): a with a screenshot\n\n" +
			" a.go     | 1 +\n shot.png | Bin 0 -> 4 bytes\n 2 files changed, 1 insertion(+)\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	for _, want := range []string{"| bar | colour |", "#### cardio-R1 matrix", "_(3 matrix rows elided)_", "_(1 matrix rows elided)_", "# FENCED-COMMENT", "| FENCED-ROW | kept |", "## Motions"} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
	for _, gone := range []string{"ROW-ONE", "ROW-TWO", "| prop | ok |"} {
		if strings.Contains(bundle, gone) {
			t.Errorf("bundle still carries matrix row %q:\n%s", gone, bundle)
		}
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	if !strings.Contains(gitLog, "a.go") || strings.Contains(gitLog, "shot.png") {
		t.Errorf("git log --stat must name a.go and not shot.png:\n%s", gitLog)
	}
}

// TestBundleAssemblyGitLogFallsBackToChangeBranch pins the KAN-583
// fallback: a change with no change directory — a /flow-fast change — still
// gets its git-log source, derived from the main checkout the caller
// passes as the change branch's own commits against the remote default
// branch. The branch's commits exist and there is no change directory;
// absent must not be the answer.
func TestBundleAssemblyGitLogFallsBackToChangeBranch(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	g := gitAt(repo, map[string]string{
		"rev-parse --git-dir": ".git\n",
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
		"log --stat origin/main..demo":                          "commit impl1\n\n    feat(demo): do the thing\n\n app.go | 1 +\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if strings.Contains(bundle, "skipped: git log --stat") {
		t.Fatalf("git log source resolved from the change branch but reported skipped:\n%s", bundle)
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	if !strings.Contains(gitLog, "commit impl1") {
		t.Errorf("git log section missing the change branch's commit:\n%s", gitLog)
	}
	// One found source — the git log; every other source a flow-fast run
	// has no change directory to read and no store rows to render.
	if !strings.Contains(bundle, "found: 1 of 10 sources; skipped: 9 of 10 sources") {
		t.Errorf("summary line wrong:\n%s", bundle)
	}
}

// TestBundleAssemblyGitLogHonoursRecordedBase pins that a change cut from
// a recorded base (branch.<change>.flowBase) logs against that base, so the
// base branch's own commits never read as the change's.
func TestBundleAssemblyGitLogHonoursRecordedBase(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	g := gitAt(repo, map[string]string{
		"rev-parse --git-dir":                                   ".git\n",
		"config --get branch.demo.flowBase":                     "feature\n",
		"log --stat origin/feature..demo":                       "commit impl1\n\n    feat(demo): do the thing\n",
		"log --stat origin/main..demo":                          "commit feature1\n\n    feat(feature): base work\n",
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	if !strings.Contains(gitLog, "commit impl1") {
		t.Errorf("git log section missing the change branch's commit:\n%s", gitLog)
	}
	if strings.Contains(gitLog, "commit feature1") {
		t.Errorf("git log section carries the recorded base's own commit:\n%s", gitLog)
	}
}

// TestBundleAssemblyGitLogStaysAbsentWhenBranchMissing pins the fallback's
// degradation: no change branch to walk — it landed and was deleted, or
// never existed — leaves the source skipped, never a confident wrong
// answer.
func TestBundleAssemblyGitLogStaysAbsentWhenBranchMissing(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	g := gitAt(repo, map[string]string{
		"rev-parse --git-dir": ".git\n",
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if !strings.Contains(bundle, "skipped: git log --stat (absent)") {
		t.Errorf("no change branch to walk, yet git log resolved:\n%s", bundle)
	}
}

// TestBundleAssemblyPrefersStoreRenderOverCommittedRecord pins the
// precedence: the store is the terminal record, so rows that DID reach it
// render the sections, and a ledger.md or panel.md a change
// directory carried is never served beside them.
func TestBundleAssemblyPrefersStoreRenderOverCommittedRecord(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{
		"tasks.md":  "# demo tasks\n",
		"ledger.md": "# SDD ledger — demo (stale copy)\n",
		"panel.md":  "# Review panel — demo (stale copy)\n",
	})
	run := records.Run{
		Change: "demo",
		Dispatches: []records.Dispatch{{
			Seq: 1, Role: "implementer", Model: "sonnet", SessionToken: "mf-demo",
		}},
	}

	bundle, err := Bundle("demo", run, "", false, false, "", "", []string{repo}, nil, gitAt(repo, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if !strings.Contains(bundle, "## .flow/sdd/ledgers/demo.md") {
		t.Errorf("store ledger not rendered:\n%s", bundle)
	}
	for _, stale := range []string{
		"## .flow/changes/demo/ledger.md",
		"## .flow/changes/demo/panel.md",
		"stale copy",
	} {
		if strings.Contains(bundle, stale) {
			t.Errorf("bundle serves the committed copy beside the store render:\n%s", bundle)
		}
	}
}

// TestBundleAssemblyRendersRecordsFromTheStoreOnly pins that the ledger and
// panel come from the store alone: with no store rows they are skipped
// under the store labels, and copies the change directory carries are
// never read.
func TestBundleAssemblyRendersRecordsFromTheStoreOnly(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeChangeDir(t, repo, "demo", map[string]string{
		"tasks.md":  "# demo tasks\n",
		"ledger.md": "# SDD ledger — demo (committed copy)\n",
		"panel.md":  "# Review panel — demo (committed copy)\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, gitAt(repo, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	for _, want := range []string{
		"skipped: .flow/sdd/ledgers/demo.md (absent)",
		"skipped: .flow/sdd/reviews/demo-panel.md (absent)",
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
	for _, gone := range []string{"committed copy", "## .flow/changes/demo/ledger.md", "## .flow/changes/demo/panel.md"} {
		if strings.Contains(bundle, gone) {
			t.Errorf("bundle reads a committed record copy (%q):\n%s", gone, bundle)
		}
	}
}

func TestBundleRefusesInvalidName(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}
	if _, err := Bundle("../escape", records.Run{}, "", false, false, "", "", nil, nil, g); err == nil {
		t.Fatal("an invalid change name must be refused, not assembled")
	}
}

// TestBundleServesRecordedSummaryFirst asserts the recorded change summary
// is the bundle's first source: the change's own statement of what it did
// and why is the central content a deferred reasoning pass reads, served
// verbatim from the store, ahead of the ledger and every history-derived
// source, and counted in the found line.
func TestBundleServesRecordedSummaryFirst(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo"}
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", run, "# Change summary\n\nwhat changed and why", true, false, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	summaryAt := strings.Index(bundle, "## change summary")
	ledgerAt := strings.Index(bundle, "## .flow/sdd/ledgers/demo.md")
	if summaryAt == -1 {
		t.Fatalf("bundle carries no change summary section:\n%s", bundle)
	}
	if ledgerAt != -1 && ledgerAt < summaryAt {
		t.Errorf("ledger section precedes the change summary:\n%s", bundle)
	}
	for _, want := range []string{
		"## change summary",
		"what changed and why",
		"found: 1 of 10 sources",
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("bundle missing %q:\n%s", want, bundle)
		}
	}
}

// TestBundleSkipsAbsentSummary asserts the missing-source shape: a change
// with no recorded summary reports it skipped like any other absent
// source, in the same words, and the found line counts the nine sources.
func TestBundleSkipsAbsentSummary(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if !strings.Contains(bundle, "found: 0 of 10 sources; skipped: 10 of 10 sources") {
		t.Errorf("summary line wrong:\n%s", bundle)
	}
	if !strings.Contains(bundle, "skipped: change summary (absent)") {
		t.Errorf("absent summary not reported skipped:\n%s", bundle)
	}
	if strings.Contains(bundle, "## change summary") {
		t.Errorf("no summary recorded, yet a section rendered:\n%s", bundle)
	}
}

func TestBundleNamesRecordsLossWhenPanelRanWithoutDispatches(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, true, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if !strings.Contains(bundle, "note: RECORDS LOSS") {
		t.Errorf("bundle carries no records-loss note:\n%s", bundle)
	}
	if !strings.Contains(bundle, "no dispatch rows") {
		t.Errorf("records-loss note never names the missing dispatch rows:\n%s", bundle)
	}
	// The note is a note, not a source: the found/skipped line still
	// counts exactly the nine real sources.
	if !strings.Contains(bundle, "found: 0 of 10 sources; skipped: 10 of 10 sources") {
		t.Errorf("found/skipped line disturbed by the note:\n%s", bundle)
	}
	if strings.Contains(bundle, "skipped: note:") {
		t.Errorf("the note leaked into the skipped list:\n%s", bundle)
	}
}

func TestBundleNoRecordsLossNoteWhenPanelDidNotRun(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if strings.Contains(bundle, "RECORDS LOSS") {
		t.Errorf("bundle names a records loss with no panel stage run behind it:\n%s", bundle)
	}
}

func TestBundleNoRecordsLossNoteWhenDispatchesExist(t *testing.T) {
	t.Parallel()
	run := records.Run{
		Change:     "demo",
		Dispatches: []records.Dispatch{{Seq: 1, Role: "implementer", Model: "sonnet"}},
	}
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", run, "", false, true, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}

	if strings.Contains(bundle, "RECORDS LOSS") {
		t.Errorf("bundle names a records loss while the store holds dispatch rows:\n%s", bundle)
	}
}

func TestBundleNamesTheServingBuild(t *testing.T) {
	t.Parallel()
	g := &fakeGit{responses: map[string]string{}, failOn: map[string]bool{}}

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "build 02a3d012e12a (2026-10-18T20:46:11Z)", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if !strings.Contains(bundle, "\nnote: served by flowd build 02a3d012e12a (2026-10-18T20:46:11Z) — ") {
		t.Errorf("no build note:\n%s", bundle)
	}

	bundle, err = Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", nil, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if strings.Contains(bundle, "served by flowd") {
		t.Errorf("an empty build still rendered a note:\n%s", bundle)
	}
}

// TestBundleRendersRequests pins a /flow-interactive session's git-log
// source (KAN-1061, the flow-interactive skill's Explicit stop step 2): each request in n
// order under `### Request <n>: <title> — <outcome>`, a landed one followed
// by its base..commit range's `git log --stat`, in place of the session
// branch's own log, which is empty by stop time; with no requests the
// section is the change branch's log as before.
func TestBundleRendersRequests(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	const base, first, landed = "base00000000000", "first0000000000", "landed000000000"
	g := gitAt(repo, map[string]string{
		"rev-parse --git-dir":                                   ".git\n",
		"log --format=%H " + base + ".." + landed:               landed + "\n" + first + "\n",
		"log -1 --stat " + landed:                               "commit " + landed + "\n\n    feat(b): second landed\n",
		"log -1 --stat " + first:                                "commit " + first + "\n\n    feat(a): first landed\n",
		"log --stat origin/main..demo":                          "commit changebranch\n",
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
	})

	requests := []records.Request{
		{N: 2, Title: "Answer why", Outcome: "answered", State: "answered"},
		{N: 1, Title: "Fix the pill", Outcome: "landed", State: "landed", BaseSHA: base, CommitSHA: landed},
	}
	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, requests, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	one := strings.Index(gitLog, "### Request 1: Fix the pill — landed")
	two := strings.Index(gitLog, "### Request 2: Answer why — answered")
	if one < 0 || two < 0 || one > two {
		t.Fatalf("git log section lacks the two request headings in n order:\n%s", gitLog)
	}
	landedLog := gitLog[one:two]
	for _, sha := range []string{first, landed} {
		if !strings.Contains(landedLog, "commit "+sha) {
			t.Errorf("request 1's log lacks commit %s:\n%s", sha, landedLog)
		}
	}
	if strings.Contains(gitLog[two:], "commit ") {
		t.Errorf("an answered request carries a log:\n%s", gitLog[two:])
	}
	if strings.Contains(gitLog, "changebranch") {
		t.Errorf("git log section carries the change branch's own log:\n%s", gitLog)
	}
	for _, c := range g.calls {
		if strings.HasSuffix(c, "..demo") {
			t.Errorf("Bundle read the change branch's range %q with requests present", c)
		}
	}

	plain, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{repo}, nil, g)
	if err != nil {
		t.Fatalf("Bundle without requests: %v", err)
	}
	if strings.Contains(plain, "### Request") || !strings.Contains(plain, "commit changebranch") {
		t.Errorf("a change without requests must log the change branch, no request headings:\n%s", plain)
	}
}

// TestRequestsLogPrintsEachCommitOnce pins requestsLog's de-duplication
// (kan-1081 self-review, F6): two requests whose landed ranges share commits
// print each commit's --stat block once, under the first request, and the
// second names it as landed with that request; an empty title renders
// (untitled).
func TestRequestsLogPrintsEachCommitOnce(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	const base, c1, c2, c3 = "base0000000000000", "c1aaaaaaaaaaaaaa", "c2bbbbbbbbbbbbbb", "c3cccccccccccccc"
	g := gitAt(repo, map[string]string{
		"log --format=%H " + base + ".." + c2: c2 + "\n" + c1 + "\n",
		"log --format=%H " + c2 + ".." + c3:   c3 + "\n",
		"log -1 --stat " + c1:                 "commit " + c1 + "\n",
		"log -1 --stat " + c2:                 "commit " + c2 + "\n",
		"log -1 --stat " + c3:                 "commit " + c3 + "\n",
	})

	log := requestsLog(g, repo, []records.Request{
		{N: 1, Title: "First", Outcome: "landed", State: "landed", BaseSHA: base, CommitSHA: c2},
		{N: 2, Title: "Second", Outcome: "landed", State: "landed", BaseSHA: base, CommitSHA: c2},
		{N: 3, Title: "", Outcome: "landed", State: "landed", BaseSHA: c2, CommitSHA: c3},
	}, nil)
	two := strings.Index(log, "### Request 2: Second — landed")
	three := strings.Index(log, "### Request 3: (untitled) — landed")
	if !strings.HasPrefix(log, "### Request 1: First — landed") || two < 0 || three < two {
		t.Fatalf("headings missing or out of order:\n%s", log)
	}
	for _, sha := range []string{c1, c2} {
		if n := strings.Count(log, "commit "+sha); n != 1 {
			t.Errorf("commit %s printed %d times, want once:\n%s", sha, n, log)
		}
		if !strings.Contains(log[:two], "commit "+sha) {
			t.Errorf("commit %s not under request 1:\n%s", sha, log)
		}
		if want := "commit " + sha[:12] + " — landed with Request 1"; !strings.Contains(log[two:three], want) {
			t.Errorf("request 2 lacks %q:\n%s", want, log)
		}
	}
	if !strings.Contains(log[three:], "commit "+c3) {
		t.Errorf("request 3 lacks its own commit %s:\n%s", c3, log)
	}
}

// A request landed in another repository ends `answered`; its dispatch row's commit is still
// listed, read from the sibling that holds it.
func TestRequestsLogReadsASiblingRepositorysCommit(t *testing.T) {
	t.Parallel()
	repo, other := t.TempDir(), t.TempDir()
	const sha = "0123456789abcdef0123"
	g := gitAt(other, map[string]string{
		"cat-file -e " + sha + "^{commit}": "",
		"log -1 --stat " + sha:             "commit " + sha + "\n\n    feat(o): landed elsewhere\n",
	})
	n := 1
	log := requestsLog(g, repo, []records.Request{{N: 1, Title: "T", Outcome: "answered", State: "answered"}},
		[]records.Dispatch{{Request: &n, CommitSHA: sha}, {Request: &n, CommitSHA: sha}}, other)
	if got := strings.Count(log, "commit "+sha); got != 1 || !strings.Contains(log, "feat(o): landed elsewhere") {
		t.Errorf("sibling commit printed %d times:\n%s", got, log)
	}
}

func TestBundleCarriesFailedToolCallsSection(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{{
		Seq: 1, Role: "implementer",
		Metrics: []byte(`{"signals":{"sidechain":{"tool_error_events":{"t1":{"tool":"Bash","input":"git statu","error":"not a git command","fix":"git status"}}}}}`),
	}}}
	bundle, err := Bundle("demo", run, "", false, false, "", "", nil, nil, ExecRunner{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if !strings.Contains(bundle, "## failed tool calls per dispatch") || !strings.Contains(bundle, "fixed by `git status`") {
		t.Errorf("failed-calls section missing:\n%s", bundle)
	}
	bare, _ := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", nil, nil, ExecRunner{})
	if !strings.Contains(bare, "skipped: failed tool calls per dispatch (absent)") {
		t.Errorf("no events, yet the section is not reported absent:\n%s", bare)
	}
}
