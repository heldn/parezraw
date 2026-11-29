package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Config holds runtime application configuration loaded from environment variables.
type Config struct {
	Port          string
	DatabaseURL   string
	AppSecret     []byte
	DataDir       string
	AdminEmail    string
	AdminPassword string
	Env           string
	// BasePath is the URL path prefix the app is served under (e.g. "/parezraw"
	// when mounted at kurdolphin.com/parezraw). Empty means served at the root.
	BasePath string
}

// Load reads and validates configuration from environment variables.
func Load() (Config, error) {
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	rawSecret := strings.TrimSpace(os.Getenv("APP_SECRET"))
	secret, err := parseAppSecret(rawSecret)
	if err != nil {
		return Config{}, err
	}

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}

	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" {
		dataDir = "./data"
	}

	env := strings.TrimSpace(os.Getenv("ENV"))
	if env == "" {
		env = "development"
	}

	basePath := normalizeBasePath(os.Getenv("BASE_PATH"))

	return Config{
		Port:          port,
		DatabaseURL:   dbURL,
		AppSecret:     secret,
		DataDir:       dataDir,
		AdminEmail:    strings.TrimSpace(os.Getenv("ADMIN_EMAIL")),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
		Env:           env,
		BasePath:      basePath,
	}, nil
}

// normalizeBasePath validates and canonicalizes BASE_PATH: it must be empty or a
// rooted path without a trailing slash (e.g. "/parezraw").
func normalizeBasePath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" || p == "/" {
		return ""
	}
	if strings.ContainsAny(p, " \t\r\n\\") {
		return ""
	}
	return p
}

func parseAppSecret(raw string) ([]byte, error) {
	if raw == "" {
		return nil, errors.New("APP_SECRET is required")
	}

	if len(raw) == 64 {
		if b, err := hex.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
	}

	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(raw); err == nil && len(b) == 32 {
			return b, nil
		}
	}

	if len(raw) == 32 {
		return []byte(raw), nil
	}

	return nil, fmt.Errorf("APP_SECRET must decode to 32 bytes (64-char hex, base64, or 32-byte raw string)")
}
