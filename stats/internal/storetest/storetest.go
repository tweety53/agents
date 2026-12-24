// Package storetest gives tests a throwaway, migrated database on the
// flow-postgres compose stack. It is imported by _test.go files only.
//
// A migrated database is a copy of one template database the package
// process migrates once, never a fresh database migrated per test. Migrating
// per test was the contention the suite flaked on: every test of every
// package under `go test ./...` ran all of internal/store's migrations --
// one transaction and one commit flush each -- against the one shared
// server, and under that load a 3-second setup deadline ran out mid
// migration ("run migrations: ... timeout: context deadline exceeded").
// CREATE DATABASE ... TEMPLATE copies the migrated files instead, so a test
// pays one database copy and the server sees one migration run per
// package process.
//
// Setup work -- creating, migrating, copying, opening and dropping
// databases -- carries no wall-clock bound: how long it takes depends on
// server load the test does not control, so any fixed deadline races it.
// Only the reachability probe is bounded, by reachTimeout; a hang in the
// work falls to `go test -timeout`, which reports it with a goroutine dump.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tweety53/agents/stats/internal/store"
)

// reachTimeout bounds the reachability probe alone: a ping on a reachable
// server answers in milliseconds and a down stack refuses at once, so the
// bound does not depend on load. It never bounds setup work. A var only so
// TestMigrationWaitsOutSlowSetupInsteadOfTimingOut can outwait a short one.
var reachTimeout = 3 * time.Second

// AdminDSN is the DSN used to create and drop test databases: the
// flow-postgres compose stack on host port 5433, overridable through
// FLOW_STATS_ADMIN_DSN for environments that run Postgres elsewhere.
func AdminDSN() string {
	if v := os.Getenv("FLOW_STATS_ADMIN_DSN"); v != "" {
		return v
	}
	return "postgres://flow:flow@localhost:5433/flow?sslmode=disable"
}

// DSN returns AdminDSN with its database replaced by dbName, so
// FLOW_STATS_ADMIN_DSN moves the admin and the per-test connections
// together. It panics rather than hand back a corrupted DSN: a test that
// then connects reports whatever that connection says.
func DSN(dbName string) string {
	out, err := forDatabase(AdminDSN(), dbName)
	if err != nil {
		panic(fmt.Sprintf("deriving a per-test DSN: %v", err))
	}
	return out
}

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
	unreachable  error
)

// Main runs the package's tests, then drops the template, if a test built
// one, every test database this process created whose cleanup drop failed,
// and what earlier processes left when they were killed, panicked or hit
// `go test -timeout` before reaching this point. A failed drop is only
// logged; the result is always the tests' own.
//
// Databases are matched by the PID in their name, which is unique only within
// one PID namespace. With FLOW_STATS_ADMIN_DSN set, the server may be shared
// with other namespaces, so only this process's own databases are dropped.
// That guards one direction only, as it reads this process's environment: a
// run with it unset still sweeps every PID missing here, including the live
// databases of a container or VM run reaching the same server through it.
// Two runs in separate namespaces holding one PID could also collide.
//
// Every package calling NewStore, NewMigratedDatabase or NewDatabase calls
// it from TestMain: `os.Exit(storetest.Main(m))`.
func Main(m *testing.M) int {
	code := m.Run()
	sweep := os.Getenv("FLOW_STATS_ADMIN_DSN") == ""
	if err := dropLeftoverDatabases(context.Background(), os.Getpid(), sweep); err != nil {
		fmt.Fprintf(os.Stderr, "storetest: drop leftover test databases: %v\n", err)
	}
	return code
}

// dropLeftoverDatabases drops the leftoverDatabases on the server. One failed
// drop does not stop the rest: another process may be dropping the same
// leftover. An unreachable stack means nothing was created, so it is not an
// error.
func dropLeftoverDatabases(ctx context.Context, pid int, sweep bool) error {
	admin, err := connectAdmin(ctx)
	if err != nil {
		return nil
	}
	defer admin.Close()

	rows, err := admin.Query(ctx, "SELECT datname FROM pg_database")
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	// Liveness is read after the listing, so a dead owner of a listed
	// database stays dead: a process reusing its PID makes new names.
	for _, name := range leftoverDatabases(names, pid, sweep, processAlive) {
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			errs = append(errs, fmt.Errorf("drop %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// ownedName matches the names uniqueName gives databases, capturing the PID.
var ownedName = regexp.MustCompile(`^flow_(?:test|template)_([0-9]+)_[0-9]+$`)

// leftoverDatabases picks from names the databases pid created, first, then,
// when sweep is set, those whose owner is not alive.
func leftoverDatabases(names []string, pid int, sweep bool, alive func(pid int) bool) []string {
	var own, dead []string
	for _, name := range names {
		m := ownedName.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		owner, err := strconv.Atoi(m[1])
		switch {
		case err != nil:
		case owner == pid:
			own = append(own, name)
		case sweep && !alive(owner):
			dead = append(dead, name)
		}
	}
	return append(own, dead...)
}

// processAlive reports whether pid runs on this host. Only ESRCH proves it
// does not; EPERM means it runs as another user.
func processAlive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// NewDatabase creates an empty, unmigrated database and registers its drop
// as test cleanup. It skips the test when the stack is not reachable.
func NewDatabase(t testing.TB) string {
	t.Helper()
	return createDatabase(t, "")
}

// NewMigratedDatabase creates a database carrying every embedded migration,
// copied from the package's template, and registers its drop as test
// cleanup. It skips the test when the stack is not reachable.
func NewMigratedDatabase(t testing.TB) string {
	t.Helper()
	templateOnce.Do(buildTemplate)
	if unreachable != nil {
		t.Skipf("flow-postgres compose stack not reachable: %v", unreachable)
	}
	if templateErr != nil {
		t.Fatalf("build template database: %v", templateErr)
	}
	return createDatabase(t, templateName)
}

// NewStore opens a store on a NewMigratedDatabase and registers its Close
// as test cleanup. Its pool is sized to 2 connections (withTestPoolSize).
func NewStore(t testing.TB) *store.Store {
	t.Helper()
	dsn := withTestPoolSize(NewMigratedDatabase(t))

	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// withTestPoolSize asks store.Open for a 2-connection pool through the
// DSN's pool_max_conns, in either DSN form (KAN-1124, decision
// test-pool-size): 3-4 packages x 4 parallel tests x (2 + 1 admin) is about
// 48 connections, under the server's 100. Only NewStore applies it: DSN,
// NewDatabase and NewMigratedDatabase hand their DSNs to pgx.Connect too,
// which would send pool_max_conns to the server as a runtime parameter.
func withTestPoolSize(dsn string) string {
	const param = "pool_max_conns=2"
	switch {
	case !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://"):
		return dsn + " " + param
	case strings.Contains(dsn, "?"):
		return dsn + "&" + param
	default:
		return dsn + "?" + param
	}
}

// buildTemplate creates and migrates the package's template database, then
// closes every connection to it: CREATE DATABASE ... TEMPLATE refuses a
// template another session is connected to.
func buildTemplate() {
	ctx := context.Background()
	admin, err := connectAdmin(ctx)
	if err != nil {
		unreachable = err
		return
	}
	name := uniqueName("flow_template")
	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	admin.Close()
	if err != nil {
		templateErr = fmt.Errorf("create %s: %w", name, err)
		return
	}
	templateName = name
	templateErr = migrateDatabase(name)
}

// migrateDatabase runs every embedded migration on dbName and closes its
// connections before returning.
func migrateDatabase(dbName string) error {
	ctx := context.Background()
	st, err := store.Open(ctx, DSN(dbName))
	if err != nil {
		return fmt.Errorf("open %s: %w", dbName, err)
	}
	defer st.Close()
	if err := st.RunMigrations(ctx); err != nil {
		return fmt.Errorf("migrate %s: %w", dbName, err)
	}
	return nil
}

func createDatabase(t testing.TB, template string) string {
	t.Helper()

	ctx := context.Background()
	admin, err := connectAdmin(ctx)
	if err != nil {
		t.Skipf("flow-postgres compose stack not reachable: %v", err)
	}
	defer admin.Close()

	dbName := uniqueName("flow_test")
	stmt := "CREATE DATABASE " + pgx.Identifier{dbName}.Sanitize()
	if template != "" {
		stmt += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	if _, err := admin.Exec(ctx, stmt); err != nil {
		t.Fatalf("create test database %s: %v", dbName, err)
	}

	t.Cleanup(func() {
		if err := dropDatabase(context.Background(), dbName); err != nil {
			t.Logf("drop test database %s: %v", dbName, err)
		}
	})

	return DSN(dbName)
}

func connectAdmin(ctx context.Context) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, AdminDSN())
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func dropDatabase(ctx context.Context, dbName string) error {
	admin, err := connectAdmin(ctx)
	if err != nil {
		return fmt.Errorf("reconnect: %w", err)
	}
	defer admin.Close()
	_, err = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
	return err
}

// nameSeq tells apart names made in one clock tick: parallel tests create
// databases at once, and the wall clock's resolution (a microsecond on
// macOS) gave two of them one name, the second CREATE DATABASE refused.
var nameSeq atomic.Int64

// uniqueName is prefix, the PID leftoverDatabases matches on, and a
// suffix unique within this process and across earlier processes that held
// the same PID: the fixed-width nanosecond clock, then the sequence.
func uniqueName(prefix string) string {
	return fmt.Sprintf("%s_%d_%d%d", prefix, os.Getpid(), time.Now().UnixNano(), nameSeq.Add(1))
}

// errEmptyDSN is returned for an empty base DSN. It is a distinct error because an
// empty DSN almost always means an environment variable was set to the empty
// string rather than left unset, which is a configuration mistake worth naming
// rather than folding into a generic parse failure.
var errEmptyDSN = errors.New("storetest: base DSN is empty")

// dbnameKeyword matches the `dbname=<value>` keyword of a libpq key=value
// connection string. libpq accepts both URL and key=value forms, and the two
// need different rewrites; the value is delimited by whitespace, since this
// package does not attempt to support libpq's single-quoted values (see
// forDatabase's refusal below).
var dbnameKeyword = regexp.MustCompile(`(^|\s)dbname=([^\s]*)`)

// forDatabase returns base with its database changed to dbName.
//
// It accepts both connection-string forms libpq accepts:
//
//   - a URL, `postgres://user:pass@host:port/dbname?params`, where the database
//     is the path and everything else -- credentials, host, port, query -- is
//     preserved exactly, including a query value that itself contains a slash;
//   - a keyword string, `host=... dbname=... sslmode=...`, where only the
//     `dbname` keyword's value is replaced.
//
// It returns an error rather than a best-effort string when it cannot do that
// safely: an empty base, a base it cannot parse, or a keyword string carrying a
// single-quoted or escaped `dbname` value, which this package deliberately does
// not try to rewrite. Returning a wrong DSN is worse than refusing, because the
// caller connects to it and reports whatever that connection says.
func forDatabase(base, dbName string) (string, error) {
	if strings.TrimSpace(base) == "" {
		return "", errEmptyDSN
	}
	if dbName == "" {
		return "", errors.New("storetest: database name is empty")
	}

	// Route on a LEADING SCHEME, never on `://` appearing anywhere: a keyword
	// DSN can carry one inside a value.
	if !strings.HasPrefix(base, "postgres://") && !strings.HasPrefix(base, "postgresql://") {
		// Keyword form. Refuse only what actually blocks the rewrite -- the
		// `dbname` value being quoted or escaped -- NOT a quote anywhere in the
		// string.
		return rewriteKeywordDBName(base, dbName)
	}

	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("storetest: parsing %q: %w", base, err)
	}
	// url.Parse keeps the leading slash in Path. Setting it this way replaces the
	// database and leaves RawQuery, User and Host untouched, which is the whole
	// point: a query value containing a slash is query, not path.
	u.Path = "/" + dbName
	return u.String(), nil
}

// rewriteKeywordDBName replaces the value of the first `dbname` keyword that is
// not itself inside a quoted value.
//
// Quote position is what distinguishes the two cases the panel found. A quote
// belonging to some OTHER keyword (`options='-c search_path=a/b'`) must not stop
// the rewrite; a `dbname=` appearing INSIDE such a quoted value
// (`application_name='x dbname=y' dbname=real`) must not be mistaken for the
// real one. Both are decided by whether an odd number of quotes precedes the
// match, so both fall out of one rule rather than two special cases.
func rewriteKeywordDBName(base, dbName string) (string, error) {
	for _, m := range dbnameKeyword.FindAllStringSubmatchIndex(base, -1) {
		start, valStart, valEnd := m[0], m[4], m[5]
		if strings.Count(base[:start], "'")%2 != 0 {
			continue // this `dbname=` sits inside someone else's quoted value
		}
		value := base[valStart:valEnd]
		if strings.HasPrefix(value, "'") || strings.Contains(value, `\`) {
			return "", fmt.Errorf("storetest: refusing to rewrite a quoted or escaped dbname value in %q", base)
		}
		return base[:valStart] + dbName + base[valEnd:], nil
	}
	return "", fmt.Errorf("storetest: no unquoted dbname keyword to rewrite in %q", base)
}
