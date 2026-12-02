package store

import (
	"context"
	"fmt"
)

// QuotaReading is the weekly-quota % the operator read off the Claude usage
// page for one local day (YYYY-MM-DD).
type QuotaReading struct {
	Day string  `json:"day"`
	Pct float64 `json:"pct"`
}

// QuotaReadings reads the readings of the inclusive window [from, to], both
// YYYY-MM-DD, in day order.
func (s *Store) QuotaReadings(ctx context.Context, from, to string) ([]QuotaReading, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT to_char(day, 'YYYY-MM-DD'), pct
		FROM quota_readings
		WHERE day BETWEEN $1::date AND $2::date
		ORDER BY day
	`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: quota readings %s..%s: %w", from, to, err)
	}
	defer rows.Close()
	out := []QuotaReading{}
	for rows.Next() {
		var r QuotaReading
		if err := rows.Scan(&r.Day, &r.Pct); err != nil {
			return nil, fmt.Errorf("store: quota readings: scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: quota readings %s..%s: %w", from, to, err)
	}
	return out, nil
}

// PutQuotaReading sets day's reading, replacing one already recorded.
func (s *Store) PutQuotaReading(ctx context.Context, day string, pct float64) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO quota_readings (day, pct) VALUES ($1::date, $2)
		ON CONFLICT (day) DO UPDATE SET pct = EXCLUDED.pct, updated_at = now()
	`, day, pct); err != nil {
		return fmt.Errorf("store: put quota reading %s: %w", day, err)
	}
	return nil
}

// DeleteQuotaReading clears day's reading; clearing an absent one is no error.
func (s *Store) DeleteQuotaReading(ctx context.Context, day string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM quota_readings WHERE day = $1::date`, day); err != nil {
		return fmt.Errorf("store: delete quota reading %s: %w", day, err)
	}
	return nil
}
