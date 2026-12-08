package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeBucket is one issue the fake Atlassian site holds.
type fakeBucket struct {
	key, summary string
	done         bool
	lines        []string // the description's paragraph texts
}

// fakeSite is a scripted Atlassian stand-in for FileOlder: it answers the
// JQL search with every issue it holds, creates Tasks and replaces
// descriptions, recording each write.
type fakeSite struct {
	t       *testing.T
	mu      sync.Mutex
	issues  []*fakeBucket
	next    int
	creates []string // summaries created
	updates []string // keys updated
	jql     string
	// failCreate answers every create with this status when non-zero.
	failCreate int
}

func paragraphsDoc(lines []string) map[string]any {
	content := []any{}
	for _, l := range lines {
		content = append(content, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": l}}})
	}
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

// docLines reads a written ADF description back into its paragraph texts.
func docLines(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var doc struct {
		Type    string `json:"type"`
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Type != "doc" {
		t.Fatalf("description %s is not an ADF doc: %v", raw, err)
	}
	var out []string
	for _, p := range doc.Content {
		var b strings.Builder
		for _, c := range p.Content {
			b.WriteString(c.Text)
		}
		out = append(out, b.String())
	}
	return out
}

func (s *fakeSite) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(req.Body)
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/rest/api/3/search/jql":
			var q struct {
				JQL string `json:"jql"`
			}
			_ = json.Unmarshal(body, &q)
			s.jql = q.JQL
			issues := []any{}
			for _, b := range s.issues {
				cat := "new"
				if b.done {
					cat = "done"
				}
				issues = append(issues, map[string]any{"key": b.key, "fields": map[string]any{
					"summary":     b.summary,
					"description": paragraphsDoc(b.lines),
					"status":      map[string]any{"statusCategory": map[string]any{"key": cat}},
				}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": issues})
		case req.Method == http.MethodPost && req.URL.Path == "/rest/api/3/issue":
			if s.failCreate != 0 {
				w.WriteHeader(s.failCreate)
				return
			}
			var in struct {
				Fields struct {
					Project   struct{ Key string }  `json:"project"`
					IssueType struct{ Name string } `json:"issuetype"`
					Summary   string                `json:"summary"`
					Desc      json.RawMessage       `json:"description"`
				} `json:"fields"`
			}
			if err := json.Unmarshal(body, &in); err != nil {
				s.t.Errorf("bad create body %s: %v", body, err)
			}
			if in.Fields.IssueType.Name != "Task" {
				s.t.Errorf("created issue type %q, want Task", in.Fields.IssueType.Name)
			}
			s.next++
			key := in.Fields.Project.Key + "-" + strconv.Itoa(100+s.next)
			s.issues = append(s.issues, &fakeBucket{key: key, summary: in.Fields.Summary, lines: docLines(s.t, in.Fields.Desc)})
			s.creates = append(s.creates, in.Fields.Summary)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"1","key":%q}`, key)
		case req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/rest/api/3/issue/"):
			key := strings.TrimPrefix(req.URL.Path, "/rest/api/3/issue/")
			var in struct {
				Fields struct {
					Desc json.RawMessage `json:"description"`
				} `json:"fields"`
			}
			if err := json.Unmarshal(body, &in); err != nil {
				s.t.Errorf("bad update body %s: %v", body, err)
			}
			for _, b := range s.issues {
				if b.key == key {
					b.lines = docLines(s.t, in.Fields.Desc)
				}
			}
			s.updates = append(s.updates, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			s.t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func items(n int, prefix string) []string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("- %s %d (c)", prefix, i))
	}
	return out
}

func TestFileOlder(t *testing.T) {
	cases := []struct {
		name        string
		issues      []*fakeBucket
		lines       []string
		wantKeys    []string
		wantCreates []string
		wantUpdates []string
	}{
		{
			name:        "no bucket yet creates #1",
			lines:       []string{"- a (c)", "- b (c)"},
			wantKeys:    []string{"KAN-101", "KAN-101"},
			wantCreates: []string{"Older issues KAN #1"},
		},
		{
			name: "appends to the highest-numbered open bucket with room",
			issues: []*fakeBucket{
				{key: "KAN-7", summary: "Older issues KAN #1", lines: items(10, "old")},
				{key: "KAN-9", summary: "Older issues KAN #2", lines: append([]string{"Intro prose"}, items(3, "old")...)},
				{key: "KAN-8", summary: "Older issues KAN #2 copy", lines: nil},
			},
			lines:       []string{"- a (c)"},
			wantKeys:    []string{"KAN-9"},
			wantUpdates: []string{"KAN-9"},
		},
		{
			name: "a full bucket spills into #n+1",
			issues: []*fakeBucket{
				{key: "KAN-9", summary: "Older issues KAN #2", lines: items(9, "old")},
			},
			lines:       []string{"- a (c)", "- b (c)", "- c (c)"},
			wantKeys:    []string{"KAN-9", "KAN-101", "KAN-101"},
			wantUpdates: []string{"KAN-9"},
			wantCreates: []string{"Older issues KAN #3"},
		},
		{
			name: "a done highest bucket is never reused nor renumbered",
			issues: []*fakeBucket{
				{key: "KAN-5", summary: "Older issues KAN #1", lines: items(2, "old")},
				{key: "KAN-6", summary: "Older issues KAN #2", done: true, lines: items(2, "old")},
			},
			lines:       []string{"- a (c)"},
			wantKeys:    []string{"KAN-5"},
			wantUpdates: []string{"KAN-5"},
		},
		{
			name: "every bucket done creates the next number",
			issues: []*fakeBucket{
				{key: "KAN-6", summary: "Older issues KAN #2", done: true, lines: items(2, "old")},
			},
			lines:       []string{"- a (c)"},
			wantKeys:    []string{"KAN-101"},
			wantCreates: []string{"Older issues KAN #3"},
		},
		{
			name: "a line already filed is not added again",
			issues: []*fakeBucket{
				{key: "KAN-9", summary: "Older issues KAN #1", lines: []string{"- a (c)"}},
			},
			lines:    []string{"- a (c)"},
			wantKeys: []string{"KAN-9"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			site := &fakeSite{t: t, issues: tc.issues}
			c, _ := newTestClient(t, site.handler())

			keys, err := c.FileOlder(context.Background(), "KAN", tc.lines)
			if err != nil {
				t.Fatalf("FileOlder: %v", err)
			}
			if !slices.Equal(keys, tc.wantKeys) {
				t.Errorf("keys = %q, want %q", keys, tc.wantKeys)
			}
			if !slices.Equal(site.creates, tc.wantCreates) {
				t.Errorf("created %q, want %q", site.creates, tc.wantCreates)
			}
			if !slices.Equal(site.updates, tc.wantUpdates) {
				t.Errorf("updated %q, want %q", site.updates, tc.wantUpdates)
			}
			if !strings.Contains(site.jql, `project = "KAN"`) {
				t.Errorf("search JQL %q is not scoped to the project", site.jql)
			}
			for _, b := range site.issues {
				if n := len(itemLines(b.lines)); n > OlderBucketSize {
					t.Errorf("%s holds %d items, over the %d cap", b.key, n, OlderBucketSize)
				}
			}
		})
	}
}

// itemLines keeps the checklist lines of a description.
func itemLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "- ") {
			out = append(out, l)
		}
	}
	return out
}

// An update keeps the bucket's existing description and appends the new
// lines after it.
func TestFileOlderKeepsTheDescription(t *testing.T) {
	site := &fakeSite{t: t, issues: []*fakeBucket{{key: "KAN-9", summary: "Older issues KAN #1", lines: []string{"Intro prose", "- old (x)"}}}}
	c, _ := newTestClient(t, site.handler())

	if _, err := c.FileOlder(context.Background(), "KAN", []string{"- new (c)"}); err != nil {
		t.Fatalf("FileOlder: %v", err)
	}
	want := []string{"Intro prose", "- old (x)", "- new (c)"}
	if got := site.issues[0].lines; !slices.Equal(got, want) {
		t.Errorf("description = %q, want %q", got, want)
	}
}

// A bullet list a person made of the checklist counts its items too.
func TestOlderItemCountReadsBulletLists(t *testing.T) {
	raw := `{"type":"doc","version":1,"content":[
		{"type":"paragraph","content":[{"type":"text","text":"- a (c)"}]},
		{"type":"bulletList","content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"b (c)"}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"c "},{"type":"text","text":"(c)"}]}]}
		]},
		{"type":"paragraph","content":[{"type":"text","text":"prose"}]}
	]}`
	var d adfDoc
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	if got, want := d.items(), []string{"- a (c)", "- b (c)", "- c (c)"}; !slices.Equal(got, want) {
		t.Errorf("items = %q, want %q", got, want)
	}
}

func TestFileOlderRefusesABadProjectKey(t *testing.T) {
	c, _ := newTestClient(t, http.NotFoundHandler().ServeHTTP)
	if _, err := c.FileOlder(context.Background(), `KAN" OR project = "X`, []string{"- a (c)"}); err == nil {
		t.Fatal("FileOlder with a JQL-breaking project key must be refused")
	}
}

// A definitive refusal surfaces as the typed error, untried again.
func TestFileOlderAuthRejected(t *testing.T) {
	calls := 0
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
	})
	_, err := c.FileOlder(context.Background(), "KAN", []string{"- a (c)"})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("FileOlder error = %v, want ErrAuth", err)
	}
	if calls != 1 {
		t.Errorf("served %d calls, want 1", calls)
	}
}

// A transient create failure replays the whole sequence; the lines land
// once.
func TestFileOlderRetriesTransient(t *testing.T) {
	site := &fakeSite{t: t, failCreate: http.StatusServiceUnavailable}
	h := site.handler()
	attempts := 0
	c, pauses := newTestClient(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/rest/api/3/issue" {
			attempts++
			if attempts == 2 {
				site.mu.Lock()
				site.failCreate = 0
				site.mu.Unlock()
			}
		}
		h(w, req)
	})

	keys, err := c.FileOlder(context.Background(), "KAN", []string{"- a (c)"})
	if err != nil {
		t.Fatalf("FileOlder: %v", err)
	}
	if !slices.Equal(keys, []string{"KAN-101"}) || len(site.creates) != 1 {
		t.Errorf("keys %q, creates %q, want one bucket KAN-101", keys, site.creates)
	}
	if len(*pauses) != 1 {
		t.Errorf("paused %d times, want 1", len(*pauses))
	}
}
