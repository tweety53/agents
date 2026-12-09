package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// QuotaSnapshot is one weekly-quota % snapshot and the instant flowd took it.
type QuotaSnapshot struct {
	TakenAt time.Time `json:"takenAt"`
	Pct     float64   `json:"pct"`
}

// LatestQuotaSnapshot reads GET /api/v1/quota-snapshots/latest; ok is false
// when flowd holds none.
func (c *Client) LatestQuotaSnapshot(ctx context.Context) (s QuotaSnapshot, ok bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/quota-snapshots/latest", nil)
	if err != nil {
		return s, false, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	body, status, err := c.send(req)
	if err != nil {
		return s, false, err
	}
	switch status {
	case http.StatusNoContent:
		return s, false, nil
	case http.StatusOK:
		if err := json.Unmarshal(body, &s); err != nil {
			return s, false, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return s, true, nil
	}
	return s, false, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
}

// PutQuotaSnapshot stores pct as a snapshot flowd stamps with its now
// (PUT /api/v1/quota-snapshots).
func (c *Client) PutQuotaSnapshot(ctx context.Context, pct float64) error {
	body, status, err := c.sendJSON(ctx, http.MethodPut, c.baseURL+"/api/v1/quota-snapshots", map[string]float64{"pct": pct})
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("%w: unexpected status %d: %s", ErrUnavailable, status, body)
	}
	return nil
}
