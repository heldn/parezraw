package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubSessionReader struct {
	fn        func(ctx context.Context, rawToken string) (*User, error)
	callCount int
	lastToken string
}

func (s *stubSessionReader) GetSessionUser(ctx context.Context, rawToken string) (*User, error) {
	s.callCount++
	s.lastToken = rawToken
	return s.fn(ctx, rawToken)
}

func TestRateLimiterSweepThrottledAndPrunesExpired(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rl := NewRateLimiter(1, time.Minute)
	rl.now = func() time.Time { return now }

	// Populate >1024 active keys within the first window (1026th call triggers initial sweep).
	for i := 0; i < 1026; i++ {
		key := fmt.Sprintf("k-%d", i)
		if !rl.Allow(key) {
			t.Fatalf("expected initial Allow(%s) to pass", key)
		}
	}
	firstSweepAt := rl.lastSweep
	if firstSweepAt != now {
		t.Fatalf("expected initial sweep timestamp %v, got %v", now, firstSweepAt)
	}

	// Advance 30s (still within 1m window) and add 500 more keys; sweep must remain throttled.
	now = now.Add(30 * time.Second)
	for i := 1026; i < 1526; i++ {
		key := fmt.Sprintf("k-%d", i)
		if !rl.Allow(key) {
			t.Fatalf("expected Allow(%s) to pass", key)
		}
	}
	if rl.lastSweep != firstSweepAt {
		t.Fatalf("expected sweep to be throttled within window: got %v, want %v", rl.lastSweep, firstSweepAt)
	}
	if len(rl.buckets) != 1526 {
		t.Fatalf("expected 1526 active buckets before expiry, got %d", len(rl.buckets))
	}

	// Advance past window (+61s from t0+30s so all 1526 keys expired).
	now = now.Add(61 * time.Second)
	if !rl.Allow("fresh-key") {
		t.Fatal("expected Allow(fresh-key) after window expiry to pass")
	}
	if rl.lastSweep != now {
		t.Fatalf("expected sweep timestamp to update to %v, got %v", now, rl.lastSweep)
	}
	if len(rl.buckets) != 1 {
		t.Fatalf("expected expired buckets to be pruned leaving only fresh-key, got %d buckets", len(rl.buckets))
	}
	if _, ok := rl.buckets["fresh-key"]; !ok {
		t.Fatal("expected fresh-key to remain in buckets after sweep")
	}
}

func TestSessionMiddlewareWithReader(t *testing.T) {
	t.Run("valid_session_attaches_user", func(t *testing.T) {
		expectedUser := &User{ID: 7, Username: "alice", Role: "helper"}
		reader := &stubSessionReader{
			fn: func(_ context.Context, rawToken string) (*User, error) {
				if rawToken != "valid-raw-token" {
					t.Fatalf("unexpected token passed to reader: %q", rawToken)
				}
				return expectedUser, nil
			},
		}

		var gotUser *User
		h := sessionMiddlewareWithReader(reader, true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotUser = UserFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "valid-raw-token"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if gotUser == nil || gotUser.ID != 7 || gotUser.Username != "alice" {
			t.Fatalf("expected user ID 7 in context, got %+v", gotUser)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("expected no Set-Cookie headers on valid session, got %+v", rec.Result().Cookies())
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "missing_or_expired_nil", err: nil},
		{name: "explicit_invalid_session_err", err: ErrInvalidSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &stubSessionReader{
				fn: func(_ context.Context, _ string) (*User, error) {
					return nil, tc.err
				},
			}

			var gotUser *User
			h := sessionMiddlewareWithReader(reader, true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotUser = UserFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "stale-token"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if gotUser != nil {
				t.Fatalf("expected nil user for invalid/expired session, got %+v", gotUser)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != SessionCookieName || cookies[0].MaxAge != -1 || cookies[0].Value != "" || !cookies[0].Secure {
				t.Fatalf("expected cleared secure session cookie, got %+v", cookies)
			}
		})
	}

	t.Run("transient_db_error_preserves_cookie", func(t *testing.T) {
		reader := &stubSessionReader{
			fn: func(_ context.Context, _ string) (*User, error) {
				return nil, errors.New("db connection temporarily unavailable")
			},
		}

		var gotUser *User
		h := sessionMiddlewareWithReader(reader, true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotUser = UserFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "good-token-during-db-blip"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || gotUser != nil {
			t.Fatalf("expected anonymous pass-through on transient error, code=%d user=%+v", rec.Code, gotUser)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Fatalf("expected cookie NOT to be cleared on transient DB error, got %+v", rec.Result().Cookies())
		}
	})

	t.Run("no_cookie_skips_reader", func(t *testing.T) {
		reader := &stubSessionReader{
			fn: func(_ context.Context, _ string) (*User, error) {
				t.Fatal("did not expect reader call without session cookie")
				return nil, nil
			},
		}
		h := sessionMiddlewareWithReader(reader, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if reader.callCount != 0 {
			t.Fatalf("expected 0 reader calls, got %d", reader.callCount)
		}
	})
}

// TestCSRFBodyTooLargeReturns413 verifies that an over-limit request body
// without an X-CSRF-Token header surfaces as 413 (from the MaxBytesReader)
// instead of a misleading 403 CSRF failure. Simulates chunked semantics with
// an unknown Content-Length so maxBodyMiddleware cannot short-circuit early.
func TestCSRFBodyTooLargeReturns413(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	token, err := generateCSRFToken(key)
	if err != nil {
		t.Fatalf("generateCSRFToken: %v", err)
	}

	bigForm := strings.Repeat("a=1&", 20000) + "b=2" // ~80 KB
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(bigForm))
	req.ContentLength = 0 // unknown length, like a chunked upload
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
	req.Body = http.MaxBytesReader(rec, req.Body, 1024)

	handler := CSRFMiddleware(key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not run when the body exceeds the limit")
	}))
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

// TestCSRFSmallBodyStillAccepted is the companion sanity check: a valid token
// cookie with a normal body still passes the middleware after the explicit
// form-parse change.
func TestCSRFSmallBodyStillAccepted(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	token, err := generateCSRFToken(key)
	if err != nil {
		t.Fatalf("generateCSRFToken: %v", err)
	}

	f := "csrf_token=" + token + "&x=1"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(f))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})

	handler := CSRFMiddleware(key)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
