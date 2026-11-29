package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"parezraw/internal/handlers"
	"parezraw/internal/i18n"
)

func TestBuildAppSmoke(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("i18n.NewBundle: %v", err)
	}

	handler := buildApp(handlers.Deps{
		I18N:      bundle,
		AppSecret: []byte("0123456789abcdef0123456789abcdef"),
		DataDir:   t.TempDir(),
	})

	// Healthcheck
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Fatalf("GET /healthz = %d %q, want 200 \"ok\"", rec.Code, rec.Body.String())
	}

	// Static embedded assets
	for _, p := range []string{"/static/css/app.css", "/static/css/card.css", "/static/js/app.js", "/static/js/card.js"} {
		recS := httptest.NewRecorder()
		handler.ServeHTTP(recS, httptest.NewRequest(http.MethodGet, p, nil))
		if recS.Code != http.StatusOK || recS.Body.Len() == 0 {
			t.Fatalf("GET %s = %d (len %d), want 200 non-empty", p, recS.Code, recS.Body.Len())
		}
	}

	// A rendered page route must be wired even with nil DB deps (locale middleware + templates).
	recR := httptest.NewRecorder()
	handler.ServeHTTP(recR, httptest.NewRequest(http.MethodGet, "/register", nil))
	if recR.Code != http.StatusOK || !strings.Contains(recR.Body.String(), "<form") {
		t.Fatalf("GET /register = %d, want 200 page render", recR.Code)
	}

	// Unauthenticated /admin must be gated (403 Forbidden or 303 SeeOther).
	recA := httptest.NewRecorder()
	handler.ServeHTTP(recA, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if recA.Code != http.StatusForbidden && recA.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin (unauthenticated) = %d, want 403 or 303", recA.Code)
	}
}
