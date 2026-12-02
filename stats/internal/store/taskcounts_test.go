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

// TestRecordTaskCountRefusesNonPositiveTotal: a total that counts no plan
// is refused before the store is touched, so the route answers 400, not
// 500 -- the CHECK constraint is the backstop, this check is the message.
func TestRecordTaskCountRefusesNonPositiveTotal(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-task-counts-zero-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-415")

	for _, total := range []int{0, -3} {
		if _, err := st.RecordTaskCount(ctx, projectKey, "kan-415", records.TaskCount{TotalTasks: total}); !errors.Is(err, store.ErrInvalidTaskCount) {
			t.Errorf("RecordTaskCount(total %d) error = %v, want ErrInvalidTaskCount", total, err)
		}
	}
}

func TestRecordTaskCountRefusesNegativeCorrections(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-task-counts-negcorr-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1067")

	if _, err := st.RecordTaskCount(ctx, projectKey, "kan-1067", records.TaskCount{TotalTasks: 3, Corrections: -1}); !errors.Is(err, store.ErrInvalidTaskCount) {
		t.Errorf("RecordTaskCount(corrections -1) error = %v, want ErrInvalidTaskCount", err)
	}
}

// TestRecordTaskCountUnknownChange: recording against a change the store
// never heard of is ErrChangeNotFound, the same answer RecordDecision
// gives, so the CLI can distinguish a mistyped name from an unreachable
// store.
func TestRecordTaskCountUnknownChange(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-task-counts-missing-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-415")

	if _, err := st.RecordTaskCount(ctx, projectKey, "kan-other", records.TaskCount{TotalTasks: 22}); !errors.Is(err, store.ErrChangeNotFound) {
		t.Errorf("RecordTaskCount error = %v, want ErrChangeNotFound", err)
	}
}
