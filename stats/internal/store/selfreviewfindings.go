package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/tweety53/agents/stats/internal/records"
)

// ErrSelfReviewFindingInvalid reports a RecordSelfReviewFinding whose
// disposition is outside fixed/filed/declined/noted/suggested, whose ref does not fit its
// disposition, whose change, angle or note is empty, whose blast radius
// is negative, or an enriched finding missing a field. The handler maps it
// to 400: a caller's mistake, never a store failure.
var ErrSelfReviewFindingInvalid = errors.New("store: invalid self-review finding")

// validateSelfReviewFinding is the boundary for the rules the table's CHECK
// cannot state: which ref shape each disposition carries.
func validateSelfReviewFinding(f records.SelfReviewFinding) error {
	if f.Change == "" || f.Angle == "" || f.Note == "" {
		return fmt.Errorf("%w: change, angle and note are required", ErrSelfReviewFindingInvalid)
	}
	switch f.Severity {
	case "", "critical", "important", "minor":
	default:
		return fmt.Errorf("%w: severity must be critical, important or minor, got %q", ErrSelfReviewFindingInvalid, f.Severity)
	}
	if f.BlastRadius != nil && *f.BlastRadius < 0 {
		return fmt.Errorf("%w: blast radius must be 0 or more, got %d", ErrSelfReviewFindingInvalid, *f.BlastRadius)
	}
	if f.Kind != "" {
		if err := validateEnriched(f); err != nil {
			return err
		}
	}
	switch f.Disposition {
	case "fixed":
		if !records.SelfReviewSha.MatchString(f.Ref) {
			return fmt.Errorf("%w: fixed needs a 7-40 character lowercase hex sha as ref, got %q", ErrSelfReviewFindingInvalid, f.Ref)
		}
	case "filed":
		if !records.IssueKey.MatchString(f.Ref) {
			return fmt.Errorf("%w: filed needs an issue key as ref, got %q", ErrSelfReviewFindingInvalid, f.Ref)
		}
	case "suggested":
		if f.Severity == "minor" {
			return fmt.Errorf("%w: a minor finding is never suggested, only critical or important ones", ErrSelfReviewFindingInvalid)
		}
		if f.Ref != "" || f.Kind == "" && strings.TrimSpace(f.Detail) == "" {
			return fmt.Errorf("%w: suggested carries no ref and needs a detail, got ref %q", ErrSelfReviewFindingInvalid, f.Ref)
		}
	case "declined", "noted":
		if f.Ref != "" {
			return fmt.Errorf("%w: %s carries no ref, got %q", ErrSelfReviewFindingInvalid, f.Disposition, f.Ref)
		}
	default:
		return fmt.Errorf("%w: disposition must be fixed, filed, declined, noted or suggested, got %q", ErrSelfReviewFindingInvalid, f.Disposition)
	}
	return nil
}

// validateEnriched holds an enriched finding to the decision-ready shape: a suggestion of
// critical or important severity, titled in at most 80 characters, with every field filled.
func validateEnriched(f records.SelfReviewFinding) error {
	switch {
	case f.Kind != "fix" && f.Kind != "cut" && f.Kind != "simplify":
		return fmt.Errorf("%w: kind must be fix, cut or simplify, got %q", ErrSelfReviewFindingInvalid, f.Kind)
	case f.Disposition != "suggested" || f.Severity != "critical" && f.Severity != "important":
		return fmt.Errorf("%w: an enriched finding is a critical or important suggestion, got %s %q", ErrSelfReviewFindingInvalid, f.Disposition, f.Severity)
	case utf8.RuneCountInString(f.Note) > 80:
		return fmt.Errorf("%w: the title is at most 80 characters", ErrSelfReviewFindingInvalid)
	case strings.TrimSpace(f.Impact) == "" || strings.TrimSpace(f.Evidence) == "" || strings.TrimSpace(f.RootCause) == "" ||
		strings.TrimSpace(f.Proposal) == "" || len(f.Files) == 0 || slices.Contains(f.Files, ""):
		return fmt.Errorf("%w: an enriched finding needs impact, evidence, root cause, proposal and files", ErrSelfReviewFindingInvalid)
	}
	return nil
}

// srfEnrichedCols reads an enriched finding's fields from the row aliased f, and its recurrence:
// the project's earlier findings naming one of its files.
const srfEnrichedCols = `COALESCE(f.kind, ''), COALESCE(f.impact, ''), COALESCE(f.evidence, ''), COALESCE(f.root_cause, ''), COALESCE(f.proposal, ''), COALESCE(f.files, '{}'),
	(SELECT count(*) FROM self_review_findings p WHERE p.project_key = f.project_key AND p.id < f.id AND p.files && f.files)`

// srfEnrichedDest is where srfEnrichedCols scan to.
func srfEnrichedDest(f *records.SelfReviewFinding) []any {
	return []any{&f.Kind, &f.Impact, &f.Evidence, &f.RootCause, &f.Proposal, &f.Files, &f.Recurrence}
}

// RecordSelfReviewFinding validates and records one self-review finding,
// once: a repeat of a recorded finding -- same project, change, angle and
// disposition, and the same ref and the same note --
// writes no second row and returns the recorded one, its missing blast
// radius filled from the repeat.
func (s *Store) RecordSelfReviewFinding(ctx context.Context, projectKey string, in records.SelfReviewFinding) (records.SelfReviewFinding, error) {
	in.Severity = strings.ToLower(in.Severity)
	if err := validateSelfReviewFinding(in); err != nil {
		return records.SelfReviewFinding{}, err
	}
	out := in
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO self_review_findings (project_key, change, angle, note, disposition, ref, blast_radius, severity, detail, review_status,
		                                  kind, impact, evidence, root_cause, proposal, files)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, CASE WHEN $5 = 'suggested' THEN 'to-review' END,
		        $10, $11, $12, $13, $14, $15)
		ON CONFLICT (project_key, change, angle, disposition, (COALESCE(ref, '')), (md5(note)))
		DO UPDATE SET blast_radius = COALESCE(self_review_findings.blast_radius, EXCLUDED.blast_radius),
		              severity = COALESCE(self_review_findings.severity, EXCLUDED.severity),
		              detail = COALESCE(self_review_findings.detail, EXCLUDED.detail)
		RETURNING id, note, blast_radius, COALESCE(severity, ''), COALESCE(detail, ''), COALESCE(review_status, ''), recorded_at
	`, projectKey, in.Change, in.Angle, in.Note, in.Disposition, nullIfEmpty(in.Ref), in.BlastRadius, nullIfEmpty(in.Severity), nullIfEmpty(in.Detail),
		nullIfEmpty(in.Kind), nullIfEmpty(in.Impact), nullIfEmpty(in.Evidence), nullIfEmpty(in.RootCause), nullIfEmpty(in.Proposal), in.Files,
	).Scan(&out.ID, &out.Note, &out.BlastRadius, &out.Severity, &out.Detail, &out.ReviewStatus, &out.RecordedAt); err != nil {
		return records.SelfReviewFinding{}, fmt.Errorf("store: record self-review finding for %s/%s: %w", projectKey, in.Change, err)
	}
	return out, nil
}

// ListSelfReviewFindings reads one change's self-review findings in the
// order they were recorded.
func (s *Store) ListSelfReviewFindings(ctx context.Context, projectKey, change string) ([]records.SelfReviewFinding, error) {
	return s.querySelfReviewFindings(ctx, "list self-review findings for "+projectKey+"/"+change,
		`f.project_key = $1 AND f.change = $2 ORDER BY f.id`, projectKey, change)
}

// DeclinedSelfReviewFindings reads the project's declined suggestions of other changes than change
// that name one of files, newest first, at most 20: the rows a finding about to be filed is checked
// against, so one the operator declined is not suggested again.
func (s *Store) DeclinedSelfReviewFindings(ctx context.Context, projectKey, change string, files []string) ([]records.SelfReviewFinding, error) {
	return s.querySelfReviewFindings(ctx, "declined self-review findings for "+projectKey,
		`f.project_key = $1 AND f.change <> $2 AND f.review_status = 'declined' AND f.files && $3 ORDER BY f.id DESC LIMIT 20`, projectKey, change, files)
}

// querySelfReviewFindings reads the findings matching where (its tail: a condition and the order).
func (s *Store) querySelfReviewFindings(ctx context.Context, what, where string, args ...any) ([]records.SelfReviewFinding, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT f.id, f.change, f.angle, f.note, f.disposition, COALESCE(f.ref, ''), f.blast_radius, COALESCE(f.severity, ''), COALESCE(f.detail, ''), COALESCE(f.review_status, ''), f.recorded_at, `+srfEnrichedCols+`
		FROM self_review_findings f
		WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()

	out := []records.SelfReviewFinding{}
	for rows.Next() {
		var f records.SelfReviewFinding
		if err := rows.Scan(append([]any{&f.ID, &f.Change, &f.Angle, &f.Note, &f.Disposition, &f.Ref, &f.BlastRadius, &f.Severity, &f.Detail, &f.ReviewStatus, &f.RecordedAt}, srfEnrichedDest(&f)...)...); err != nil {
			return nil, fmt.Errorf("store: %s: scan: %w", what, err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return out, nil
}

// SelfReviewFindingRow is one row of the self-review stats view: a finding
// with the project it was recorded under.
type SelfReviewFindingRow struct {
	ProjectKey string
	// Reason is the operator's note on an approve or decline; read by the page query only.
	Reason string
	// Theme and Effort are the generated columns read from the note's theme prefix and the detail's Effort line; empty when absent.
	Theme, Effort string
	records.SelfReviewFinding
}

// SelfReviewFindingsInPeriod lists every self-review finding recorded within
// period, optionally restricted to one project, newest first.
func (s *Store) SelfReviewFindingsInPeriod(ctx context.Context, period Period, project *string) ([]SelfReviewFindingRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT f.project_key, f.id, f.change, f.angle, f.note, f.disposition, COALESCE(f.ref, ''), f.blast_radius, COALESCE(f.severity, ''), COALESCE(f.detail, ''), COALESCE(f.review_status, ''), f.recorded_at, `+srfEnrichedCols+`
		FROM self_review_findings f
		WHERE f.recorded_at >= $1 AND f.recorded_at < $2
		  AND ($3::text IS NULL OR f.project_key = $3)
		ORDER BY f.recorded_at DESC, f.id DESC
	`, period.From, period.To, project)
	if err != nil {
		return nil, fmt.Errorf("store: self-review findings in period: %w", err)
	}
	defer rows.Close()

	out := []SelfReviewFindingRow{}
	for rows.Next() {
		var r SelfReviewFindingRow
		if err := rows.Scan(append([]any{&r.ProjectKey, &r.ID, &r.Change, &r.Angle, &r.Note, &r.Disposition, &r.Ref, &r.BlastRadius, &r.Severity, &r.Detail, &r.ReviewStatus, &r.RecordedAt}, srfEnrichedDest(&r.SelfReviewFinding)...)...); err != nil {
			return nil, fmt.Errorf("store: self-review findings in period: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: self-review findings in period: %w", err)
	}
	return out, nil
}

// ErrSelfReviewFindingNotSuggested reports a review of a row that does not exist or is not a
// suggestion; the handler maps it to 404.
var ErrSelfReviewFindingNotSuggested = errors.New("store: no such suggested self-review finding")

// ReviewSelfReviewFinding sets a suggested finding's review status: to-review, approved or
// declined, with the operator's optional reason (empty clears it). Nothing else about the row changes.
// Ids are global, so the caller's project does not scope it -- as in GetSelfReviewFinding: a run in
// one repository marks a finding another repository's change recorded.
func (s *Store) ReviewSelfReviewFinding(ctx context.Context, _ string, id int64, status, reason string) error {
	switch status {
	case "to-review", "approved", "declined":
	default:
		return fmt.Errorf("%w: review status must be to-review, approved or declined, got %q", ErrSelfReviewFindingInvalid, status)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE self_review_findings SET review_status = $2, review_reason = NULLIF($3, '')
		WHERE id = $1 AND disposition = 'suggested'
	`, id, status, reason)
	if err != nil {
		return fmt.Errorf("store: review self-review finding %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %d", ErrSelfReviewFindingNotSuggested, id)
	}
	return nil
}

// SelfReviewPage is one page of the self-review dashboard: the rows of the chosen list, how many
// rows that list holds in all, and the suggestion counts by review status (for the status chips).
type SelfReviewPage struct {
	Rows                         []SelfReviewFindingRow
	Total                        int
	ToReview, Approved, Declined int
}

// SelfReviewFindingsPage reads one page of the findings recorded within period, newest first,
// optionally restricted to one project. show is "fixed" (the fixed findings) or "to-review" (the
// suggestions with the given review status). Only limit rows are read.
func (s *Store) SelfReviewFindingsPage(ctx context.Context, period Period, project *string, show, status string, limit, offset int) (SelfReviewPage, error) {
	var out SelfReviewPage
	disposition, reviewStatus := "fixed", ""
	switch show {
	case "fixed":
	case "to-review":
		disposition, reviewStatus = "suggested", status
		if status != "to-review" && status != "approved" && status != "declined" {
			return out, fmt.Errorf("%w: status must be to-review, approved or declined, got %q", ErrSelfReviewFindingInvalid, status)
		}
	default:
		return out, fmt.Errorf("%w: show must be fixed or to-review, got %q", ErrSelfReviewFindingInvalid, show)
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE disposition = $4 AND ($5 = '' OR review_status = $5)),
		  count(*) FILTER (WHERE review_status = 'to-review'),
		  count(*) FILTER (WHERE review_status = 'approved'),
		  count(*) FILTER (WHERE review_status = 'declined')
		FROM self_review_findings
		WHERE recorded_at >= $1 AND recorded_at < $2 AND ($3::text IS NULL OR project_key = $3)
	`, period.From, period.To, project, disposition, reviewStatus).Scan(&out.Total, &out.ToReview, &out.Approved, &out.Declined); err != nil {
		return out, fmt.Errorf("store: count self-review findings: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT project_key, id, change, angle, note, disposition, COALESCE(ref, ''), blast_radius, COALESCE(severity, ''), COALESCE(detail, ''), COALESCE(review_status, ''), recorded_at, COALESCE(review_reason, ''), COALESCE(theme, ''), COALESCE(effort, ''), `+srfEnrichedCols+`
		FROM self_review_findings f
		WHERE recorded_at >= $1 AND recorded_at < $2 AND ($3::text IS NULL OR project_key = $3)
		  AND disposition = $4 AND ($5 = '' OR review_status = $5)
		ORDER BY recorded_at DESC, id DESC
		LIMIT $6 OFFSET $7
	`, period.From, period.To, project, disposition, reviewStatus, limit, offset)
	if err != nil {
		return out, fmt.Errorf("store: self-review findings page: %w", err)
	}
	defer rows.Close()
	out.Rows = []SelfReviewFindingRow{}
	for rows.Next() {
		var r SelfReviewFindingRow
		if err := rows.Scan(append([]any{&r.ProjectKey, &r.ID, &r.Change, &r.Angle, &r.Note, &r.Disposition, &r.Ref, &r.BlastRadius, &r.Severity, &r.Detail, &r.ReviewStatus, &r.RecordedAt, &r.Reason, &r.Theme, &r.Effort}, srfEnrichedDest(&r.SelfReviewFinding)...)...); err != nil {
			return out, fmt.Errorf("store: self-review findings page: scan: %w", err)
		}
		out.Rows = append(out.Rows, r)
	}
	return out, rows.Err()
}

// ErrSelfReviewFindingNotFound reports a read of a finding id the project has no row for.
var ErrSelfReviewFindingNotFound = errors.New("store: no such self-review finding")

// GetSelfReviewFinding reads one finding by its id. The id is global to the table, so the
// project the caller resolved from its directory does not narrow the read: a finding filed under
// another project (the dashboard's "Copy for agent" is run from any repository) is found all the same.
func (s *Store) GetSelfReviewFinding(ctx context.Context, _ string, id int64) (records.SelfReviewFinding, error) {
	var f records.SelfReviewFinding
	err := s.pool.QueryRow(ctx, `
		SELECT id, change, angle, note, disposition, COALESCE(ref, ''), blast_radius, COALESCE(severity, ''), COALESCE(detail, ''), COALESCE(review_status, ''), recorded_at, `+srfEnrichedCols+`
		FROM self_review_findings f
		WHERE id = $1
	`, id).Scan(append([]any{&f.ID, &f.Change, &f.Angle, &f.Note, &f.Disposition, &f.Ref, &f.BlastRadius, &f.Severity, &f.Detail, &f.ReviewStatus, &f.RecordedAt}, srfEnrichedDest(&f)...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return records.SelfReviewFinding{}, fmt.Errorf("%w: %d", ErrSelfReviewFindingNotFound, id)
	}
	if err != nil {
		return records.SelfReviewFinding{}, fmt.Errorf("store: read self-review finding %d: %w", id, err)
	}
	return f, nil
}

// Similar modes, reported to the API's X-Similar-Mode header.
const (
	SimilarModeHybrid   = "hybrid"
	SimilarModeBM25     = "bm25"
	SimilarModeFallback = "bm25-fallback"
)

// SimilarSelfReviewFindings is SimilarSelfReviewFindingsMode without the mode.
func (s *Store) SimilarSelfReviewFindings(ctx context.Context, projectKey, query string, n int) ([]records.SimilarSelfReviewFinding, error) {
	out, _, _, err := s.SimilarSelfReviewFindingsMode(ctx, projectKey, query, n)
	return out, err
}

// SimilarSelfReviewFindingsMode returns the project's n findings most similar to query by BM25 over
// each finding's note (without its theme prefix) and the first 600 characters of its detail; when
// hybrid is configured the BM25 list is fused with the embedding-nearest list by reciprocal rank
// fusion. The mode says which ran; on bm25-fallback, hybridErr is why the embedding half failed.
func (s *Store) SimilarSelfReviewFindingsMode(ctx context.Context, projectKey, query string, n int) (out []records.SimilarSelfReviewFinding, mode string, hybridErr error, err error) {
	if len(bm25Tokens(query)) == 0 || n < 1 || n > 50 {
		return nil, "", nil, fmt.Errorf("%w: similar needs a non-empty query and n between 1 and 50", ErrSelfReviewFindingInvalid)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, change, angle, note, disposition, COALESCE(ref, ''), blast_radius, COALESCE(severity, ''), COALESCE(detail, ''), COALESCE(review_status, ''), recorded_at, COALESCE(theme, '')
		FROM self_review_findings
		WHERE project_key = $1
		ORDER BY id
	`, projectKey)
	if err != nil {
		return nil, "", nil, fmt.Errorf("store: similar self-review findings for %s: %w", projectKey, err)
	}
	defer rows.Close()
	var all []records.SimilarSelfReviewFinding
	var docs []string
	for rows.Next() {
		var f records.SimilarSelfReviewFinding
		if err := rows.Scan(&f.ID, &f.Change, &f.Angle, &f.Note, &f.Disposition, &f.Ref, &f.BlastRadius, &f.Severity, &f.Detail, &f.ReviewStatus, &f.RecordedAt, &f.Theme); err != nil {
			return nil, "", nil, fmt.Errorf("store: similar self-review findings for %s: scan: %w", projectKey, err)
		}
		note := f.Note
		if strings.HasPrefix(note, "[theme: ") {
			if _, rest, ok := strings.Cut(note, "] "); ok {
				note = rest
			}
		}
		detail := []rune(f.Detail)
		if len(detail) > 600 {
			detail = detail[:600]
		}
		docs = append(docs, note+" "+string(detail))
		all = append(all, f)
	}
	if err := rows.Err(); err != nil {
		return nil, "", nil, fmt.Errorf("store: similar self-review findings for %s: %w", projectKey, err)
	}
	out = []records.SimilarSelfReviewFinding{}
	if s.hybridConfigured() && len(all) > 0 {
		ids := make([]int64, len(all))
		for i, f := range all {
			ids[i] = f.ID
		}
		vec, verr := s.vectorRank(ctx, projectKey, ids, docs, query)
		if verr == nil {
			var bm []int
			for _, h := range bm25Rank(query, docs, 50) {
				bm = append(bm, h.Index)
			}
			for _, h := range rrfFuse(bm, vec) {
				if len(out) == n {
					break
				}
				f := all[h.Key]
				f.Score = h.Score
				out = append(out, f)
			}
			return out, SimilarModeHybrid, nil, nil
		}
		mode, hybridErr = SimilarModeFallback, verr
	} else {
		mode = SimilarModeBM25
	}
	for _, h := range bm25Rank(query, docs, n) {
		f := all[h.Index]
		f.Score = h.Score
		out = append(out, f)
	}
	return out, mode, hybridErr, nil
}
