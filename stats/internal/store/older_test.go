package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// TestOlderRowsRecordListAndFile pins the older-defect rows: a record is
// stamped and unfiled, an identical text for the same change returns the
// stored row, the project's rows of every change list in id order (all, or
// the unfiled alone), a filing marks only unfiled rows so a rerun never
// rewrites a key, and an unknown change is ErrChangeNotFound.
func TestOlderRowsRecordListAndFile(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-older-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	seedChange(t, st, projectKey, "kan-2")
	other := projectKey + "-other"
	seedChange(t, st, other, "kan-1")

	before := time.Now().Add(-time.Second)
	a, err := st.RecordOlder(ctx, projectKey, "kan-1", records.Older{Text: "a — x.go:1"})
	if err != nil {
		t.Fatalf("RecordOlder: %v", err)
	}
	if a.Change != "kan-1" || a.Text != "a — x.go:1" || a.FiledIn != "" || a.CreatedAt.Before(before) {
		t.Errorf("recorded %+v, want kan-1's unfiled row stamped now", a)
	}
	again, err := st.RecordOlder(ctx, projectKey, "kan-1", records.Older{Text: "a — x.go:1"})
	if err != nil || again.ID != a.ID {
		t.Errorf("identical RecordOlder = %+v, %v, want the stored row %d", again, err, a.ID)
	}
	b, err := st.RecordOlder(ctx, projectKey, "kan-2", records.Older{Text: "a — x.go:1"})
	if err != nil || b.ID == a.ID {
		t.Fatalf("the same text for another change = %+v, %v, want its own row", b, err)
	}
	if _, err := st.RecordOlder(ctx, other, "kan-1", records.Older{Text: "elsewhere"}); err != nil {
		t.Fatalf("RecordOlder other project: %v", err)
	}
	if _, err := st.RecordOlder(ctx, projectKey, "no-such", records.Older{Text: "x"}); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordOlder unknown change: err = %v, want ErrChangeNotFound", err)
	}

	if err := st.MarkOlderFiled(ctx, []int64{a.ID}, []string{"KAN-9"}); err != nil {
		t.Fatalf("MarkOlderFiled: %v", err)
	}
	if err := st.MarkOlderFiled(ctx, []int64{a.ID}, []string{"KAN-10"}); err != nil {
		t.Fatalf("second MarkOlderFiled: %v", err)
	}

	cases := []struct {
		name    string
		unfiled bool
		want    []records.Older
	}{
		{"all", false, []records.Older{
			{ID: a.ID, Change: "kan-1", Text: "a — x.go:1", FiledIn: "KAN-9"},
			{ID: b.ID, Change: "kan-2", Text: "a — x.go:1"},
		}},
		{"unfiled", true, []records.Older{
			{ID: b.ID, Change: "kan-2", Text: "a — x.go:1"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := st.ListOlder(ctx, projectKey, tc.unfiled)
			if err != nil {
				t.Fatalf("ListOlder: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("ListOlder = %+v, want %+v", got, tc.want)
			}
			for i := range got {
				g := got[i]
				g.CreatedAt = time.Time{}
				if g != tc.want[i] {
					t.Errorf("row %d = %+v, want %+v", i, g, tc.want[i])
				}
			}
		})
	}
}
