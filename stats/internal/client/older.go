package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/tweety53/agents/stats/internal/records"
)

// RecordOlder records one older defect for project/change; an identical
// text the change already holds answers its stored row. See RecordPass for
// the classification of every other answer.
func (c *Client) RecordOlder(ctx context.Context, project, change string, in records.Older) (records.Older, error) {
	var out records.Older
	if _, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/older", in,
		map[int]bool{http.StatusCreated: true}, &out); err != nil {
		return records.Older{}, err
	}
	return out, nil
}

// ListOlder fetches project's older defects across its changes, in id
// order.
func (c *Client) ListOlder(ctx context.Context, project string) ([]records.Older, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/older/"+url.PathEscape(project), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	body, status, err := c.send(req)
	if err != nil {
		return nil, err
	}
	var out []records.Older
	if _, err := classifyRecordResponse(body, status, map[int]bool{http.StatusOK: true}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FileOlder asks the daemon to file project's unfiled older defects into
// the Jira project of change's issue (POST /api/v1/jira/older). Any answer
// but 200 is an error carrying the daemon's own message; an unreachable
// store is ErrUnavailable.
func (c *Client) FileOlder(ctx context.Context, project, change string) (records.OlderFiling, error) {
	body, status, err := c.sendJSON(ctx, http.MethodPost, c.baseURL+"/api/v1/jira/older",
		map[string]string{"project": project, "change": change})
	if err != nil {
		return records.OlderFiling{}, err
	}
	if status != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) != nil || e.Error == "" {
			e.Error = string(body)
		}
		return records.OlderFiling{}, fmt.Errorf("HTTP %d: %s", status, e.Error)
	}
	var out records.OlderFiling
	if err := json.Unmarshal(body, &out); err != nil {
		return records.OlderFiling{}, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
	}
	return out, nil
}
