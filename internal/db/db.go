// Package db opens the connection pool and applies the embedded migrations.
package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open returns a pool tuned for a small host shared with other services.
func Open(ctx context.Context, url string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := Config(url, maxConns)
	if err != nil {
		return nil, err
	}
	return Connect(ctx, cfg)
}

// Config parses url into the pool configuration Open uses.
func Config(url string, maxConns int32) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	cfg.MinConns = min(2, cfg.MaxConns)
	// Default 0.6 misses common typos ("tusdays" vs "tuesdays").
	cfg.ConnConfig.RuntimeParams["pg_trgm.word_similarity_threshold"] = "0.4"
	// pgx caches prepared statements; after five runs Postgres may switch to
	// a generic plan that ignores the search terms and is ~3x slower here.
	cfg.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_custom_plan"
	return cfg, nil
}

// Connect opens a pool and checks the database answers.
func Connect(ctx context.Context, cfg *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}
