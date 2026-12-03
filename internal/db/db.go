// Package db opens the SQLite database and runs its migrations.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/beacon-stack/morse/internal/config"
)

// DB wraps the underlying sql.DB.
type DB struct {
	SQL *sql.DB
}

// pragmas tune SQLite for a small single-process service: WAL so reads do not
// block the writer, a busy timeout so concurrent access waits instead of
// failing, and foreign-key enforcement.
const pragmas = "?_pragma=busy_timeout(5000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=foreign_keys(ON)" +
	"&_pragma=synchronous(NORMAL)"

// Open opens the SQLite database at the configured path.
func Open(cfg config.DatabaseConfig) (*DB, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("database path must not be empty (set MORSE_DATABASE_PATH)")
	}

	sqlDB, err := sql.Open("sqlite", "file:"+cfg.Path+pragmas)
	if err != nil {
		return nil, fmt.Errorf("opening sqlite database: %w", err)
	}

	// SQLite permits only one writer; a single connection serializes access
	// and removes SQLITE_BUSY contention. Morse's write rate is low (a few
	// rows per subtitle search), so one connection is enough.
	sqlDB.SetMaxOpenConns(1)

	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("pinging sqlite database: %w", err)
	}

	restrictMode(cfg.Path)
	return &DB{SQL: sqlDB}, nil
}

// restrictMode makes the database readable by its owner only: it holds
// provider passwords and the API key. SQLite gives the -wal and -shm
// files it creates later the database's mode; ones left from an earlier
// run are tightened here too. Failure is not fatal (a read-only mount,
// say): the database still works.
func restrictMode(path string) {
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
}

// Close closes the underlying database connection.
func (d *DB) Close() error {
	return d.SQL.Close()
}
