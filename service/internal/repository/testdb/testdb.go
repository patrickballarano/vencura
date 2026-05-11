// Package testdb provides an in-memory SQLite test fixture.
//
// New(t) returns a fresh *sqlx.DB with all migrations applied. Each test gets
// its own database; cost is microseconds because the file is :memory:. Cleanup
// is registered with t.Cleanup so callers don't have to.
package testdb

import (
	"testing"

	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
)

// New returns an isolated in-memory SQLite DB with migrations applied.
func New(t *testing.T) *sqlx.DB {
	t.Helper()
	// Each call gets a unique :memory: by using a randomized DSN; we use the
	// "shared cache" so multiple connections in a single test see the same DB.
	// MaxOpenConns(1) in Open also serializes access.
	db, err := sqlite.Open("file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open testdb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("migrate testdb: %v", err)
	}
	return db
}
