package storage

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenWaitsForTransientDatabaseLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.sqlite3")
	locker, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	locker.SetMaxOpenConns(1)
	if _, err := locker.Exec(`CREATE TABLE example (id INTEGER); BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer locker.Exec(`ROLLBACK`)

	type result struct {
		db  *sql.DB
		err error
	}
	opened := make(chan result, 1)
	go func() {
		db, err := Open(path)
		opened <- result{db, err}
	}()

	select {
	case got := <-opened:
		if got.db != nil {
			got.db.Close()
		}
		t.Fatalf("Open returned before the transient lock was released: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := locker.Exec(`COMMIT`); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-opened:
		if got.err != nil {
			t.Fatalf("Open failed after the lock was released: %v", got.err)
		}
		defer got.db.Close()
		var mode string
		if err := got.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal mode = %q, err = %v", mode, err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("Open did not finish after the lock was released")
	}
}
