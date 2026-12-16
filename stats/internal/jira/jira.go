// Package jira files older issues against the Atlassian Cloud REST API (v3),
// retrying transient failures so an outage cannot strand a landing run. Only
// transport errors and HTTP 429/5xx retry; every other answer is definitive.
package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Config is the site's base URL and the account's email and API token (basic auth).
type Config struct {
	Site     string
	Email    string
	APIToken string
}

var (
	ErrIssueNotFound      = errors.New("jira: issue not found")
	ErrAuth               = errors.New("jira: authentication rejected")
	ErrTransientExhausted = errors.New("jira: transient failure on every attempt")
)

// errRetryable marks a transport error or HTTP 429/5xx; retryAfter is a 429's hint.
type errRetryable struct {
	cause      error
	retryAfter time.Duration
}

func (e errRetryable) Error() string { return e.cause.Error() }
func (e errRetryable) Unwrap() error { return e.cause }

// retryBudget bounds the whole operation, backoff included: one attempt
// makes up to three calls of attemptTimeout each, so only an operation-wide
// deadline keeps a stall inside flowd's 30s writeTimeout. maxAttempts backstops
// fast repeated refusals; a 429's Retry-After is capped at maxRetryAfter.
const (
	maxAttempts    = 3
	attemptTimeout = 4 * time.Second
	retryBudget    = 20 * time.Second
	baseDelay      = 500 * time.Millisecond
	maxRetryAfter  = 4 * time.Second
)

// Client files older issues (older.go) against one Atlassian site.
type Client struct {
	cfg        Config
	httpClient *http.Client
	// pause and budget are test seams; nil/zero means the timer wait and retryBudget.
	pause  func(ctx context.Context, d time.Duration) error
	budget time.Duration
}

// New builds a Client; httpClient nil means http.DefaultClient.
func New(cfg Config, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{cfg: cfg, httpClient: httpClient, budget: retryBudget}
}

// retry runs once until it answers anything but errRetryable, inside
// c.budget and maxAttempts; running out answers ErrTransientExhausted
// naming what.
func retry[T any](ctx context.Context, c *Client, what string, once func(context.Context) (T, error)) (T, error) {
	var zero T
	budget, cancel := context.WithTimeout(ctx, c.budget)
	defer cancel()
	exhausted := func(cause error) error {
		return fmt.Errorf("%w: %s: %w", ErrTransientExhausted, what, cause)
	}
	delay := baseDelay
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			if err := c.wait(budget, delay); err != nil {
				return zero, exhausted(err)
			}
		}
		result, err := once(budget)
		var retryable errRetryable
		if !errors.As(err, &retryable) {
			return result, err
		}
		lastErr = err
		delay = backoffDelay(attempt, retryable.retryAfter)
		if budget.Err() != nil {
			break
		}
	}
	return zero, exhausted(lastErr)
}

// backoffDelay doubles baseDelay per attempt, jittered ±20%; a 429's
// Retry-After replaces it, capped at maxRetryAfter.
func backoffDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return min(retryAfter, maxRetryAfter)
	}
	return time.Duration(float64(baseDelay<<(attempt-1)) * (0.8 + 0.4*rand.Float64()))
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.pause != nil {
		return c.pause(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("jira: parse GET %s: %w", path, err)
	}
	return nil
}

// do performs one authenticated call: transport failures and 429/5xx come back
// as errRetryable, 404/401/403 as their sentinels, other non-2xx as plain errors.
func (c *Client) do(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.cfg.Site, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("jira: build request %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetBasicAuth(c.cfg.Email, c.cfg.APIToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errRetryable{cause: fmt.Errorf("jira: %s %s: %w", method, path, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errRetryable{cause: fmt.Errorf("jira: read response %s %s: %w", method, path, err)}
	}

	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return body, nil
	case code == http.StatusTooManyRequests || code >= http.StatusInternalServerError:
		return nil, errRetryable{
			cause:      fmt.Errorf("jira: %s %s: HTTP %d: %s", method, path, code, snippet(body)),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	case code == http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s %s: HTTP 404", ErrIssueNotFound, method, path)
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return nil, fmt.Errorf("%w: %s %s: HTTP %d", ErrAuth, method, path, code)
	default:
		return nil, fmt.Errorf("jira: %s %s: HTTP %d: %s", method, path, code, snippet(body))
	}
}

// parseRetryAfter reads a Retry-After seconds hint; absent or unparsable is none.
func parseRetryAfter(v string) time.Duration {
	s, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || s < 0 {
		return 0
	}
	return time.Duration(s) * time.Second
}

// snippet bounds a response body quoted in an error message.
func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
