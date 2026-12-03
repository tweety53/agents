package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// ErrConfidenceEstimateInvalid reports a RecordConfidenceEstimate the rules
// of validateConfidenceEstimate refuse. The handler maps it to 400: a
// caller's mistake, never a store failure.
var ErrConfidenceEstimateInvalid = errors.New("store: invalid confidence estimate")

var confidenceTag = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// validateConfidenceEstimate is the boundary: a score of 1-100; below 100 non-blank gaps and kebab-case tags,
// both or neither (neither when a gap judge dropped every gap), at 100 neither (it
// has nothing to close); a plan row with a disposition and no task. Implementers
// file no estimate: an implement row is refused (older ones stay readable).
func validateConfidenceEstimate(e records.ConfidenceEstimate) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrConfidenceEstimateInvalid}, a...)...)
	}
	if e.Change == "" {
		return bad("change is required")
	}
	if e.Score < 1 || e.Score > 100 {
		return bad("score must be 1-100, got %d", e.Score)
	}
	if e.Score == 100 && (len(e.Gaps) > 0 || len(e.Tags) > 0) {
		return bad("a 100%% estimate carries no gap and no tag")
	}
	if (len(e.Gaps) == 0) != (len(e.Tags) == 0) {
		return bad("gaps and tags come together: %d gaps, %d tags", len(e.Gaps), len(e.Tags))
	}
	for _, g := range e.Gaps {
		if strings.TrimSpace(g) == "" {
			return bad("a gap is blank")
		}
	}
	for _, t := range e.Tags {
		if !confidenceTag.MatchString(t) {
			return bad("tag %q is not lowercase kebab-case", t)
		}
	}
	if e.Stage != "plan" {
		return bad("stage must be plan, got %q", e.Stage)
	}
	if e.Task != "" || (e.Disposition != "raised" && e.Disposition != "later") {
		return bad("a plan estimate carries no task and a disposition of raised or later, got task %q, disposition %q", e.Task, e.Disposition)
	}
	return nil
}

// RecordConfidenceEstimate validates and records one confidence estimate. Its
// review status is always to-review: whatever the caller sent is not read.
func (s *Store) RecordConfidenceEstimate(ctx context.Context, projectKey string, in records.ConfidenceEstimate) (records.ConfidenceEstimate, error) {
	if err := validateConfidenceEstimate(in); err != nil {
		return records.ConfidenceEstimate{}, err
	}
	out := in
	if out.Gaps == nil {
		out.Gaps = []string{}
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	in = out
	out.Project, out.Reason = projectKey, ""
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO confidence_estimates (project_key, change, stage, task, score, gaps, tags, disposition)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, recorded_at, review_status
	`, projectKey, in.Change, in.Stage, nullIfEmpty(in.Task), in.Score, in.Gaps, in.Tags, nullIfEmpty(in.Disposition),
	).Scan(&out.ID, &out.RecordedAt, &out.ReviewStatus); err != nil {
		return records.ConfidenceEstimate{}, fmt.Errorf("store: record confidence estimate for %s/%s: %w", projectKey, in.Change, err)
	}
	return out, nil
}

// ConfidenceTags lists every tag in use across all projects, alphabetically (a popularity order makes the
// top tag the one an agent takes without reading) -- the vocabulary a filing step reuses before it adds a tag.
func (s *Store) ConfidenceTags(ctx context.Context) ([]records.ConfidenceTag, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t, count(*) FROM confidence_estimates, unnest(tags) AS t
		GROUP BY t ORDER BY t
	`)
	if err != nil {
		return nil, fmt.Errorf("store: confidence tags: %w", err)
	}
	defer rows.Close()
	out := []records.ConfidenceTag{}
	for rows.Next() {
		var t records.ConfidenceTag
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, fmt.Errorf("store: confidence tags: scan: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ErrConfidenceEstimateNotFound reports a review of an estimate id the
// project has no row for; the handler maps it to 404.
var ErrConfidenceEstimateNotFound = errors.New("store: no such confidence estimate")

func validConfidenceReviewStatus(status string) error {
	switch status {
	case "to-review", "approved", "declined":
		return nil
	}
	return fmt.Errorf("%w: review status must be to-review, approved or declined, got %q", ErrConfidenceEstimateInvalid, status)
}

// ReviewConfidenceEstimate sets an estimate's review status: to-review,
// approved or declined, with the operator's optional reason (empty clears
// it). Nothing else about the row changes.
func (s *Store) ReviewConfidenceEstimate(ctx context.Context, projectKey string, id int64, status, reason string) error {
	if err := validConfidenceReviewStatus(status); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE confidence_estimates SET review_status = $3, review_reason = NULLIF($4, '')
		WHERE project_key = $1 AND id = $2
	`, projectKey, id, status, reason)
	if err != nil {
		return fmt.Errorf("store: review confidence estimate %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrConfidenceEstimateNotFound, id)
	}
	return nil
}

// The Confidence page's bounds: the decision queue's and the decided list's
// row caps, the trend's weeks, and the score a "low" plan sits below.
const (
	ConfidenceQueueMax   = 100
	ConfidenceDecidedMax = 50
	ConfidenceWeeks      = 12
	ConfidenceLow        = 70
)

// planOnly keeps the Confidence page to planning estimates: an implement
// row, only ever an older one, reaches no count, list or week.
const planOnly = `stage = 'plan'`

// ConfidenceWeek is one week of the Confidence page's trend, Monday-start in
// UTC: how many plans were scored that week and their average score, nil
// when none was.
type ConfidenceWeek struct {
	Week    time.Time
	Plans   int
	Average *int
}

// ConfidenceSummary is the Confidence page, planning estimates only: every
// plan scored (100% ones too) and their average score, nil when none is;
// ToReview, the plans with a gap still to review; Low, the plans scored
// below ConfidenceLow; Decided, the plans approved or declined. Weeks is the
// last ConfidenceWeeks weeks, oldest first, every week present. Queue is
// the to-review plans, lowest score first, at most ConfidenceQueueMax;
// DecidedRows the decided plans, newest first, at most ConfidenceDecidedMax.
type ConfidenceSummary struct {
	Scored, ToReview, Low, Decided int
	Average                        *int
	Weeks                          []ConfidenceWeek
	Queue, DecidedRows             []records.ConfidenceEstimate
}

// toReview is which plan estimates wait for a decision: those with a gap
// left. A 100% estimate, or one whose every gap the gap judge dropped, has
// nothing to decide.
const toReview = `review_status = 'to-review' AND cardinality(gaps) > 0`

// ConfidenceSummary reads the Confidence page across all projects.
func (s *Store) ConfidenceSummary(ctx context.Context) (ConfidenceSummary, error) {
	var out ConfidenceSummary
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*), round(avg(score))::int,
		  count(*) FILTER (WHERE `+toReview+`),
		  count(*) FILTER (WHERE score < $1),
		  count(*) FILTER (WHERE review_status <> 'to-review')
		FROM confidence_estimates WHERE `+planOnly+`
	`, ConfidenceLow).Scan(&out.Scored, &out.Average, &out.ToReview, &out.Low, &out.Decided); err != nil {
		return out, fmt.Errorf("store: confidence summary: %w", err)
	}

	weeks, err := s.pool.Query(ctx, `
		WITH w AS (
		  SELECT generate_series(date_trunc('week', now() AT TIME ZONE 'UTC') - ($1::int - 1) * interval '1 week',
		                         date_trunc('week', now() AT TIME ZONE 'UTC'), interval '1 week') AS week
		)
		SELECT w.week, count(e.id), round(avg(e.score))::int
		FROM w LEFT JOIN confidence_estimates e
		  ON `+planOnly+` AND date_trunc('week', e.recorded_at AT TIME ZONE 'UTC') = w.week
		GROUP BY w.week ORDER BY w.week
	`, ConfidenceWeeks)
	if err != nil {
		return out, fmt.Errorf("store: confidence weeks: %w", err)
	}
	defer weeks.Close()
	for weeks.Next() {
		var w ConfidenceWeek
		if err := weeks.Scan(&w.Week, &w.Plans, &w.Average); err != nil {
			return out, fmt.Errorf("store: confidence weeks: scan: %w", err)
		}
		out.Weeks = append(out.Weeks, w)
	}
	if err := weeks.Err(); err != nil {
		return out, fmt.Errorf("store: confidence weeks: %w", err)
	}

	if out.Queue, err = s.confidenceRows(ctx, toReview+` ORDER BY score, recorded_at DESC, id DESC`, ConfidenceQueueMax); err != nil {
		return out, err
	}
	out.DecidedRows, err = s.confidenceRows(ctx, `review_status <> 'to-review' ORDER BY recorded_at DESC, id DESC`, ConfidenceDecidedMax)
	return out, err
}

// confidenceRows reads at most limit plan estimates matching where, which
// carries its own ORDER BY.
func (s *Store) confidenceRows(ctx context.Context, where string, limit int) ([]records.ConfidenceEstimate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_key, change, stage, COALESCE(task, ''), score, gaps, tags, COALESCE(disposition, ''), recorded_at, review_status, COALESCE(review_reason, '')
		FROM confidence_estimates
		WHERE `+planOnly+` AND `+where+`
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: confidence rows: %w", err)
	}
	defer rows.Close()
	out := []records.ConfidenceEstimate{}
	for rows.Next() {
		var e records.ConfidenceEstimate
		if err := rows.Scan(&e.ID, &e.Project, &e.Change, &e.Stage, &e.Task, &e.Score, &e.Gaps, &e.Tags, &e.Disposition, &e.RecordedAt, &e.ReviewStatus, &e.Reason); err != nil {
			return nil, fmt.Errorf("store: confidence rows: scan: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
