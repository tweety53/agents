package jira

// older.go files a late review's older defects -- ones a fix diff did not
// cause -- into bucket Tasks titled exactly "Older issues <PROJECT> #<n>",
// one "- <text> (<change>)" checklist line each in the description, at most
// OlderBucketSize lines a bucket. Lines go to the highest-numbered open
// bucket while it has room, then to a new bucket numbered one past the
// highest of any status.
//
// A line some bucket already carries is not added again, so a replay after
// a lost response -- the retry ladder re-runs the whole read-write sequence,
// as Transition's does -- files each line once.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// OlderBucketSize is the most checklist lines one bucket Task holds.
const OlderBucketSize = 10

// olderSearchLimit bounds the bucket search to the newest buckets.
const olderSearchLimit = 100

// projectKeyRE is a Jira project key; anything else is refused before it
// reaches a JQL string.
var projectKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// OlderTitle is bucket n's exact title.
func OlderTitle(project string, n int) string {
	return fmt.Sprintf("Older issues %s #%d", project, n)
}

// adfNode is one Atlassian Document Format node, read only for its text.
type adfNode struct {
	Type    string    `json:"type"`
	Text    string    `json:"text"`
	Content []adfNode `json:"content"`
}

// adfDoc is a description: its top-level nodes kept verbatim, so an update
// writes back what was there and appends after it.
type adfDoc struct {
	Content []json.RawMessage `json:"content"`
}

// items are the doc's checklist lines: each top-level paragraph opening
// "- ", and each bullet list item, prefixed "- ".
func (d adfDoc) items() []string {
	var out []string
	for _, raw := range d.Content {
		var n adfNode
		if json.Unmarshal(raw, &n) != nil {
			continue
		}
		switch n.Type {
		case "paragraph":
			if t := n.text(); strings.HasPrefix(t, "- ") {
				out = append(out, t)
			}
		case "bulletList":
			for _, li := range n.Content {
				out = append(out, "- "+li.text())
			}
		}
	}
	return out
}

// text is n's text nodes concatenated, depth first.
func (n adfNode) text() string {
	var b strings.Builder
	var walk func(adfNode)
	walk = func(n adfNode) {
		b.WriteString(n.Text)
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// paragraph is one ADF paragraph node carrying line.
func paragraph(line string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"type":    "paragraph",
		"content": []any{map[string]any{"type": "text", "text": line}},
	})
	return raw
}

// marshal is d as a whole ADF document.
func (d adfDoc) marshal() json.RawMessage {
	content := d.Content
	if content == nil {
		content = []json.RawMessage{}
	}
	raw, _ := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": content})
	return raw
}

// bucket is one "Older issues" Task: key is empty until a new one is created.
type bucket struct {
	key   string
	n     int
	done  bool
	doc   adfDoc
	count int
	added []string
}

// FileOlder files lines into project's buckets and answers the key each line
// landed in, aligned with lines. It retries transient failures as Transition
// does.
func (c *Client) FileOlder(ctx context.Context, project string, lines []string) ([]string, error) {
	if !projectKeyRE.MatchString(project) {
		return nil, fmt.Errorf("jira: %q is not a project key", project)
	}
	return retry(ctx, c, "file older issues in "+project, func(ctx context.Context) ([]string, error) {
		return c.fileOlderOnce(ctx, project, lines)
	})
}

func (c *Client) fileOlderOnce(ctx context.Context, project string, lines []string) ([]string, error) {
	buckets, err := c.olderBuckets(ctx, project)
	if err != nil {
		return nil, err
	}
	filed := map[string]*bucket{}
	var open *bucket
	highest := 0
	for _, b := range buckets {
		for _, item := range b.doc.items() {
			filed[item] = b
		}
		highest = max(highest, b.n)
		if !b.done && (open == nil || b.n > open.n) {
			open = b
		}
	}
	if open != nil && open.count >= OlderBucketSize {
		open = nil
	}

	var touched []*bucket
	for _, line := range lines {
		if filed[line] != nil {
			continue
		}
		if open == nil {
			highest++
			open = &bucket{n: highest}
		}
		if len(open.added) == 0 {
			touched = append(touched, open)
		}
		open.added = append(open.added, line)
		open.count++
		filed[line] = open
		if open.count >= OlderBucketSize {
			open = nil
		}
	}

	for _, b := range touched {
		for _, line := range b.added {
			b.doc.Content = append(b.doc.Content, paragraph(line))
		}
		if b.key == "" {
			if b.key, err = c.createTask(ctx, project, OlderTitle(project, b.n), b.doc.marshal()); err != nil {
				return nil, err
			}
			continue
		}
		if err := c.setDescription(ctx, b.key, b.doc.marshal()); err != nil {
			return nil, err
		}
	}

	keys := make([]string, len(lines))
	for i, line := range lines {
		keys[i] = filed[line].key
	}
	return keys, nil
}

// olderBuckets reads project's buckets of any status, newest first: issues
// whose title is exactly OlderTitle(project, n).
func (c *Client) olderBuckets(ctx context.Context, project string) ([]*bucket, error) {
	prefix := "Older issues " + project
	title := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + ` #([1-9][0-9]*)$`)
	body, err := json.Marshal(map[string]any{
		"jql":        fmt.Sprintf(`project = "%s" AND summary ~ "\"%s\"" ORDER BY created DESC`, project, prefix),
		"fields":     []string{"summary", "description", "status"},
		"maxResults": olderSearchLimit,
	})
	if err != nil {
		return nil, err
	}
	raw, err := c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", body)
	if err != nil {
		return nil, err
	}
	var found struct {
		Issues []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary     string  `json:"summary"`
				Description *adfDoc `json:"description"`
				Status      struct {
					StatusCategory struct {
						Key string `json:"key"`
					} `json:"statusCategory"`
				} `json:"status"`
			} `json:"fields"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		return nil, fmt.Errorf("jira: parse bucket search: %w", err)
	}
	var out []*bucket
	for _, is := range found.Issues {
		m := title.FindStringSubmatch(is.Fields.Summary)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		b := &bucket{key: is.Key, n: n, done: is.Fields.Status.StatusCategory.Key == "done"}
		if is.Fields.Description != nil {
			b.doc = *is.Fields.Description
		}
		b.count = len(b.doc.items())
		out = append(out, b)
	}
	return out, nil
}

// createTask creates a Task and answers its key.
func (c *Client) createTask(ctx context.Context, project, summary string, description json.RawMessage) (string, error) {
	body, err := json.Marshal(map[string]any{"fields": map[string]any{
		"project":     map[string]string{"key": project},
		"issuetype":   map[string]string{"name": "Task"},
		"summary":     summary,
		"description": description,
	}})
	if err != nil {
		return "", err
	}
	raw, err := c.do(ctx, http.MethodPost, "/rest/api/3/issue", body)
	if err != nil {
		return "", err
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.Key == "" {
		return "", fmt.Errorf("jira: create %q answered no key: %s", summary, snippet(raw))
	}
	return created.Key, nil
}

// setDescription replaces key's description.
func (c *Client) setDescription(ctx context.Context, key string, description json.RawMessage) error {
	body, err := json.Marshal(map[string]any{"fields": map[string]any{"description": description}})
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, "/rest/api/3/issue/"+url.PathEscape(key), body)
	return err
}
