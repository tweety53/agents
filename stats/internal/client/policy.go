package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Policy fetches every role's pairs via GET /api/v1/policy, returned as the
// daemon's JSON ({role: {base, optin}}): its readers print and
// cache it whole.
func (c *Client) Policy(ctx context.Context) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.getPolicyJSON(ctx, c.baseURL+"/api/v1/policy", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// getPolicyJSON GETs url and decodes its 200 body into out; any other
// outcome is ErrUnavailable.
func (c *Client) getPolicyJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	body, status, err := c.send(req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
	}
	return nil
}
