package database

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMigrationFiles_SortedAndFiltered(t *testing.T) {
	tmp := t.TempDir()

	// Create out-of-order and non-SQL files
	files := map[string]string{
		"002_second.sql": "SELECT 2;",
		"001_first.sql":  "SELECT 1;",
		"README.md":      "# ignore me",
		"003_third.SQL":  "SELECT 3;",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	loaded, err := LoadMigrationFiles(tmp)
	if err != nil {
		t.Fatalf("LoadMigrationFiles error: %v", err)
	}

	wantOrder := []string{"001_first.sql", "002_second.sql", "003_third.SQL"}
	if len(loaded) != len(wantOrder) {
		t.Fatalf("got %d files, want %d", len(loaded), len(wantOrder))
	}
	for i, want := range wantOrder {
		if loaded[i].Version != want {
			t.Fatalf("index %d = %q, want %q", i, loaded[i].Version, want)
		}
	}
}

func TestLoadMigrationFiles_RepoMigrationsPresent(t *testing.T) {
	loaded, err := LoadMigrationFiles(filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("failed loading repo migrations: %v", err)
	}
	if len(loaded) < 4 {
		t.Fatalf("expected at least 4 repo migrations, got %d", len(loaded))
	}
	if loaded[0].Version != "001_init.sql" {
		t.Fatalf("first migration = %q, want 001_init.sql", loaded[0].Version)
	}
}
