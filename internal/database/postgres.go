package database

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func NewPostgresPool(ctx context.Context, databaseURL string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}

	// Required for Supabase / PgBouncer transaction pooler in serverless staging
	if strings.Contains(databaseURL, "pooler.supabase.com") || strings.Contains(databaseURL, ":6543") {
		cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	}

	cfg.MaxConns = maxConns
	if os.Getenv("VERCEL") != "" || strings.Contains(databaseURL, "pooler.supabase.com") || strings.Contains(databaseURL, ":6543") {
		cfg.MinConns = 0
	} else {
		cfg.MinConns = 1
	}
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}

	if os.Getenv("VERCEL") == "" {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := pool.Ping(pingCtx); err != nil {
			pool.Close()
			return nil, err
		}
	}

	return pool, nil
}
