package ai

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Cache stores AI results in the existing api_cache table so each submission
// is reviewed once (saving free-tier quota) instead of on every page view.
type Cache struct {
	pool *pgxpool.Pool
}

// NewCache returns a Postgres-backed cache; a nil pool yields a no-op cache.
func NewCache(pool *pgxpool.Pool) *Cache { return &Cache{pool: pool} }

// Get returns the cached payload for key if present and unexpired.
func (c *Cache) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if c == nil || c.pool == nil {
		return nil, false, nil
	}
	var raw []byte
	err := c.pool.QueryRow(ctx, `SELECT payload FROM api_cache WHERE cache_key = $1 AND expires_at > NOW()`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// Put upserts payload (valid JSON) under key until expiresAt.
func (c *Cache) Put(ctx context.Context, key string, payload []byte, expiresAt time.Time) error {
	if c == nil || c.pool == nil {
		return nil
	}
	_, err := c.pool.Exec(ctx, `
		INSERT INTO api_cache (cache_key, payload, expires_at)
		VALUES ($1, $2::jsonb, $3)
		ON CONFLICT (cache_key) DO UPDATE SET payload = EXCLUDED.payload, expires_at = EXCLUDED.expires_at
	`, key, payload, expiresAt)
	return err
}
