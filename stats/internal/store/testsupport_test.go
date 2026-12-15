//go:build integration

package store_test

import (
	"os"
	"testing"

	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/storetest"
)

// TestMain drops the package's template database once every test has run.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// newTestDatabase creates a uniquely-named, empty (unmigrated) database and
// registers its drop as test cleanup. It skips cleanly when the stack is not
// reachable.
func newTestDatabase(t *testing.T) string {
	t.Helper()
	return storetest.NewDatabase(t)
}

// newTestStore opens a store on a throwaway, migrated database -- a copy of
// the package's one migrated template (internal/storetest) -- and registers
// its Close and the database's drop as test cleanup. It skips cleanly when
// the stack is not reachable.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.NewStore(t)
}

// newMigratedDatabase is newTestDatabase with the schema applied: the DSN of a
// copy of the package's migrated template.
func newMigratedDatabase(t *testing.T) string {
	t.Helper()
	return storetest.NewMigratedDatabase(t)
}
