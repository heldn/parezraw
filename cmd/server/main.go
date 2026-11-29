// Command server is the Parezraw production entrypoint: it wires the database,
// stores, localization, and the HTTP router with graceful shutdown.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"parezraw/internal/ai"
	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/config"
	"parezraw/internal/db"
	"parezraw/internal/handlers"
	"parezraw/internal/i18n"
	"parezraw/internal/media"
	"parezraw/internal/metadata"
	"parezraw/internal/moderation"
	"parezraw/internal/settings"
	"parezraw/internal/signals"

	"github.com/jackc/pgx/v5/pgxpool"
)

// buildStamp is injected at Docker build time (-X main.buildStamp=...) and used
// to cache-bust static asset URLs so Cloudflare/browsers fetch fresh CSS/JS
// after every deploy. Falls back to "dev" for local runs.
var buildStamp = ""

// buildApp assembles the full HTTP router from wired dependencies.
func buildApp(deps handlers.Deps) http.Handler {
	return handlers.NewRouter(deps)
}

// newDeps connects to PostgreSQL, runs migrations, and constructs every store
// the router consumes, returning the pool so main can close it on shutdown.
func newDeps(ctx context.Context, cfg config.Config) (handlers.Deps, *pgxpool.Pool, error) {
	pool, err := db.ConnectAndMigrate(ctx, cfg.DatabaseURL)
	if err != nil {
		return handlers.Deps{}, nil, fmt.Errorf("connect to database: %w", err)
	}

	authStore := auth.NewStore(pool)
	settingsStore, err := settings.NewStore(pool, cfg.AppSecret)
	if err != nil {
		pool.Close()
		return handlers.Deps{}, nil, fmt.Errorf("settings store: %w", err)
	}
	bundle, err := i18n.NewBundle()
	if err != nil {
		pool.Close()
		return handlers.Deps{}, nil, fmt.Errorf("i18n bundle: %w", err)
	}

	assetVersion := buildStamp
	if assetVersion == "" {
		// Unique per process so local re-runs never serve stale cached assets.
		assetVersion = "dev-" + time.Now().UTC().Format("20060102150405")
	}

	return handlers.Deps{
		Auth:          authStore,
		AuthStore:     authStore,
		Settings:      settingsStore,
		I18N:          bundle,
		Catalog:       catalog.NewRepo(pool),
		Moderation:    moderation.NewRepo(pool),
		Metadata:      metadata.NewClient(pool, settingsStore),
		Posters:       media.NewPosterStore(cfg.DataDir),
		AI:            ai.NewClient(settingsStore),
		AICache:       ai.NewCache(pool),
		Signals:       signals.NewClient(settingsStore, ai.NewCache(pool)),
		DataDir:       cfg.DataDir,
		AppSecret:     cfg.AppSecret,
		CookieSecure:  cfg.Env == "production",
		SubmitLimiter: auth.NewRateLimiter(20, time.Minute),
		LookupLimiter: auth.NewRateLimiter(30, time.Minute),
		// 10 tries / 5 min per IP, 10 tries / 15 min per account.
		LoginLimiter:        auth.NewRateLimiter(10, 5*time.Minute),
		LoginAccountLimiter: auth.NewRateLimiter(10, 15*time.Minute),
		BasePath:            cfg.BasePath,
		AssetVersion:        assetVersion,
	}, pool, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	deps, pool, err := newDeps(ctx, cfg)
	if err != nil {
		log.Fatalf("wiring: %v", err)
	}
	defer pool.Close()

	// Scope session/CSRF cookies to the mount path when served under a subdirectory.
	if cfg.BasePath != "" {
		auth.CookiePath = cfg.BasePath
	}

	if cfg.AdminEmail != "" && cfg.AdminPassword != "" {
		if err := deps.AuthStore.EnsureInitialAdmin(ctx, cfg.AdminEmail, cfg.AdminPassword); err != nil {
			log.Fatalf("initial admin: %v", err)
		}
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           buildApp(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// One-time background pass: shrink posters cached before the 400px/q78 change.
	if ps, ok := deps.Posters.(*media.PosterStore); ok {
		go func() {
			n, saved, err := ps.ShrinkExisting(ctx)
			if err != nil {
				log.Printf("poster shrink: %v (changed %d)", err, n)
				return
			}
			if n > 0 {
				log.Printf("poster shrink: re-encoded %d posters, saved %d KB", n, saved/1024)
			}
		}()
	}

	go func() {
		log.Printf("parezraw listening on :%s (env=%s)", cfg.Port, cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown: %v", err)
	}
}
