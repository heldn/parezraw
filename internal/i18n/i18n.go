package i18n

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"parezraw/locales"
)

const defaultLocale = "ckb"

// SupportedLocales lists all enabled UI locales in display order.
var SupportedLocales = []string{"ckb", "kmr", "ar", "fa", "en", "tr"}

var nonDefaultPrefixLocales = []string{"kmr", "ar", "fa", "en", "tr"}

type contextKey int

const (
	localeContextKey contextKey = iota + 1
	prefixContextKey
	pathWithoutLocaleContextKey
)

// Bundle holds embedded UI translation tables for all supported locales.
type Bundle struct {
	messages map[string]map[string]string
}

// NewBundle loads all locale JSON files embedded in parezraw/locales.
func NewBundle() (*Bundle, error) {
	messages := make(map[string]map[string]string, len(SupportedLocales))
	for _, loc := range SupportedLocales {
		raw, err := locales.FS.ReadFile(loc + ".json")
		if err != nil {
			return nil, fmt.Errorf("read locale %s: %w", loc, err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse locale %s: %w", loc, err)
		}
		messages[loc] = m
	}
	return &Bundle{messages: messages}, nil
}

// T resolves a translation key for locale with fallback: locale -> ckb -> en -> key.
func (b *Bundle) T(locale, key string) string {
	for _, candidate := range []string{locale, defaultLocale, "en"} {
		if m, ok := b.messages[candidate]; ok {
			if val, exists := m[key]; exists && val != "" {
				return val
			}
		}
	}
	return key
}

// Dir returns the text direction ("rtl" or "ltr") for the given locale.
func Dir(locale string) string {
	switch locale {
	case "kmr", "en", "tr":
		return "ltr"
	case "ckb", "ar", "fa":
		return "rtl"
	default:
		return "rtl"
	}
}

// Middleware resolves the URL locale prefix, strips it for downstream routing,
// and stores locale, prefix, and stripped path in the request context.
func (b *Bundle) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "" {
			path = "/"
		}

		locale := defaultLocale
		prefix := ""
		stripped := path

		if !isSystemPath(path) {
			if loc, rest, matched := matchLocalePrefix(path); matched {
				locale = loc
				prefix = "/" + loc
				stripped = rest
			}
		}

		ctx := context.WithValue(r.Context(), localeContextKey, locale)
		ctx = context.WithValue(ctx, prefixContextKey, prefix)
		ctx = context.WithValue(ctx, pathWithoutLocaleContextKey, stripped)

		r2 := r.Clone(ctx)
		r2.URL.Path = stripped
		r2.URL.RawPath = ""
		next.ServeHTTP(w, r2)
	})
}

func isSystemPath(path string) bool {
	if path == "/healthz" || path == "/admin" {
		return true
	}
	for _, p := range []string{"/static/", "/posters/", "/api/", "/admin/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

func matchLocalePrefix(path string) (locale, stripped string, ok bool) {
	for _, loc := range nonDefaultPrefixLocales {
		seg := "/" + loc
		if path == seg {
			return loc, "/", true
		}
		if strings.HasPrefix(path, seg+"/") {
			rest := path[len(seg):]
			if rest == "" {
				rest = "/"
			}
			return loc, rest, true
		}
	}
	return "", "", false
}

// LocaleFromContext returns the active locale from ctx, defaulting to "ckb".
func LocaleFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(localeContextKey).(string); ok && v != "" {
		return v
	}
	return defaultLocale
}

// LocalePrefix returns the URL prefix ("" for ckb, "/en" for en, etc.) from ctx.
func LocalePrefix(ctx context.Context) string {
	if v, ok := ctx.Value(prefixContextKey).(string); ok {
		return v
	}
	return ""
}

// PathWithoutLocale returns the request path with any locale prefix stripped.
func PathWithoutLocale(ctx context.Context) string {
	if v, ok := ctx.Value(pathWithoutLocaleContextKey).(string); ok && v != "" {
		return v
	}
	return "/"
}
