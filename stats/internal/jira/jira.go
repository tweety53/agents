// Package jira moves an issue along the pipeline's four-position forward-only
// order against the Atlassian Cloud REST API (v3), retrying transient failures
// so an outage cannot strand a landing run:
//
//	1  To Do       — "To Do", "TO DO URGENT", "Slice queue"
//	2  In Progress — "In Progress", "In-Progress"
//	3  In Review   — "In Review", "Code Review"
//	4  Done        — "Done"
//
// Names match case-insensitively, hyphen for space, whitespace folded. A
// status matching no name has no position — never one guessed from Jira's
// statusCategory. An issue at or past the target is a no-op, never moved back.
//
// Each retry re-runs the whole read-transition sequence, so a POST that landed
// but lost its response replays as the at-target no-op. Only transport errors
// and HTTP 429/5xx retry; every other answer is definitive.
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
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Position is one slot in the forward-only order; PositionUnknown marks a name
// that maps to none and is refused, never inferred.
type Position int

const (
	PositionUnknown Position = iota
	PositionToDo
	PositionInProgress
	PositionInReview
	PositionDone
)

// positionByName is the one table of accepted spellings, keyed by
// normalizeStatusName's output.
var positionByName = map[string]Position{
	"to do":        PositionToDo,
	"to do urgent": PositionToDo,
	"slice queue":  PositionToDo,
	"in progress":  PositionInProgress,
	"in review":    PositionInReview,
	"code review":  PositionInReview,
	"done":         PositionDone,
}

// positionNames is indexed by Position, in pipeline order.
var positionNames = []string{"unknown", "To Do", "In Progress", "In Review", "Done"}

func (p Position) String() string {
	if p > PositionUnknown && int(p) < len(positionNames) {
		return positionNames[p]
	}
	return "unknown"
}

func normalizeStatusName(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(s), "-", " ")), " ")
}

// PositionForName maps a status name onto its position, PositionUnknown when
// it matches no accepted spelling.
func PositionForName(name string) Position {
	return positionByName[normalizeStatusName(name)]
}

// ParseTarget parses a position name in any accepted spelling.
func ParseTarget(s string) (Position, error) {
	p := PositionForName(s)
	if p == PositionUnknown {
		return PositionUnknown, fmt.Errorf("jira: %q matches no pipeline position (accepted: %s)", s, strings.Join(positionNames[1:], ", "))
	}
	return p, nil
}

// Config is the site's base URL and the account's email and API token (basic auth).
type Config struct {
	Site     string
	Email    string
	APIToken string
}

var (
	ErrUnrecognizedStatus = errors.New("jira: current status matches no name mapped onto the four ordered positions")
	ErrNoTransition       = errors.New("jira: workflow offers no transition to the requested position")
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

// transitionBudget bounds the whole operation, backoff included: one attempt
// makes up to three calls of attemptTimeout each, so only an operation-wide
// deadline keeps a stall inside flowd's 30s writeTimeout. maxAttempts backstops
// fast repeated refusals; a 429's Retry-After is capped at maxRetryAfter.
const (
	maxAttempts      = 3
	attemptTimeout   = 4 * time.Second
	transitionBudget = 20 * time.Second
	baseDelay        = 500 * time.Millisecond
	maxRetryAfter    = 4 * time.Second
)

// Result is what Transition did: Moved false is the at-or-past-target no-op,
// Status the status the issue carries or lands in.
type Result struct {
	Key    string
	Status string
	Moved  bool
}

// Client performs transitions, and files older issues (older.go), against
// one Atlassian site.
type Client struct {
	cfg        Config
	httpClient *http.Client
	// pause and budget are test seams; nil/zero means the timer wait and transitionBudget.
	pause  func(ctx context.Context, d time.Duration) error
	budget time.Duration
}

// New builds a Client; httpClient nil means http.DefaultClient.
func New(cfg Config, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{cfg: cfg, httpClient: httpClient, budget: transitionBudget}
}

// transitionRequest is the POST /transitions body.
type transitionRequest struct {
	Transition struct {
		ID string `json:"id"`
	} `json:"transition"`
}

// Transition moves issueKey forward to target, retrying transient failures
// inside transitionBudget; running out answers ErrTransientExhausted.
func (c *Client) Transition(ctx context.Context, issueKey string, target Position) (Result, error) {
	if target == PositionUnknown {
		return Result{}, fmt.Errorf("jira: cannot transition to an unknown position")
	}
	return retry(ctx, c, fmt.Sprintf("%s to %s", issueKey, target), func(ctx context.Context) (Result, error) {
		return c.transitionOnce(ctx, issueKey, target)
	})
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

// transitionOnce is one attempt: read the status, no-op at or past target,
// else fire the transition whose target status maps to the position.
func (c *Client) transitionOnce(ctx context.Context, issueKey string, target Position) (Result, error) {
	path := "/rest/api/3/issue/" + url.PathEscape(issueKey)
	var issue struct {
		Fields struct {
			Status struct {
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	}
	if err := c.getJSON(ctx, path+"?fields=status", &issue); err != nil {
		return Result{}, err
	}
	statusName := issue.Fields.Status.Name
	current := PositionForName(statusName)
	if current == PositionUnknown {
		return Result{}, fmt.Errorf("%w: %q", ErrUnrecognizedStatus, statusName)
	}
	if current >= target {
		return Result{Key: issueKey, Status: statusName}, nil
	}

	// Resolution goes by the target status's position, never the transition's label or id.
	var offered struct {
		Transitions []struct {
			ID string `json:"id"`
			To struct {
				Name string `json:"name"`
			} `json:"to"`
		} `json:"transitions"`
	}
	if err := c.getJSON(ctx, path+"/transitions", &offered); err != nil {
		return Result{}, err
	}
	for _, t := range offered.Transitions {
		if PositionForName(t.To.Name) != target {
			continue
		}
		var req transitionRequest
		req.Transition.ID = t.ID
		body, err := json.Marshal(req)
		if err != nil {
			return Result{}, err
		}
		if _, err := c.do(ctx, http.MethodPost, path+"/transitions", body); err != nil {
			return Result{}, err
		}
		return Result{Key: issueKey, Status: t.To.Name, Moved: true}, nil
	}
	return Result{}, fmt.Errorf("%w: %s wants %s", ErrNoTransition, issueKey, target)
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
