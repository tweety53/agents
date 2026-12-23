package api

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/tweety53/agents/stats/internal/store"
)

// TestPlanTasks pins how a board row's plan reads: from the first worktree
// holding the change's tasks.md, a task done when ticked or committed, in
// progress when a running subagent works on it, a fenced example no task, and
// none for a finished change.
func TestPlanTasks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".flow", "changes", "kan-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "# Tasks\n\n- [x] 1. Ticked\n- [ ] 2. Committed\n  - [ ] a step\n```\n- [ ] 9. Quoted\n```\n- [ ] 3. Running\n- [ ] 4. Waiting\n"
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	three := "3"
	row := store.LiveStateRow{
		Name: "kan-1", State: store.StateInProgress,
		RepoRoots:      []string{t.TempDir(), root},
		CommittedTasks: []string{"2"},
		Subagents:      []store.ActiveDispatch{{Role: "implementer", TaskID: &three}},
	}
	got := planTasks(row, nil)
	want := []taskDTO{{N: 1, Title: "Ticked", State: "done"}, {N: 2, Title: "Committed", State: "done"}, {N: 3, Title: "Running", State: "in progress"}, {N: 4, Title: "Waiting", State: "pending"}}
	if len(got) != len(want) {
		t.Fatalf("planTasks = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("task %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	row.State = store.StateFinished
	if got := planTasks(row, nil); got != nil {
		t.Errorf("finished planTasks = %+v, want nil", got)
	}
}

// TestSelfReviewTasks pins the self-review plan's read: self-review-<name>'s
// tasks.md, done only when ticked.
func TestSelfReviewTasks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".flow", "changes", "self-review-kan-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte("- [x] 1. Fix A\n- [ ] 2. Fix B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	two := "2"
	row := store.LiveStateRow{
		Name: "kan-1", State: store.StateInProgress, RepoRoots: []string{root},
		CommittedTasks: []string{"2"},
		Subagents:      []store.ActiveDispatch{{Role: "implementer", TaskID: &two}},
	}
	got := selfReviewTasks(row)
	if len(got) != 2 || got[0] != (taskDTO{N: 1, Title: "Fix A", State: "done"}) || got[1] != (taskDTO{N: 2, Title: "Fix B", State: "pending"}) {
		t.Fatalf("selfReviewTasks = %+v", got)
	}
	if planTasks(row, nil) != nil {
		t.Errorf("planTasks read the self-review plan as the change's own")
	}
}

// TestSelfReviewTasksFromSubRun pins that the plan is read from the
// self-review sub-run's own worktree, which is not one of the change's.
func TestSelfReviewTasksFromSubRun(t *testing.T) {
	t.Parallel()
	sub := t.TempDir()
	dir := filepath.Join(sub, ".flow", "changes", "self-review-kan-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte("- [ ] 1. Fix A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := store.LiveStateRow{Name: "kan-1", State: store.StateInProgress, RepoRoots: []string{t.TempDir()}, SelfReviewRoots: []string{sub}}
	if got := selfReviewTasks(row); len(got) != 1 || got[0] != (taskDTO{N: 1, Title: "Fix A", State: "pending"}) {
		t.Fatalf("selfReviewTasks = %+v", got)
	}
}

// TestFinishedPlanReadOnlyWhenScoped pins that a finished change's plan --
// saved in flowd once cleanup removed the worktrees -- is read for a board
// scoped to that change and never for the whole board.
func TestFinishedPlanReadOnlyWhenScoped(t *testing.T) {
	t.Parallel()
	row := store.LiveStateRow{ProjectKey: "p", Name: "kan-1", State: store.StateFinished, RepoRoots: []string{filepath.Join(t.TempDir(), "gone-worktree")}}
	saved := savedPlans(map[string]string{"kan-1": "- [x] 1. One\n"})
	if got := planTasks(row, saved); len(got) != 1 || got[0] != (taskDTO{N: 1, Title: "One", State: "done"}) {
		t.Fatalf("scoped planTasks = %+v", got)
	}
	if planTasks(row, nil) != nil || selfReviewTasks(row) != nil {
		t.Errorf("the whole board read a finished change's plan")
	}
	dtos := toStateBoardDTOs([]store.LiveStateRow{row}, saved)
	if len(dtos[0].Tasks) != 1 || dtos[0].SelfReviewTasks != nil {
		t.Errorf("scoped board DTO = %+v", dtos[0])
	}
	if dtos := toStateBoardDTOs([]store.LiveStateRow{row}, nil); dtos[0].Tasks != nil {
		t.Errorf("whole board DTO carries a finished plan: %+v", dtos[0].Tasks)
	}
}

// savedPlans is a savedFile serving tasks.md bodies by change name.
func savedPlans(bodies map[string]string) savedFile {
	return func(_, change, path string) ([]byte, bool) {
		b, ok := bodies[change]
		return []byte(b), ok && path == "tasks.md"
	}
}

// savedFiles is an in-memory ChangeFileStore holding tasks.md for one change.
type savedFiles map[string]string

func (f savedFiles) SaveChangeFile(_ context.Context, project, change, path, body string) error {
	f[project+"/"+change+"/"+path] = body
	return nil
}

func (f savedFiles) GetChangeFile(_ context.Context, project, change, path string) (string, error) {
	body, ok := f[project+"/"+change+"/"+path]
	if !ok {
		return "", store.ErrChangeFileNotFound
	}
	return body, nil
}

// savedPlanStore is a handler over a store holding change name with tasks.md
// saved in change_files as flow change save leaves it.
func savedPlanStore(t *testing.T, name, tasks string) (*statsHandler, string) {
	t.Helper()
	const project = "proj-saved-plan"
	files := savedFiles{}
	if err := files.SaveChangeFile(context.Background(), project, name, "tasks.md", tasks); err != nil {
		t.Fatalf("save tasks.md: %v", err)
	}
	return &statsHandler{changeFiles: files, logger: slog.New(slog.DiscardHandler)}, project
}

// TestPlanTasksFinishedReadsTheSavedPlan pins that a finished change whose
// worktrees are gone reads its plan from change_files, never git history.
func TestPlanTasksFinishedReadsTheSavedPlan(t *testing.T) {
	t.Parallel()
	h, project := savedPlanStore(t, "kan-1", "- [x] 1. One\n- [ ] 2. Two\n")
	row := store.LiveStateRow{ProjectKey: project, Name: "kan-1", State: store.StateFinished, RepoRoots: []string{filepath.Join(t.TempDir(), "gone")}}
	got := planTasks(row, h.savedFile(context.Background()))
	if len(got) != 2 || got[0] != (taskDTO{N: 1, Title: "One", State: "done"}) || got[1] != (taskDTO{N: 2, Title: "Two", State: "pending"}) {
		t.Fatalf("finished planTasks = %+v", got)
	}
	row.Name = "kan-2"
	if got := planTasks(row, h.savedFile(context.Background())); got != nil {
		t.Errorf("unsaved change planTasks = %+v, want nil", got)
	}
}

// TestPlanTasksPrefersTheWorktreeOverTheSavedPlan pins the read order: a
// live tasks.md on disk wins over the saved copy.
func TestPlanTasksPrefersTheWorktreeOverTheSavedPlan(t *testing.T) {
	t.Parallel()
	h, project := savedPlanStore(t, "kan-1", "- [x] 1. Saved\n")
	root := t.TempDir()
	dir := filepath.Join(root, ".flow", "changes", "kan-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte("- [ ] 1. Live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := store.LiveStateRow{ProjectKey: project, Name: "kan-1", State: store.StateFinished, RepoRoots: []string{root}}
	if got := planTasks(row, h.savedFile(context.Background())); len(got) != 1 || got[0].Title != "Live" {
		t.Fatalf("planTasks = %+v, want the worktree's Live", got)
	}
}

// TestPlanTasksLiveChangeFallsBackToTheSavedPlan pins that a live change
// whose worktree lost its tasks.md reads the copy the plan stage saved, a
// committed task done though the saved copy is unticked.
func TestPlanTasksLiveChangeFallsBackToTheSavedPlan(t *testing.T) {
	t.Parallel()
	h, project := savedPlanStore(t, "kan-1", "- [ ] 1. One\n- [ ] 2. Two\n")
	row := store.LiveStateRow{ProjectKey: project, Name: "kan-1", State: store.StateStarted, RepoRoots: []string{t.TempDir()}, CommittedTasks: []string{"1"}}
	got := planTasks(row, h.savedFile(context.Background()))
	if len(got) != 2 || got[0].State != "done" || got[1].State != "pending" {
		t.Fatalf("planTasks = %+v, want 1 done, 2 pending", got)
	}
}
