package api

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

func strPtr(s string) *string { return &s }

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
				{Key: "recommit-1-1", Role: "fixer", StartedAt: now.Add(-30 * time.Second), EndedAt: &done, Outcome: "completed"},
				{Key: "test-fix-1", Role: "fixer", StartedAt: now},
			},
		},
	})

	if resp.Interactive {
		t.Fatalf("expected non-interactive")
	}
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
	if len(resp.Steps) != len(want) {
		t.Fatalf("got %d steps (%+v), want %d", len(resp.Steps), resp.Steps, len(want))
	}
	for i, w := range want {
		g := resp.Steps[i]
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
				{Key: "panel-1-primary", Role: "panel-reviewer", StartedAt: now.Add(-3 * time.Minute), EndedAt: &done, Outcome: "completed"},
				{Key: "panel-fix-1", Role: "fixer", StartedAt: now.Add(-2 * time.Minute), EndedAt: &done, Outcome: "completed"},
				{Key: "panel-2-primary", Role: "panel-rerun", StartedAt: now.Add(-time.Minute)},
			},
			Findings: []records.Finding{
				{Ref: "F1", Round: 1, Severity: "Critical", Status: "fixed"},
			},
		},
	})

	byID := map[string]StepDTO{}
	for _, s := range resp.Steps {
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

	if !resp.Interactive {
		t.Fatalf("expected interactive=true")
	}
	if len(resp.Steps) > maxAbstractSteps {
		t.Fatalf("got %d steps, exceeds cap %d", len(resp.Steps), maxAbstractSteps)
	}
	var hasActive, hasQueued, hasPrior bool
	for _, s := range resp.Steps {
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
		t.Fatalf("expected active, queued, and prior-dynamic summary in %+v", resp.Steps)
	}
}
