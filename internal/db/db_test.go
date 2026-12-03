package db

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/beacon-stack/morse/internal/config"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "morse.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestOpen_RequiresPath(t *testing.T) {
	if _, err := Open(config.DatabaseConfig{}); err == nil {
		t.Fatal("expected an error for an empty database path")
	}
}

func TestMigrate_CreatesSchema(t *testing.T) {
	d := openTestDB(t)
	if err := Migrate(d.SQL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	// Running again must be a no-op, as it is on every restart.
	if err := Migrate(d.SQL); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	rows, err := d.SQL.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	want := []string{"blocklist", "history", "language_profiles", "media_items", "providers", "settings", "subtitles", "wanted_items"}
	if len(got) != len(want) {
		t.Fatalf("tables = %v; want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tables = %v; want %v", got, want)
		}
	}
}

// The schema relies on these pragmas: foreign keys for the ON DELETE
// rules, WAL so the UI can read while the wanted worker writes.
func TestOpen_Pragmas(t *testing.T) {
	d := openTestDB(t)
	var fk int
	if err := d.SQL.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, %v; want 1", fk, err)
	}
	var mode string
	if err := d.SQL.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v; want wal", mode, err)
	}
}

func TestSchema_Constraints(t *testing.T) {
	d := openTestDB(t)
	if err := Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	const now = "2026-01-01T00:00:00Z"
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.SQL.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustFail := func(why, q string, args ...any) {
		t.Helper()
		if _, err := d.SQL.Exec(q, args...); err == nil {
			t.Fatalf("%s: expected the insert to be rejected", why)
		}
	}

	mustExec(`INSERT INTO language_profiles (id, name, is_default, created_at, updated_at) VALUES ('p1', 'English', 1, ?, ?)`, now, now)
	mustFail("second default profile",
		`INSERT INTO language_profiles (id, name, is_default, created_at, updated_at) VALUES ('p2', 'Other', 1, ?, ?)`, now, now)

	mustExec(`INSERT INTO media_items (id, media_type, file_path, title, profile_id, created_at, updated_at) VALUES ('m1', 'movie', '/data/a.mkv', 'A', 'p1', ?, ?)`, now, now)
	mustFail("duplicate file path",
		`INSERT INTO media_items (id, media_type, file_path, title, created_at, updated_at) VALUES ('m2', 'movie', '/data/a.mkv', 'A', ?, ?)`, now, now)
	mustFail("unknown media type",
		`INSERT INTO media_items (id, media_type, file_path, title, created_at, updated_at) VALUES ('m3', 'song', '/data/b.mkv', 'B', ?, ?)`, now, now)

	mustExec(`INSERT INTO subtitles (id, media_item_id, language, origin, path, created_at) VALUES ('s1', 'm1', 'en', 'downloaded', '/data/a.en.srt', ?)`, now)
	// Embedded tracks have no path; several of them must coexist.
	mustExec(`INSERT INTO subtitles (id, media_item_id, language, origin, created_at) VALUES ('s2', 'm1', 'fr', 'embedded', ?)`, now)
	mustExec(`INSERT INTO subtitles (id, media_item_id, language, origin, created_at) VALUES ('s3', 'm1', 'de', 'embedded', ?)`, now)
	mustFail("two subtitle rows for one file",
		`INSERT INTO subtitles (id, media_item_id, language, origin, path, created_at) VALUES ('s4', 'm1', 'en', 'existing', '/data/a.en.srt', ?)`, now)

	mustExec(`INSERT INTO wanted_items (id, media_item_id, language, created_at, updated_at) VALUES ('w1', 'm1', 'es', ?, ?)`, now, now)
	mustFail("duplicate wanted language",
		`INSERT INTO wanted_items (id, media_item_id, language, created_at, updated_at) VALUES ('w2', 'm1', 'es', ?, ?)`, now, now)
	mustExec(`INSERT INTO history (id, media_item_id, action, created_at) VALUES ('h1', 'm1', 'downloaded', ?)`, now)
	mustExec(`INSERT INTO blocklist (id, media_item_id, provider, provider_subtitle_id, created_at) VALUES ('b1', 'm1', 'opensubtitles', '42', ?)`, now)

	// Deleting a profile keeps the media item; deleting the media item
	// removes its subtitles, wanted rows and blocklist, but keeps history.
	mustExec(`DELETE FROM language_profiles WHERE id = 'p1'`)
	mustExec(`DELETE FROM media_items WHERE id = 'm1'`)
	for table, want := range map[string]int{"subtitles": 0, "wanted_items": 0, "blocklist": 0, "history": 1} {
		var n int
		if err := d.SQL.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s rows after deleting the media item = %d; want %d", table, n, want)
		}
	}
}

func TestMigrate_DownAndUp(t *testing.T) {
	d := openTestDB(t)
	if err := Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(d.SQL, "migrations", 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := Migrate(d.SQL); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

// The database holds provider passwords, so only its owner may read it,
// including a file left wide open by an earlier version.
func TestOpen_RestrictsFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "morse.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := Open(config.DatabaseConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(d.SQL); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if err != nil {
			continue // not every journal file exists at every moment
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("%s has mode %o, want 600", filepath.Base(p), mode)
		}
	}
}
