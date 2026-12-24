package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

func strPtr(s string) *string { return &s }
func intPtr(n int) *int       { return &n }

func TestDeriveSteps_PlanningAndImplementing(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)

	resp := deriveSteps(stepsInput{
		Change: store.Change{ProjectKey: "agents", Name: "kan-1-demo", State: store.StateStarted},
		StageRuns: []store.StageRun{
			{Stage: "flow.plan", StartedAt: now.Add(-2 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.implement", StartedAt: now},
		},
		Tasks: []taskDTO{
			{N: 1, Title: "First", State: "done"},
			{N: 2, Title: "Second", State: "in progress"},
			{N: 3, Title: "Third", State: "pending"},
		},
		Run: records.Run{
			Dispatches: []records.Dispatch{
				{Key: "recommit-1-1", Kind: "recommit", TaskID: "1", Round: intPtr(1), Role: "fixer", StartedAt: now.Add(-30 * time.Second), EndedAt: &done, Outcome: "completed"},
				{Key: "test-fix-1", Kind: "test-fix", Round: intPtr(1), Role: "fixer", StartedAt: now},
			},
		},
	})

	want := []struct {
		id, title, status string
		dynamic           bool
	}{
		{"plan", "Plan & plan-check", "done", false},
		{"implement", "Implement tasks (1/3)", "in_progress", false},
		{"redo", "Redo task 1", "done", true},
		{"test-fix", "Fix pre-panel checks", "in_progress", true},
		{"review", "Review panel", "pending", false},
		{"verify", "Verify & visual check", "pending", false},
		{"land", "Land", "pending", false},
		{"self-review", "Self-review", "pending", false},
		{"cleanup", "Cleanup & Jira", "pending", false},
	}
	if len(resp) != len(want) {
		t.Fatalf("got %d steps (%+v), want %d", len(resp), resp, len(want))
	}
	for i, w := range want {
		g := resp[i]
		if g.ID != w.id || g.Title != w.title || g.Status != w.status || g.Dynamic != w.dynamic {
			t.Errorf("step[%d] = %+v, want %+v", i, g, w)
		}
	}
}

func TestDeriveSteps_ReviewRoundsAndVerifySkip(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)

	resp := deriveSteps(stepsInput{
		Change: store.Change{ProjectKey: "agents", Name: "kan-2", State: store.StateStarted},
		StageRuns: []store.StageRun{
			{Stage: "flow.plan", StartedAt: now.Add(-5 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.implement", StartedAt: now.Add(-4 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.review", StartedAt: now.Add(-3 * time.Minute)},
		},
		Decisions: []records.Decision{
			{Decision: json.RawMessage(`{"visual":{"verify":"skipped"}}`)},
		},
		Run: records.Run{
			Dispatches: []records.Dispatch{
				{Key: "panel-1-primary", Kind: "panel", Round: intPtr(1), Slot: "primary", Role: "panel-reviewer", StartedAt: now.Add(-3 * time.Minute), EndedAt: &done, Outcome: "completed"},
				{Key: "panel-fix-1", Kind: "panel-fix", Round: intPtr(1), Role: "fixer", StartedAt: now.Add(-2 * time.Minute), EndedAt: &done, Outcome: "completed"},
				{Key: "panel-2-primary", Kind: "panel", Round: intPtr(2), Slot: "primary", Role: "panel-rerun", StartedAt: now.Add(-time.Minute)},
			},
			Findings: []records.Finding{
				{Ref: "F1", Round: 1, Severity: "Critical", Status: "fixed"},
			},
		},
	})

	byID := map[string]StepDTO{}
	for _, s := range resp {
		byID[s.ID] = s
	}
	if s := byID["review-1"]; s.Status != "done" || s.Title != "Review panel (round 1)" {
		t.Errorf("review-1 = %+v", s)
	}
	if s := byID["review-fix-1"]; s.Status != "done" || !s.Dynamic {
		t.Errorf("review-fix-1 = %+v", s)
	}
	if s := byID["review-2"]; s.Status != "in_progress" || !s.Dynamic || s.Title != "Re-run review panel (round 2)" {
		t.Errorf("review-2 = %+v", s)
	}
	if s := byID["verify"]; s.Title != "Verify" || s.Detail != "visual skipped" {
		t.Errorf("verify = %+v", s)
	}
}

func TestDeriveSteps_InteractiveAndCapAtTwelve(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)

	reqs := make([]records.Request, 0, 14)
	for i := 1; i <= 12; i++ {
		reqs = append(reqs, records.Request{N: i, Title: fmt.Sprintf("Req %d", i), State: "landed", Outcome: "landed", CommitSHA: "abcdef123456"})
	}
	reqs = append(reqs,
		records.Request{N: 13, Title: "Active", State: "in progress"},
		records.Request{N: 14, Title: "Queued", State: "queued"},
	)

	resp := deriveSteps(stepsInput{
		Change: store.Change{ProjectKey: "agents", Name: "kan-3", State: store.StateStarted},
		StageRuns: []store.StageRun{
			{Command: "/flow-interactive", Stage: "flow.plan", StartedAt: now.Add(-5 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
		},
		Requests: reqs,
	})

	if len(resp) > maxAbstractSteps {
		t.Fatalf("got %d steps, exceeds cap %d", len(resp), maxAbstractSteps)
	}
	var hasActive, hasQueued, hasPrior bool
	for _, s := range resp {
		switch s.ID {
		case "request-13":
			hasActive = s.Status == "in_progress"
		case "request-14":
			hasQueued = s.Status == "pending"
		case "prior-dynamic":
			hasPrior = s.Status == "done"
		}
	}
	if !hasActive || !hasQueued || !hasPrior {
		t.Fatalf("expected active, queued, and prior-dynamic summary in %+v", resp)
	}
}

func TestDeriveSteps_LatestDecisionAndPanelMinorFixAndParallelFailure(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)

	resp := deriveSteps(stepsInput{
		Change: store.Change{ProjectKey: "agents", Name: "kan-4", State: store.StateStarted},
		StageRuns: []store.StageRun{
			{Stage: "flow.plan", StartedAt: now.Add(-5 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.implement", StartedAt: now.Add(-4 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.review", StartedAt: now.Add(-3 * time.Minute)},
		},
		// ListDecisions returns newest-first: decisions[0] does NOT skip visual verify,
		// while older decisions[1] did.
		Decisions: []records.Decision{
			{Decision: json.RawMessage(`{"visual":{"verify":"required"}}`)},
			{Decision: json.RawMessage(`{"visual":{"verify":"skipped"}}`)},
		},
		Run: records.Run{
			Dispatches: []records.Dispatch{
				// An earlier attempt is ignored; a parallel failed sibling must mark panel failed.
				{Key: "panel-1-primary", Kind: "panel", Round: intPtr(1), Slot: "primary", Attempt: 1, Role: "panel-reviewer", StartedAt: now.Add(-3 * time.Minute), EndedAt: &done, Outcome: "aborted"},
				{Key: "panel-1-primary", Kind: "panel", Round: intPtr(1), Slot: "primary", Attempt: 2, Role: "panel-reviewer", StartedAt: now.Add(-3 * time.Minute), EndedAt: &done, Outcome: "failed"},
				{Key: "panel-1-test-sanity", Kind: "panel", Round: intPtr(1), Slot: "test-sanity", Role: "panel-reviewer", StartedAt: now.Add(-2 * time.Minute), EndedAt: &done, Outcome: "completed"},
				// An old row carries its task in Part.
				{Key: "recommit-7-1", Kind: "recommit", Part: "7", Role: "fixer", StartedAt: now.Add(-4 * time.Minute), EndedAt: &done, Outcome: "completed"},
				// The minor fix must bucket into review-fix-1.
				{Key: "panel-1-minor-fix", Kind: "minor-fix", Round: intPtr(1), Role: "fixer", StartedAt: now.Add(-time.Minute), EndedAt: &done, Outcome: "completed"},
			},
		},
	})

	byID := map[string]StepDTO{}
	for _, s := range resp {
		byID[s.ID] = s
	}
	if s := byID["verify"]; s.Title != "Verify & visual check" || s.Detail != "" {
		t.Errorf("verify should use newest decision[0], got %+v", s)
	}
	if s := byID["redo"]; s.Title != "Redo task 7" {
		t.Errorf("redo should name the old row's part, got %+v", s)
	}
	if s := byID["review-1"]; s.Status != "failed" {
		t.Errorf("review-1 should reflect failed sibling, got %+v", s)
	}
	if s := byID["review-fix-1"]; s.Status != "done" || !s.Dynamic {
		t.Errorf("panel-1-minor-fix should bucket into review-fix-1, got %+v", s)
	}
}

func TestDeriveSteps_WithdrawnAndFailedStageNotMasked(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)

	resp := deriveSteps(stepsInput{
		Change: store.Change{ProjectKey: "agents", Name: "kan-5", State: store.StateFinished, Withdrawn: true},
		StageRuns: []store.StageRun{
			{Stage: "flow.plan", StartedAt: now.Add(-2 * time.Minute), EndedAt: &done, Outcome: strPtr("stopped")},
		},
	})
	byID := map[string]StepDTO{}
	for _, s := range resp {
		byID[s.ID] = s
	}
	if byID["plan"].Status != "failed" {
		t.Errorf("withdrawn stopped plan = %+v, want failed", byID["plan"])
	}
	if byID["cleanup"].Status != "pending" {
		t.Errorf("withdrawn unrun cleanup = %+v, want pending", byID["cleanup"])
	}
}

func TestCapSteps_PreservesOrderAndTail(t *testing.T) {
	t.Parallel()
	in := []StepDTO{
		{ID: "plan", Title: "Plan", Status: "done"},
		{ID: "d1", Title: "D1", Status: "done", Dynamic: true},
		{ID: "d2", Title: "D2", Status: "done", Dynamic: true},
		{ID: "d3", Title: "D3", Status: "done", Dynamic: true},
		{ID: "active", Title: "Active", Status: "in_progress", Dynamic: true},
		{ID: "d4", Title: "D4", Status: "done", Dynamic: true},
		{ID: "d5", Title: "D5", Status: "done", Dynamic: true},
		{ID: "d6", Title: "D6", Status: "done", Dynamic: true},
		{ID: "verify", Title: "Verify", Status: "pending"},
		{ID: "land", Title: "Land", Status: "pending"},
		{ID: "self-review", Title: "Self-review", Status: "pending"},
		{ID: "cleanup", Title: "Cleanup", Status: "pending"},
		{ID: "extra", Title: "Extra", Status: "pending"},
	}
	got := capSteps(in, 12)
	if len(got) > 12 {
		t.Fatalf("len = %d, want <= 12", len(got))
	}
	if got[len(got)-1].ID != "extra" {
		t.Fatalf("tail truncated: last = %+v", got[len(got)-1])
	}
	// Active must stay after prior-dynamic and before d4/verify.
	activeIdx, verifyIdx := -1, -1
	for i, s := range got {
		if s.ID == "active" {
			activeIdx = i
		}
		if s.ID == "verify" {
			verifyIdx = i
		}
	}
	if activeIdx < 0 || verifyIdx < 0 || activeIdx >= verifyIdx {
		t.Fatalf("ordering broken: %+v", got)
	}
}

func TestDeriveSteps_VisualCheck(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	done := now.Add(-time.Minute)
	tasks := []taskDTO{{N: 1, Title: "A", State: "done"}, {N: 2, Title: "B", State: "done"}}
	stages := func(extra ...store.StageRun) []store.StageRun {
		return append([]store.StageRun{
			{Stage: "flow.plan", StartedAt: now.Add(-9 * time.Minute), EndedAt: &done, Outcome: strPtr("completed")},
			{Stage: "flow.implement", StartedAt: now.Add(-8 * time.Minute)},
		}, extra...)
	}
	run := func(ds ...records.Dispatch) records.Run { return records.Run{Dispatches: ds} }
	statuses := func(resp []StepDTO) map[string]StepDTO {
		m := map[string]StepDTO{}
		for _, s := range resp {
			m[s.ID] = s
		}
		return m
	}
	change := store.Change{ProjectKey: "agents", Name: "kan-6", State: store.StateStarted}

	t.Run("open verifier makes visual-check active and implement done", func(t *testing.T) {
		t.Parallel()
		resp := deriveSteps(stepsInput{Change: change, StageRuns: stages(), Tasks: tasks, Run: run(
			records.Dispatch{Key: "visual-verify-1-a", Kind: "visual-verify", Round: intPtr(1), Part: "a", Role: "visual-verifier", StartedAt: now},
			records.Dispatch{Key: "visual-verify-1-b", Kind: "visual-verify", Round: intPtr(1), Part: "b", Role: "visual-verifier", StartedAt: now, EndedAt: &done, Outcome: "completed"},
		)})
		m := statuses(resp)
		if m["implement"].Status != "done" {
			t.Errorf("implement = %+v, want done", m["implement"])
		}
		if s := m["visual-check"]; s.Status != "in_progress" || !s.Dynamic || s.Title != "Visual check" {
			t.Errorf("visual-check = %+v", s)
		}
		active := 0
		for _, s := range resp {
			if s.Status == "in_progress" {
				active++
			}
		}
		if active != 1 {
			t.Errorf("active steps = %d, want 1: %+v", active, resp)
		}
	})

	t.Run("finished verifier keeps implement open", func(t *testing.T) {
		t.Parallel()
		resp := deriveSteps(stepsInput{Change: change, StageRuns: stages(), Tasks: tasks, Run: run(
			records.Dispatch{Key: "visual-verify-1", Kind: "visual-verify", Round: intPtr(1), Role: "visual-verifier", StartedAt: now.Add(-time.Minute), EndedAt: &done, Outcome: "completed"},
		)})
		m := statuses(resp)
		if m["implement"].Status != "in_progress" || m["visual-check"].Status != "done" {
			t.Errorf("implement=%+v visual-check=%+v", m["implement"], m["visual-check"])
		}
	})

	t.Run("no visual dispatches no step", func(t *testing.T) {
		t.Parallel()
		resp := deriveSteps(stepsInput{Change: change, StageRuns: stages(), Tasks: tasks})
		if _, ok := statuses(resp)["visual-check"]; ok {
			t.Errorf("unexpected visual-check in %+v", resp)
		}
	})

	t.Run("dispatches after verify started are not counted", func(t *testing.T) {
		t.Parallel()
		resp := deriveSteps(stepsInput{Change: change, StageRuns: stages(
			store.StageRun{Stage: "flow.verify", StartedAt: now.Add(-time.Minute)},
		), Tasks: tasks, Run: run(
			records.Dispatch{Key: "visual-verify-2", Kind: "visual-verify", Round: intPtr(2), Role: "visual-verifier", StartedAt: now},
		)})
		if _, ok := statuses(resp)["visual-check"]; ok {
			t.Errorf("post-verify visual dispatch double counted: %+v", resp)
		}
	})
}

func TestDeriveSteps_LatestAttemptDecides(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	at := func(m int) *time.Time { x := now.Add(time.Duration(m) * time.Minute); return &x }
	kinds := []struct {
		step string
		row  records.Dispatch
	}{
		{"redo", records.Dispatch{Key: "recommit-1-1", Kind: "recommit", TaskID: "1", Round: intPtr(1), Role: "fixer"}},
		{"test-fix", records.Dispatch{Key: "test-fix-1", Kind: "test-fix", Round: intPtr(1), Role: "fixer"}},
		{"visual-check", records.Dispatch{Key: "visual-verify-1", Kind: "visual-verify", Round: intPtr(1), Role: "visual-verifier"}},
		{"review-1", records.Dispatch{Key: "panel-0-primary", Kind: "panel", Round: intPtr(0), Slot: "primary", Role: "panel-reviewer"}},
		{"review-fix-1", records.Dispatch{Key: "panel-fix-0", Kind: "panel-fix", Round: intPtr(0), Role: "fixer"}},
		{"fix-1", records.Dispatch{Key: "fix-1", Kind: "fix", Round: intPtr(1), Role: "fixer"}},
		{"fix-1", records.Dispatch{Key: "fix-review-1", Kind: "fix-review", Round: intPtr(1), Role: "panel-reviewer"}},
	}
	for _, k := range kinds {
		for _, tc := range []struct {
			name, token string
			attempt     int
			end         *time.Time
			outcome     string
			want        string
		}{
			{"second attempt open", "a", 2, nil, "", "in_progress"},
			{"second attempt completed", "a", 2, at(3), "completed", "done"},
			{"later session open", "b", 1, nil, "", "in_progress"},
			{"later session completed", "b", 1, at(3), "completed", "done"},
		} {
			t.Run(k.step+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				first, second := k.row, k.row
				first.SessionToken, first.Attempt, first.StartedAt, first.EndedAt, first.Outcome = "a", 1, *at(0), at(1), "aborted"
				second.SessionToken, second.Attempt, second.StartedAt, second.EndedAt, second.Outcome = tc.token, tc.attempt, *at(1), tc.end, tc.outcome
				for _, ds := range [][]records.Dispatch{{first, second}, {second, first}} {
					steps := deriveSteps(stepsInput{
						Change: store.Change{State: store.StateStarted},
						Run:    records.Run{Dispatches: ds},
					})
					i := slices.IndexFunc(steps, func(s StepDTO) bool { return s.ID == k.step })
					if i < 0 || steps[i].Status != tc.want {
						t.Errorf("steps = %+v, want %s %s", steps, k.step, tc.want)
					}
				}
			})
		}
	}
}
