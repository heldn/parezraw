package db_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"parezraw/internal/db"
	"parezraw/migrations"
)

func TestEmbeddedMigrationsExist(t *testing.T) {
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatalf("listing embedded migrations: %v", err)
	}
	if len(files) == 0 || files[0] != "001_init.sql" {
		t.Fatalf("expected 001_init.sql in embedded migrations, got %v", files)
	}
	raw, err := fs.ReadFile(migrations.FS, "001_init.sql")
	if err != nil {
		t.Fatalf("reading 001_init.sql: %v", err)
	}
	sqlText := string(raw)
	for _, required := range []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm",
		"gin_trgm_ops",
		"CHECK (max_level BETWEEN 0 AND 3)",
		"WHERE external_source <> 'manual'",
		"blasphemy", "magic", "sex", "nudity", "lgbt", "shocking",
		"substances", "temptation", "addiction", "pay_to_win", "gambling_mtx",
		"no_music", "no_profanity", "no_romance",
	} {
		if !strings.Contains(sqlText, required) {
			t.Fatalf("001_init.sql missing required clause/flag %q", required)
		}
	}
}

func TestConnectAndMigrate(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping PostgreSQL migration integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	// Verify idempotency when run a second time.
	pool2, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("second ConnectAndMigrate failed: %v", err)
	}
	pool2.Close()

	expectedTables := []string{
		"schema_migrations",
		"works",
		"guide_flags",
		"work_helpers",
		"submissions",
		"reports",
		"users",
		"sessions",
		"app_settings",
		"api_cache",
		"work_reviews",
	}
	for _, tbl := range expectedTables {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1
			)`, tbl).Scan(&exists)
		if err != nil {
			t.Fatalf("checking table %s: %v", tbl, err)
		}
		if !exists {
			t.Fatalf("expected table %q to exist", tbl)
		}
	}

	var pgTrgmCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_extension WHERE extname = 'pg_trgm'`).Scan(&pgTrgmCount); err != nil {
		t.Fatalf("checking pg_trgm extension: %v", err)
	}
	if pgTrgmCount != 1 {
		t.Fatalf("expected pg_trgm extension to be installed, got count=%d", pgTrgmCount)
	}

	var flagCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM guide_flags`).Scan(&flagCount); err != nil {
		t.Fatalf("counting guide_flags: %v", err)
	}
	if flagCount != 14 {
		t.Fatalf("expected 14 seeded guide_flags, got %d", flagCount)
	}

	rows, err := pool.Query(ctx, `SELECT key, labels, descriptions FROM guide_flags`)
	if err != nil {
		t.Fatalf("querying guide_flags: %v", err)
	}
	defer rows.Close()

	locales := []string{"ckb", "kmr", "ar", "fa", "en", "tr"}
	for rows.Next() {
		var key string
		var labelsRaw, descRaw []byte
		if err := rows.Scan(&key, &labelsRaw, &descRaw); err != nil {
			t.Fatalf("scanning guide_flag row: %v", err)
		}
		var labels, descs map[string]string
		if err := json.Unmarshal(labelsRaw, &labels); err != nil {
			t.Fatalf("unmarshaling labels for %s: %v", key, err)
		}
		if err := json.Unmarshal(descRaw, &descs); err != nil {
			t.Fatalf("unmarshaling descriptions for %s: %v", key, err)
		}
		for _, loc := range locales {
			if labels[loc] == "" {
				t.Fatalf("missing label for flag %q locale %q", key, loc)
			}
			if descs[loc] == "" {
				t.Fatalf("missing description for flag %q locale %q", key, loc)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating guide_flags: %v", err)
	}
}
