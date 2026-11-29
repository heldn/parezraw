package config_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"parezraw/internal/config"
)

func TestLoadConfigRejectsShortAppSecret(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/parezraw")
	t.Setenv("APP_SECRET", "short")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected error for short APP_SECRET")
	}
}

func TestLoadConfigRejectsMissingDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("APP_SECRET", strings.Repeat("ab", 32))

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected error for missing DATABASE_URL")
	}
}

func TestLoadConfigValidHexOrRawSecret(t *testing.T) {
	hexSecret := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/parezraw")
	t.Setenv("APP_SECRET", hexSecret)
	t.Setenv("PORT", "")
	t.Setenv("DATA_DIR", "")
	t.Setenv("ENV", "")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("unexpected error loading hex secret config: %v", err)
	}
	if cfg.Port != "8080" {
		t.Fatalf("want default Port=8080, got %q", cfg.Port)
	}
	if cfg.DataDir != "./data" {
		t.Fatalf("want default DataDir=./data, got %q", cfg.DataDir)
	}
	if len(cfg.AppSecret) != 32 {
		t.Fatalf("want 32-byte AppSecret, got %d", len(cfg.AppSecret))
	}
	if cfg.Env != "development" {
		t.Fatalf("want default Env=development, got %q", cfg.Env)
	}

	rawBytes := []byte("0123456789abcdef0123456789abcdef")
	t.Setenv("APP_SECRET", base64.StdEncoding.EncodeToString(rawBytes))
	t.Setenv("PORT", "9090")
	t.Setenv("DATA_DIR", "/var/lib/parezraw")
	t.Setenv("ADMIN_EMAIL", "admin@parezraw.org")
	t.Setenv("ADMIN_PASSWORD", "supersecretpass")
	t.Setenv("ENV", "production")

	cfg2, err := config.Load()
	if err != nil {
		t.Fatalf("unexpected error loading base64 secret config: %v", err)
	}
	if len(cfg2.AppSecret) != 32 {
		t.Fatalf("want 32-byte AppSecret for base64, got %d", len(cfg2.AppSecret))
	}
	if cfg2.Port != "9090" || cfg2.DataDir != "/var/lib/parezraw" || cfg2.AdminEmail != "admin@parezraw.org" || cfg2.AdminPassword != "supersecretpass" || cfg2.Env != "production" {
		t.Fatalf("unexpected config overrides: %+v", cfg2)
	}
}
