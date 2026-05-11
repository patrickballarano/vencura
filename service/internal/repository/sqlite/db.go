// Package sqlite implements the repository interfaces against SQLite via
// modernc.org/sqlite (pure Go, no CGO). Schema lives in /migrations.
package sqlite

import (
	"fmt"

	"github.com/jmoiron/sqlx"

	_ "modernc.org/sqlite" // register "sqlite" driver
)

// Open returns a sqlx.DB connected to the given DSN. Use file: URLs with
// ?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL) for production.
func Open(dsn string) (*sqlx.DB, error) {
	db, err := sqlx.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlx open: %w", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	// SQLite serializes writes; one writer connection prevents "database is
	// locked" errors and matches modernc's recommended pattern.
	db.SetMaxOpenConns(1)
	return db, nil
}
