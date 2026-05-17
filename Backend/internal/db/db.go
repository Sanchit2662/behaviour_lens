package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store wraps a pgxpool connection pool and owns the schema migration.
// All methods are safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool
}

// New connects to Postgres using the given DSN, runs the schema migration,
// and returns a ready Store. Call Close() when the server shuts down.
func New(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("db: connect: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}

	s := &Store{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: migrate: %w", err)
	}

	return s, nil
}

// Close releases all pool connections. Should be called on server shutdown.
func (s *Store) Close() {
	s.pool.Close()
}

// Ping checks whether the database is reachable. Used by the health endpoint.
func (s *Store) Ping(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return conn.Ping(ctx)
}

// migrate creates the schema if it does not already exist.
// Safe to run on every startup (idempotent).
func (s *Store) migrate(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS patterns (
			pattern_id  TEXT    PRIMARY KEY,
			user_id     TEXT    NOT NULL,
			type        TEXT    NOT NULL,
			page        TEXT    NOT NULL,
			severity    TEXT    NOT NULL,
			explanation TEXT    NOT NULL,
			detected_at BIGINT  NOT NULL,
			resolved    BOOLEAN NOT NULL DEFAULT FALSE
		)
	`)
	return err
}
