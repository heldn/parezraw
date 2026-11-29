package i18n_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"parezraw/internal/i18n"
	"parezraw/locales"
)

func TestSupportedLocalesAndKeyParity(t *testing.T) {
	wantLocales := []string{"ckb", "kmr", "ar", "fa", "en", "tr"}
	if len(i18n.SupportedLocales) != len(wantLocales) {
		t.Fatalf("SupportedLocales = %v, want %v", i18n.SupportedLocales, wantLocales)
	}
	for i, loc := range wantLocales {
		if i18n.SupportedLocales[i] != loc {
			t.Fatalf("SupportedLocales[%d] = %q, want %q", i, i18n.SupportedLocales[i], loc)
		}
	}

	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("NewBundle() error = %v", err)
	}

	rawCKB, err := locales.FS.ReadFile("ckb.json")
	if err != nil {
		t.Fatalf("read ckb.json: %v", err)
	}
	var ckbMap map[string]string
	if err := json.Unmarshal(rawCKB, &ckbMap); err != nil {
		t.Fatalf("unmarshal ckb.json: %v", err)
	}
	if len(ckbMap) < 50 {
		t.Fatalf("expected comprehensive ckb.json keys, got %d", len(ckbMap))
	}

	for _, loc := range wantLocales {
		raw, err := locales.FS.ReadFile(loc + ".json")
		if err != nil {
			t.Fatalf("read %s.json: %v", loc, err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal %s.json: %v", loc, err)
		}
		for k := range ckbMap {
			val, ok := m[k]
			if !ok || val == "" {
				t.Errorf("locale %q missing or empty translation for key %q", loc, k)
			}
		}
		for k := range m {
			if _, ok := ckbMap[k]; !ok {
				t.Errorf("locale %q has extra key %q missing from ckb.json", loc, k)
			}
		}
		// Ensure Bundle.T returns the locale's own value for every key.
		for k, wantVal := range m {
			if got := bundle.T(loc, k); got != wantVal {
				t.Fatalf("T(%q, %q) = %q, want %q", loc, k, got, wantVal)
			}
		}
	}
}

func TestDirAndFallback(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("NewBundle() error = %v", err)
	}

	dirCases := map[string]string{
		"ckb": "rtl",
		"ar":  "rtl",
		"fa":  "rtl",
		"kmr": "ltr",
		"en":  "ltr",
		"tr":  "ltr",
	}
	for loc, want := range dirCases {
		if got := i18n.Dir(loc); got != want {
			t.Errorf("Dir(%q) = %q, want %q", loc, got, want)
		}
	}

	// Unknown locale falls back to ckb, unknown key falls back to key itself.
	if got, want := bundle.T("xx", "nav.home"), bundle.T("ckb", "nav.home"); got != want || got == "nav.home" {
		t.Fatalf("T(\"xx\", \"nav.home\") = %q, want ckb value %q", got, want)
	}
	if got := bundle.T("en", "nonexistent.key.123"); got != "nonexistent.key.123" {
		t.Fatalf("T(\"en\", unknown) = %q, want key itself", got)
	}
}

func TestMiddlewareRouting(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("NewBundle() error = %v", err)
	}

	tests := []struct {
		reqPath       string
		wantLocale    string
		wantPrefix    string
		wantStripped  string
		wantPathNoLoc string
	}{
		{"/", "ckb", "", "/", "/"},
		{"/search", "ckb", "", "/search", "/search"},
		{"/en", "en", "/en", "/", "/"},
		{"/en/", "en", "/en", "/", "/"},
		{"/en/search", "en", "/en", "/search", "/search"},
		{"/kmr", "kmr", "/kmr", "/", "/"},
		{"/ar/work/test", "ar", "/ar", "/work/test", "/work/test"},
		{"/fa/guide", "fa", "/fa", "/guide", "/guide"},
		{"/tr/about", "tr", "/tr", "/about", "/about"},
		{"/english", "ckb", "", "/english", "/english"},
		{"/static/css/app.css", "ckb", "", "/static/css/app.css", "/static/css/app.css"},
		{"/posters/42.jpg", "ckb", "", "/posters/42.jpg", "/posters/42.jpg"},
		{"/api/search", "ckb", "", "/api/search", "/api/search"},
		{"/healthz", "ckb", "", "/healthz", "/healthz"},
		{"/admin", "ckb", "", "/admin", "/admin"},
		{"/admin/settings", "ckb", "", "/admin/settings", "/admin/settings"},
	}

	for _, tc := range tests {
		t.Run(tc.reqPath, func(t *testing.T) {
			var gotLocale, gotPrefix, gotPathNoLoc, gotDownstreamPath string
			handler := bundle.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotLocale = i18n.LocaleFromContext(r.Context())
				gotPrefix = i18n.LocalePrefix(r.Context())
				gotPathNoLoc = i18n.PathWithoutLocale(r.Context())
				gotDownstreamPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodGet, tc.reqPath, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if gotLocale != tc.wantLocale {
				t.Errorf("LocaleFromContext = %q, want %q", gotLocale, tc.wantLocale)
			}
			if gotPrefix != tc.wantPrefix {
				t.Errorf("LocalePrefix = %q, want %q", gotPrefix, tc.wantPrefix)
			}
			if gotPathNoLoc != tc.wantPathNoLoc {
				t.Errorf("PathWithoutLocale = %q, want %q", gotPathNoLoc, tc.wantPathNoLoc)
			}
			if gotDownstreamPath != tc.wantStripped {
				t.Errorf("downstream r.URL.Path = %q, want %q", gotDownstreamPath, tc.wantStripped)
			}
		})
	}
}
