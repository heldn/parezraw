package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"parezraw/internal/auth"
)

// TestTooLargePageKeepsSessionUser verifies that an oversized request body
// (Content-Length over the route limit) renders the 413 error page through the
// session+CSRF pipeline: the signed-in user stays visible in the header and the
// CSRF meta token is present for the logout form.
func TestTooLargePageKeepsSessionUser(t *testing.T) {
	router, _, _, _, _, authFake, _ := newTestFixtures(t)

	ctx := context.Background()
	u, err := authFake.CreateUser(ctx, "fatsub", "Fat Submitter", "fatsub@example.test", "pw-fat", "helper")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	tok, err := authFake.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	session := &http.Cookie{Name: auth.SessionCookieName, Value: tok}
	csrf := makeCSRFTokenCookie([]byte("0123456789abcdef0123456789abcdef"))

	huge := strings.Repeat("x", 2<<20) // 2 MB > 1 MB default cap
	f := url.Values{"old_password": {"a"}, "new_password": {huge}}
	req := httptest.NewRequest(http.MethodPost, "/account/password", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session)
	req.AddCookie(csrf)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Fat Submitter") {
		t.Error("413 page lost the signed-in user display name")
	}
	// The csrf meta must carry a non-empty token (the logout form posts it).
	const metaPrefix = `name="csrf-token" content="`
	start := strings.Index(body, metaPrefix)
	if start < 0 {
		t.Error("413 page is missing the csrf-token meta entirely")
	} else {
		rest := body[start+len(metaPrefix):]
		if end := strings.Index(rest, `"`); end <= 0 {
			t.Error("413 page csrf-token meta is empty (logout form would fail)")
		}
	}

	// Anonymous users still get a plain logged-out 413 page.
	req2 := httptest.NewRequest(http.MethodPost, "/account/password", strings.NewReader(f.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.AddCookie(csrf)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("anon status = %d, want 413", rec2.Code)
	}
	if strings.Contains(rec2.Body.String(), "Fat Submitter") {
		t.Error("anon 413 page must not show another user's session")
	}
}

// TestAdminLoginRedirectPreservesLocale verifies that an anonymous visitor
// browsing /en/admin is sent to login with next=/en/admin so the post-login
// redirect returns them to the locale they were browsing, not the default.
func TestAdminLoginRedirectPreservesLocale(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	req := httptest.NewRequest(http.MethodGet, "/en/admin", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "/en/login") {
		t.Errorf("Location %q does not target the /en login page", loc)
	}
	if !strings.Contains(loc, "next=%2Fen%2Fadmin") {
		t.Errorf("Location %q drops the locale prefix from next", loc)
	}

	// Default locale (ckb) has no prefix and must stay unprefixed.
	req2 := httptest.NewRequest(http.MethodGet, "/admin", nil)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("ckb status = %d, want 303", rec2.Code)
	}
	if !strings.Contains(rec2.Header().Get("Location"), "next=%2Fadmin") {
		t.Errorf("ckb Location %q should keep unprefixed next", rec2.Header().Get("Location"))
	}
}

// TestLoginDoesNotConsumeSubmitBudget verifies that failed login attempts no
// longer drain the shared SubmitLimiter budget (20/min) shared with register,
// submit, and report: many logins must not 429 subsequent register attempts.
func TestLoginDoesNotConsumeSubmitBudget(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	tok, cookies := fetchCSRF(t, router, "/login")
	for i := 0; i < 20; i++ {
		f := url.Values{"csrf_token": {tok}, "email_or_username": {"nosuchuser"}, "password": {"wrong"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "203.0.113.50:4444"
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("login try %d hit a rate limiter; logins must use only the dedicated login limiters", i+1)
		}
	}

	// The shared submit limiter must still be untouched: with the old behavior
	// the 20 login POSTs would have exhausted its 20/min budget and this
	// register would be rejected as the 21st request.
	tok2, cookies2 := fetchCSRF(t, router, "/register")
	f2 := url.Values{
		"csrf_token":   {tok2},
		"username":     {"freshuser"},
		"display_name": {"Fresh"},
		"email":        {"fresh@example.test"},
		"password":     {"longenough1"},
	}
	req2 := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(f2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.RemoteAddr = "203.0.113.50:4444"
	for _, c := range cookies2 {
		req2.AddCookie(c)
	}
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("register after 15 logins = %d, want 303 (shared budget must be intact)", rec2.Code)
	}
}
