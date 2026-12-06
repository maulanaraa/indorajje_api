package database

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

type MigrationFile struct {
	Version string
	SQL     string
}

// LoadMigrationFiles reads and sorts all .sql files in dir lexicographically.
func LoadMigrationFiles(dir string) ([]MigrationFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir %s: %w", dir, err)
	}

	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	files := make([]MigrationFile, 0, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		files = append(files, MigrationFile{
			Version: name,
			SQL:     string(raw),
		})
	}
	return files, nil
}

// RunMigrations ensures schema_migrations exists and applies (or baselines) pending .sql files.
func RunMigrations(ctx context.Context, pool *pgxpool.Pool, dir string, baseline bool) ([]string, error) {
	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
	`); err != nil {
		return nil, fmt.Errorf("create schema_migrations table: %w", err)
	}

	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query applied migrations: %w", err)
	}
	applied := make(map[string]bool)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return nil, err
		}
		applied[v] = true
	}
	rows.Close()

	files, err := LoadMigrationFiles(dir)
	if err != nil {
		return nil, err
	}

	var executed []string
	for _, f := range files {
		if applied[f.Version] {
			continue
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			return executed, fmt.Errorf("begin migration %s: %w", f.Version, err)
		}

		if !baseline {
			if _, err := tx.Exec(ctx, f.SQL); err != nil {
				_ = tx.Rollback(ctx)
				return executed, fmt.Errorf("exec migration %s: %w", f.Version, err)
			}
		}

		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, f.Version); err != nil {
			_ = tx.Rollback(ctx)
			return executed, fmt.Errorf("record migration %s: %w", f.Version, err)
		}

		if err := tx.Commit(ctx); err != nil {
			return executed, fmt.Errorf("commit migration %s: %w", f.Version, err)
		}
		executed = append(executed, f.Version)
	}

	return executed, nil
}
