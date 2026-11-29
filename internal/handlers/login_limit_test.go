package handlers_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"parezraw/internal/auth"
	"parezraw/internal/handlers"
	"parezraw/internal/i18n"
)

func TestLoginRateLimits(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("i18n.NewBundle: %v", err)
	}
	newRouter := func(ipLimit, accountLimit int) http.Handler {
		return handlers.NewRouter(handlers.Deps{
			Auth:                newFakeAuth(),
			Settings:            &fakeSettings{values: map[string]string{}},
			I18N:                bundle,
			Catalog:             &fakeCatalog{},
			Moderation:          &fakeModeration{},
			Metadata:            &fakeMetadata{},
			Posters:             fakePosters{},
			DataDir:             t.TempDir(),
			AppSecret:           []byte("0123456789abcdef0123456789abcdef"),
			LoginLimiter:        auth.NewRateLimiter(ipLimit, time.Minute),
			LoginAccountLimiter: auth.NewRateLimiter(accountLimit, time.Minute),
		})
	}
	try := func(router http.Handler, ip, ident string) int {
		tok, cookies := fetchCSRF(t, router, "/login")
		f := url.Values{"csrf_token": {tok}, "email_or_username": {ident}, "password": {"wrong"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = ip + ":1234"
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	// Per IP: 2 allowed, the 3rd from the same IP is refused; another IP still works.
	r1 := newRouter(2, 100)
	for i, want := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusTooManyRequests} {
		if got := try(r1, "203.0.113.7", fmt.Sprintf("user%d", i)); got != want {
			t.Fatalf("ip limit try %d = %d, want %d", i+1, got, want)
		}
	}
	if got := try(r1, "203.0.113.8", "other"); got != http.StatusUnauthorized {
		t.Fatalf("different IP = %d, want 401", got)
	}

	// Per account: guessing one account from many IPs is refused too (case-insensitive).
	r2 := newRouter(100, 2)
	for i, ident := range []string{"admin", "ADMIN", "Admin"} {
		want := http.StatusUnauthorized
		if i == 2 {
			want = http.StatusTooManyRequests
		}
		if got := try(r2, fmt.Sprintf("198.51.100.%d", i+1), ident); got != want {
			t.Fatalf("account limit try %d = %d, want %d", i+1, got, want)
		}
	}
}
