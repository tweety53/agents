package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// Step is one item in GET /api/v1/changes/{project}/{name}/steps.
type Step struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
	Dynamic bool   `json:"dynamic,omitempty"`
}

// StepsResponse is the wire response from GET /api/v1/changes/{project}/{name}/steps.
type StepsResponse struct {
	ProjectKey  string `json:"projectKey"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Interactive bool   `json:"interactive"`
	Steps       []Step `json:"steps"`
}

// GetSteps fetches the derived abstract step list for project/name from flowd.
func (c *Client) GetSteps(ctx context.Context, project, name string) (StepsResponse, error) {
	u := c.baseURL + "/api/v1/changes/" + url.PathEscape(project) + "/" + url.PathEscape(name) + "/steps"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return StepsResponse{}, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	body, status, fromDaemon, err := c.do(req)
	if err != nil {
		return StepsResponse{}, err
	}
	if !fromDaemon {
		return StepsResponse{}, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}
	switch status {
	case http.StatusOK:
		var out StepsResponse
		if err := json.Unmarshal(body, &out); err != nil {
			return StepsResponse{}, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return out, nil
	case http.StatusNotFound:
		return StepsResponse{}, fmt.Errorf("%w: %s/%s", ErrNotFound, project, name)
	default:
		return StepsResponse{}, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}
