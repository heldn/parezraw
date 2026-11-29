package auth_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"parezraw/internal/auth"
	"parezraw/internal/db"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash1, err := auth.HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !strings.HasPrefix(hash1, "$argon2id$v=19$m=65536,t=2,p=2$") {
		t.Fatalf("unexpected argon2id encoding format: %q", hash1)
	}

	hash2, err := auth.HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("second HashPassword failed: %v", err)
	}
	if hash1 == hash2 {
		t.Fatal("expected random 16-byte salt to produce distinct hashes for identical passwords")
	}

	if !auth.VerifyPassword(hash1, "correct-horse-battery") {
		t.Fatal("expected VerifyPassword to return true for matching password")
	}
	if auth.VerifyPassword(hash1, "wrong-password") {
		t.Fatal("expected VerifyPassword to return false for wrong password")
	}
	if auth.VerifyPassword(hash1, "") {
		t.Fatal("expected VerifyPassword to return false for empty password")
	}
	if auth.VerifyPassword("not-a-valid-phc-hash", "correct-horse-battery") {
		t.Fatal("expected VerifyPassword to return false for malformed hash")
	}
	if _, err := auth.HashPassword(""); err == nil {
		t.Fatal("expected HashPassword to reject empty password")
	}
}

func TestNormalizeUsername(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"Alice", "alice"},
		{"  Helper_One.2-3  ", "helper_one.2-3"},
		{"abc", "abc"},
		{strings.Repeat("a", 32), strings.Repeat("a", 32)},
	}
	for _, tc := range validCases {
		got, err := auth.NormalizeUsername(tc.in)
		if err != nil {
			t.Fatalf("NormalizeUsername(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeUsername(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"   ",
		"ab",
		strings.Repeat("a", 33),
		"alice@example.com",
		"has space",
		"bad/slash",
		"کوردی",
	}
	for _, raw := range invalidCases {
		if got, err := auth.NormalizeUsername(raw); err == nil {
			t.Fatalf("NormalizeUsername(%q) expected error, got %q", raw, got)
		}
	}

	// CreateUser must reject invalid usernames before touching DB.
	store := auth.NewStore(nil)
	if _, err := store.CreateUser(context.Background(), "alice@example.com", "Alice", "alice@example.com", "secret123", "helper"); err == nil {
		t.Fatal("expected CreateUser to reject username containing @")
	}
}

func TestRateLimiterBlocksBurstAndResetsAfterWindow(t *testing.T) {
	rl := auth.NewRateLimiter(2, 60*time.Millisecond)

	if !rl.Allow("1.2.3.4") {
		t.Fatal("expected 1st request to be allowed")
	}
	if !rl.Allow("1.2.3.4") {
		t.Fatal("expected 2nd request to be allowed")
	}
	if rl.Allow("1.2.3.4") {
		t.Fatal("expected 3rd request within window to be blocked")
	}
	if rl.Allow("1.2.3.4") {
		t.Fatal("expected 4th request within window to be blocked")
	}

	// Separate key must have an independent quota.
	if !rl.Allow("5.6.7.8") {
		t.Fatal("expected different IP to be allowed")
	}

	time.Sleep(90 * time.Millisecond)

	if !rl.Allow("1.2.3.4") {
		t.Fatal("expected rate limiter to reset after window elapsed")
	}

	zeroRL := auth.NewRateLimiter(0, time.Minute)
	if zeroRL.Allow("1.2.3.4") {
		t.Fatal("expected zero-limit rate limiter to block requests")
	}
}

func TestCSRFMiddleware(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")

	var capturedToken string
	var postCalled bool
	handler := auth.CSRFMiddleware(secret)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedToken = auth.CSRFToken(r.Context())
		if r.Method == http.MethodPost {
			postCalled = true
		}
		w.WriteHeader(http.StatusOK)
	}))

	// 1. GET issues CSRF cookie and populates context token.
	getReq := httptest.NewRequest(http.MethodGet, "/submit", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)

	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", getRec.Code)
	}
	if capturedToken == "" {
		t.Fatal("expected CSRFToken in context on GET")
	}
	var csrfCookie *http.Cookie
	for _, c := range getRec.Result().Cookies() {
		if c.Name == auth.CSRFCookieName {
			csrfCookie = c
			break
		}
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("expected CSRF cookie to be set on GET")
	}
	if csrfCookie.Value != capturedToken {
		t.Fatalf("cookie value %q != context token %q", csrfCookie.Value, capturedToken)
	}

	// 2. Subsequent GET with valid cookie reuses existing token.
	getReq2 := httptest.NewRequest(http.MethodGet, "/submit", nil)
	getReq2.AddCookie(csrfCookie)
	getRec2 := httptest.NewRecorder()
	capturedToken = ""
	handler.ServeHTTP(getRec2, getReq2)
	if capturedToken != csrfCookie.Value {
		t.Fatalf("expected GET to reuse valid CSRF cookie %q, got %q", csrfCookie.Value, capturedToken)
	}

	// 3. POST without cookie/token -> 403.
	postCalled = false
	postNoToken := httptest.NewRequest(http.MethodPost, "/submit", nil)
	recNoToken := httptest.NewRecorder()
	handler.ServeHTTP(recNoToken, postNoToken)
	if recNoToken.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", recNoToken.Code)
	}
	if postCalled {
		t.Fatal("expected downstream handler not to run on missing CSRF")
	}

	// 4. POST with cookie but missing token -> 403.
	postMissingField := httptest.NewRequest(http.MethodPost, "/submit", nil)
	postMissingField.AddCookie(csrfCookie)
	recMissingField := httptest.NewRecorder()
	handler.ServeHTTP(recMissingField, postMissingField)
	if recMissingField.Code != http.StatusForbidden {
		t.Fatalf("POST with cookie only status = %d, want 403", recMissingField.Code)
	}

	// 5. POST with cookie and mismatched token -> 403.
	formWrong := url.Values{auth.CSRFFormField: {"wrong-token"}}
	postWrong := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formWrong.Encode()))
	postWrong.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postWrong.AddCookie(csrfCookie)
	recWrong := httptest.NewRecorder()
	handler.ServeHTTP(recWrong, postWrong)
	if recWrong.Code != http.StatusForbidden {
		t.Fatalf("POST with mismatched CSRF token status = %d, want 403", recWrong.Code)
	}

	// 6. POST with forged/unsigned double-submit cookie+token -> 403.
	formForged := url.Values{auth.CSRFFormField: {"forged.unsigned"}}
	postForged := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formForged.Encode()))
	postForged.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postForged.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "forged.unsigned"})
	recForged := httptest.NewRecorder()
	handler.ServeHTTP(recForged, postForged)
	if recForged.Code != http.StatusForbidden {
		t.Fatalf("POST with forged CSRF token status = %d, want 403", recForged.Code)
	}

	// 6b. POST with CSRF token passed only in URL query string -> 403.
	postQueryOnly := httptest.NewRequest(http.MethodPost, "/submit?"+auth.CSRFFormField+"="+url.QueryEscape(csrfCookie.Value), nil)
	postQueryOnly.AddCookie(csrfCookie)
	recQueryOnly := httptest.NewRecorder()
	handler.ServeHTTP(recQueryOnly, postQueryOnly)
	if recQueryOnly.Code != http.StatusForbidden {
		t.Fatalf("POST with CSRF token in query string only status = %d, want 403", recQueryOnly.Code)
	}

	// 7. POST with valid cookie + matching form token -> 200.
	postCalled = false
	formValid := url.Values{auth.CSRFFormField: {csrfCookie.Value}}
	postValid := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formValid.Encode()))
	postValid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postValid.AddCookie(csrfCookie)
	recValid := httptest.NewRecorder()
	handler.ServeHTTP(recValid, postValid)
	if recValid.Code != http.StatusOK || !postCalled {
		t.Fatalf("POST with valid form CSRF token failed: status=%d postCalled=%v", recValid.Code, postCalled)
	}

	// 8. POST with valid cookie + matching X-CSRF-Token header -> 200.
	postCalled = false
	postHeader := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(`{"ok":true}`))
	postHeader.Header.Set("Content-Type", "application/json")
	postHeader.Header.Set(auth.CSRFHeaderName, csrfCookie.Value)
	postHeader.AddCookie(csrfCookie)
	recHeader := httptest.NewRecorder()
	handler.ServeHTTP(recHeader, postHeader)
	if recHeader.Code != http.StatusOK || !postCalled {
		t.Fatalf("POST with valid header CSRF token failed: status=%d postCalled=%v", recHeader.Code, postCalled)
	}
}

func TestRequireUserAndRequireAdmin(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	userGate := auth.RequireUser(okHandler)
	adminGate := auth.RequireAdmin(okHandler)

	// Unauthenticated -> RequireUser gives 401, RequireAdmin gives 403.
	recUserNil := httptest.NewRecorder()
	userGate.ServeHTTP(recUserNil, httptest.NewRequest(http.MethodGet, "/profile", nil))
	if recUserNil.Code != http.StatusUnauthorized {
		t.Fatalf("RequireUser(nil) status = %d, want 401", recUserNil.Code)
	}

	recAdminNil := httptest.NewRecorder()
	adminGate.ServeHTTP(recAdminNil, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if recAdminNil.Code != http.StatusForbidden {
		t.Fatalf("RequireAdmin(nil) status = %d, want 403", recAdminNil.Code)
	}

	// Helper user -> RequireUser passes, RequireAdmin gives 403.
	helper := &auth.User{ID: 10, Username: "helper1", Role: "helper"}

	reqHelperUser := httptest.NewRequest(http.MethodGet, "/profile", nil)
	reqHelperUser = reqHelperUser.WithContext(auth.ContextWithUser(reqHelperUser.Context(), helper))
	recHelperUser := httptest.NewRecorder()
	userGate.ServeHTTP(recHelperUser, reqHelperUser)
	if recHelperUser.Code != http.StatusOK {
		t.Fatalf("RequireUser(helper) status = %d, want 200", recHelperUser.Code)
	}

	reqHelperAdmin := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqHelperAdmin = reqHelperAdmin.WithContext(auth.ContextWithUser(reqHelperAdmin.Context(), helper))
	recHelperAdmin := httptest.NewRecorder()
	adminGate.ServeHTTP(recHelperAdmin, reqHelperAdmin)
	if recHelperAdmin.Code != http.StatusForbidden {
		t.Fatalf("RequireAdmin(helper) status = %d, want 403", recHelperAdmin.Code)
	}

	// Admin user -> RequireAdmin passes.
	admin := &auth.User{ID: 1, Username: "admin1", Role: "admin"}
	reqAdmin := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqAdmin = reqAdmin.WithContext(auth.ContextWithUser(reqAdmin.Context(), admin))
	recAdmin := httptest.NewRecorder()
	adminGate.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("RequireAdmin(admin) status = %d, want 200", recAdmin.Code)
	}
}

func TestSessionMiddlewareNilStorePassThrough(t *testing.T) {
	var seenUser *auth.User
	h := auth.SessionMiddleware(nil, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUser = auth.UserFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || seenUser != nil {
		t.Fatalf("expected anonymous pass-through, code=%d user=%v", rec.Code, seenUser)
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	rec := httptest.NewRecorder()
	auth.SetSessionCookie(rec, "tok-123", 2*time.Hour, true)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != auth.SessionCookieName || c.Value != "tok-123" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("unexpected session cookie attributes: %+v", c)
	}

	clearRec := httptest.NewRecorder()
	auth.ClearSessionCookie(clearRec, true)
	cleared := clearRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge != -1 || cleared[0].Value != "" || !cleared[0].HttpOnly || !cleared[0].Secure {
		t.Fatalf("unexpected cleared cookie: %+v", cleared)
	}
}

func TestAuthStorePostgresLifecycle(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping auth Postgres lifecycle test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	store := auth.NewStore(pool)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	username := "helper_" + suffix
	email := "helper_" + suffix + "@example.com"

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE email = $1`, email)
	})

	created, err := store.CreateUser(ctx, username, "Helper One", email, "s3cr3t-pass", "helper")
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	if created.ID == 0 || created.Username != username || created.Role != "helper" {
		t.Fatalf("unexpected created user: %+v", created)
	}

	if _, err := store.Authenticate(ctx, email, "wrong-pass"); err == nil {
		t.Fatal("expected wrong password to fail authentication")
	}

	authedByEmail, err := store.Authenticate(ctx, email, "s3cr3t-pass")
	if err != nil {
		t.Fatalf("Authenticate by email failed: %v", err)
	}
	if authedByEmail.ID != created.ID {
		t.Fatalf("want user ID %d, got %d", created.ID, authedByEmail.ID)
	}

	authedByUsername, err := store.Authenticate(ctx, username, "s3cr3t-pass")
	if err != nil {
		t.Fatalf("Authenticate by username failed: %v", err)
	}
	if authedByUsername.ID != created.ID {
		t.Fatalf("want user ID %d, got %d", created.ID, authedByUsername.ID)
	}

	rawToken, err := store.CreateSession(ctx, created.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if rawToken == "" {
		t.Fatal("expected non-empty session token")
	}

	sessUser, err := store.GetSessionUser(ctx, rawToken)
	if err != nil {
		t.Fatalf("GetSessionUser failed: %v", err)
	}
	if sessUser == nil || sessUser.ID != created.ID {
		t.Fatalf("expected session user %d, got %+v", created.ID, sessUser)
	}

	if err := store.DeleteSession(ctx, rawToken); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}

	afterDelete, err := store.GetSessionUser(ctx, rawToken)
	if err != nil {
		t.Fatalf("GetSessionUser after delete failed: %v", err)
	}
	if afterDelete != nil {
		t.Fatalf("expected nil user after DeleteSession, got %+v", afterDelete)
	}

	// EnsureInitialAdmin should create or retain an admin idempotently.
	adminEmail := "admin_" + suffix + "@example.com"
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE email = $1`, adminEmail)
	})
	if err := store.EnsureInitialAdmin(ctx, adminEmail, "admin-pass-123"); err != nil {
		t.Fatalf("EnsureInitialAdmin failed: %v", err)
	}
	if err := store.EnsureInitialAdmin(ctx, adminEmail, "admin-pass-123"); err != nil {
		t.Fatalf("second EnsureInitialAdmin failed: %v", err)
	}
}
