package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

const (
	// SessionCookieName is the HTTP cookie holding the raw session token.
	SessionCookieName = "parezraw_session"
	// CSRFCookieName is the HTTP cookie holding the signed CSRF token.
	CSRFCookieName = "parezraw_csrf"
	// CSRFFormField is the HTML form field name checked by CSRFMiddleware.
	CSRFFormField = "csrf_token"
	// CSRFHeaderName is the HTTP request header checked by CSRFMiddleware.
	CSRFHeaderName = "X-CSRF-Token"

	argonMemory  uint32 = 64 * 1024
	argonTime    uint32 = 2
	argonThreads uint8  = 2
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16
	sessionBytes        = 32
	csrfNonceLen        = 24
)

// CookiePath is the Path attribute for session/CSRF cookies. When the app is
// mounted under a base path (e.g. "/parezraw") main sets this to that path so
// the cookies are scoped away from other apps on the same host. It must be
// assigned before the server starts handling requests.
var CookiePath = "/"

var (
	// ErrInvalidCredentials is returned when authentication fails due to bad credentials.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrInvalidUsername is returned when a username fails normalization/validation rules.
	ErrInvalidUsername = errors.New("username must be 3-32 characters using a-z, 0-9, _, ., or -")
	// ErrInvalidSession is returned when a session token is invalid or expired.
	ErrInvalidSession = errors.New("invalid or expired session")
	// ErrUserExists is returned when creating a user conflicts with an existing username or email.
	ErrUserExists = errors.New("user already exists")

	// Precomputed dummy hash used to equalize work when an email/username does not exist.
	dummyPasswordHash = "$argon2id$v=19$m=65536,t=2,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// NormalizeUsername trims and lowercases raw and enforces [a-z0-9_.-]{3,32}
// so usernames are case-unique and cannot contain '@' or whitespace.
func NormalizeUsername(raw string) (string, error) {
	u := strings.ToLower(strings.TrimSpace(raw))
	if len(u) < 3 || len(u) > 32 {
		return "", ErrInvalidUsername
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '_' && c != '.' && c != '-' {
			return "", ErrInvalidUsername
		}
	}
	return u, nil
}

type contextKey int

const (
	userContextKey contextKey = iota + 1
	csrfContextKey
)

// User represents an authenticated helper or admin account.
type User struct {
	ID            int64
	Username      string
	DisplayName   string
	Email         string
	Bio           string
	Role          string
	ApprovedCount int
}

// HashPassword hashes a plaintext password with Argon2id and a random 16-byte salt.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("password cannot be empty")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generating password salt: %w", err)
	}
	digest := argon2.IDKey([]byte(plain), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemory,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(digest),
	), nil
}

// VerifyPassword verifies a plaintext password against a PHC-encoded Argon2id hash in constant time.
func VerifyPassword(hash, plain string) bool {
	if hash == "" || plain == "" {
		return false
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false
	}
	if !strings.HasPrefix(parts[2], "v=") {
		return false
	}
	version, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil || version != argon2.Version {
		return false
	}

	mem, iter, threads, ok := parseArgonParams(parts[3])
	if !ok {
		return false
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) == 0 {
		return false
	}

	actual := argon2.IDKey([]byte(plain), salt, iter, mem, threads, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func parseArgonParams(spec string) (mem, iter uint32, threads uint8, ok bool) {
	var parsedM, parsedT, parsedP uint64
	var seenM, seenT, seenP bool
	for _, kv := range strings.Split(spec, ",") {
		k, v, found := strings.Cut(kv, "=")
		if !found {
			return 0, 0, 0, false
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return 0, 0, 0, false
		}
		switch k {
		case "m":
			parsedM, seenM = n, true
		case "t":
			parsedT, seenT = n, true
		case "p":
			parsedP, seenP = n, true
		default:
			return 0, 0, 0, false
		}
	}
	if !seenM || !seenT || !seenP || parsedM == 0 || parsedM > 1024*1024 || parsedT == 0 || parsedT > 64 || parsedP == 0 || parsedP > 255 {
		return 0, 0, 0, false
	}
	return uint32(parsedM), uint32(parsedT), uint8(parsedP), true
}

// Store manages user accounts and sessions backed by PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a PostgreSQL-backed auth Store.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func (s *Store) ensurePool() error {
	if s == nil || s.pool == nil {
		return errors.New("auth store requires a database pool")
	}
	return nil
}

// CreateUser inserts a new helper, moderator or admin user with an Argon2id password hash.
func (s *Store) CreateUser(ctx context.Context, username, displayName, email, password, role string) (*User, error) {
	normUsername, err := NormalizeUsername(username)
	if err != nil {
		return nil, err
	}
	displayName = strings.TrimSpace(displayName)
	email = strings.ToLower(strings.TrimSpace(email))
	if role == "" {
		role = "helper"
	}
	if email == "" || !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n") || password == "" {
		return nil, errors.New("valid email and password are required")
	}
	if role != "helper" && role != "moderator" && role != "admin" {
		return nil, fmt.Errorf("invalid role %q", role)
	}
	if err := s.ensurePool(); err != nil {
		return nil, err
	}

	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}

	var u User
	err = s.pool.QueryRow(ctx, `
		INSERT INTO users (username, display_name, email, password_hash, role)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, username, display_name, email, bio, role, approved_count
	`, normUsername, displayName, email, hash, role).Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Bio, &u.Role, &u.ApprovedCount,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, fmt.Errorf("%w: %v", ErrUserExists, err)
		}
		return nil, fmt.Errorf("creating user: %w", err)
	}
	return &u, nil
}

// Authenticate verifies a user by email or username and password.
func (s *Store) Authenticate(ctx context.Context, emailOrUsername, password string) (*User, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	ident := strings.ToLower(strings.TrimSpace(emailOrUsername))
	if ident == "" || password == "" {
		return nil, ErrInvalidCredentials
	}

	var u User
	var hash string
	err := s.pool.QueryRow(ctx, `
		SELECT id, username, display_name, email, bio, password_hash, role, approved_count
		FROM users
		WHERE LOWER(email) = $1 OR LOWER(username) = $1
		ORDER BY id ASC
		LIMIT 1
	`, ident).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Bio, &hash, &u.Role, &u.ApprovedCount)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = VerifyPassword(dummyPasswordHash, password)
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("querying user for authentication: %w", err)
	}
	if !VerifyPassword(hash, password) {
		return nil, ErrInvalidCredentials
	}
	return &u, nil
}

// CreateSession generates a random session token, stores its SHA-256 hash, and returns the raw token.
func (s *Store) CreateSession(ctx context.Context, userID int64, ttl time.Duration) (string, error) {
	if err := s.ensurePool(); err != nil {
		return "", err
	}
	if userID <= 0 {
		return "", errors.New("userID must be positive")
	}
	if ttl <= 0 {
		return "", errors.New("session ttl must be positive")
	}

	buf := make([]byte, sessionBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating session token: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(buf)
	tokenHash := hashSessionToken(rawToken)
	expiresAt := time.Now().UTC().Add(ttl)

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (id, user_id, expires_at)
		VALUES ($1, $2, $3)
	`, tokenHash, userID, expiresAt); err != nil {
		return "", fmt.Errorf("storing session: %w", err)
	}
	return rawToken, nil
}

// GetSessionUser resolves an active (unexpired) session token to its User, returning nil if absent or expired.
func (s *Store) GetSessionUser(ctx context.Context, rawToken string) (*User, error) {
	if err := s.ensurePool(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rawToken) == "" {
		return nil, nil
	}

	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.username, u.display_name, u.email, u.bio, u.role, u.approved_count
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.id = $1 AND s.expires_at > NOW()
	`, hashSessionToken(rawToken)).Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email, &u.Bio, &u.Role, &u.ApprovedCount,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("looking up session: %w", err)
	}
	return &u, nil
}

// DeleteSession invalidates a session token if it exists.
func (s *Store) DeleteSession(ctx context.Context, rawToken string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, hashSessionToken(rawToken)); err != nil {
		return fmt.Errorf("deleting session: %w", err)
	}
	return nil
}

// UpdatePassword verifies oldPassword for userID and replaces the stored hash.
// Sessions are intentionally kept valid; the current device stays signed in.
func (s *Store) UpdatePassword(ctx context.Context, userID int64, oldPassword, newPassword string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	if userID <= 0 {
		return errors.New("userID must be positive")
	}
	if oldPassword == "" || newPassword == "" {
		return errors.New("old and new passwords are required")
	}

	var hash string
	err := s.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidSession
	}
	if err != nil {
		return fmt.Errorf("loading password hash for user %d: %w", userID, err)
	}
	if !VerifyPassword(hash, oldPassword) {
		return ErrInvalidCredentials
	}

	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, newHash)
	if err != nil {
		return fmt.Errorf("updating password for user %d: %w", userID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrInvalidSession
	}
	return nil
}

// EnsureInitialAdmin creates an initial admin user if no admin exists yet and credentials are provided.
func (s *Store) EnsureInitialAdmin(ctx context.Context, email, password string) error {
	if err := s.ensurePool(); err != nil {
		return err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return nil
	}

	var hasAdmin bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE role = 'admin')`).Scan(&hasAdmin); err != nil {
		return fmt.Errorf("checking existing admin user: %w", err)
	}
	if hasAdmin {
		return nil
	}

	hash, err := HashPassword(password)
	if err != nil {
		return err
	}

	// Promote existing account if one already uses the configured email.
	tag, err := s.pool.Exec(ctx, `
		UPDATE users
		SET role = 'admin', password_hash = $2
		WHERE LOWER(email) = LOWER($1)
	`, email, hash)
	if err != nil {
		return fmt.Errorf("promoting initial admin: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}

	username, err := s.pickAdminUsername(ctx, email)
	if err != nil {
		return err
	}

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (username, display_name, email, password_hash, role)
		VALUES ($1, 'Admin', $2, $3, 'admin')
	`, username, email, hash); err != nil {
		return fmt.Errorf("inserting initial admin: %w", err)
	}
	return nil
}

func (s *Store) pickAdminUsername(ctx context.Context, email string) (string, error) {
	candidates := []string{"admin"}
	if local, _, ok := strings.Cut(email, "@"); ok {
		if norm, err := NormalizeUsername(local); err == nil && norm != "admin" {
			candidates = append(candidates, norm)
		}
	}
	for _, cand := range candidates {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE LOWER(username) = $1)`, cand).Scan(&exists); err != nil {
			return "", fmt.Errorf("checking admin username availability: %w", err)
		}
		if !exists {
			return cand, nil
		}
	}
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating admin username suffix: %w", err)
	}
	return "admin_" + hex.EncodeToString(buf), nil
}

func hashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// SetSessionCookie writes the session cookie with HttpOnly and SameSite=Lax attributes.
func SetSessionCookie(w http.ResponseWriter, rawToken string, ttl time.Duration, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     CookiePath,
		MaxAge:   int(ttl.Seconds()),
		Expires:  time.Now().UTC().Add(ttl),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

// ClearSessionCookie expires the session cookie immediately.
func ClearSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     CookiePath,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

// ContextWithUser stores user in ctx for downstream handlers and tests.
func ContextWithUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userContextKey, user)
}

// UserFromContext retrieves the authenticated user attached to ctx, or nil if anonymous.
func UserFromContext(ctx context.Context) *User {
	u, _ := ctx.Value(userContextKey).(*User)
	return u
}

type sessionReader interface {
	GetSessionUser(ctx context.Context, rawToken string) (*User, error)
}

// SessionMiddleware loads the current session user (if any) into the request context.
func SessionMiddleware(store *Store, cookieSecure bool) func(http.Handler) http.Handler {
	if store == nil {
		return sessionMiddlewareWithReader(nil, cookieSecure)
	}
	return sessionMiddlewareWithReader(store, cookieSecure)
}

func sessionMiddlewareWithReader(reader sessionReader, cookieSecure bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reader == nil {
				next.ServeHTTP(w, r)
				return
			}
			cookie, err := r.Cookie(SessionCookieName)
			if err == nil && cookie.Value != "" {
				user, err := reader.GetSessionUser(r.Context(), cookie.Value)
				switch {
				case err == nil && user != nil:
					r = r.WithContext(ContextWithUser(r.Context(), user))
				case (err == nil && user == nil) || errors.Is(err, ErrInvalidSession):
					ClearSessionCookie(w, cookieSecure)
				default:
					// Preserve session cookie on transient store errors.
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireUser rejects unauthenticated requests with 401 Unauthorized.
func RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if UserFromContext(r.Context()) == nil {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin rejects unauthenticated or non-admin requests with 403 Forbidden.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		if u == nil || u.Role != "admin" {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// CSRFToken returns the active request CSRF token from ctx, or empty string if absent.
func CSRFToken(ctx context.Context) string {
	tok, _ := ctx.Value(csrfContextKey).(string)
	return tok
}

// CSRFMiddleware enforces HMAC-signed double-submit CSRF tokens on state-changing requests.
func CSRFMiddleware(secret []byte) func(http.Handler) http.Handler {
	key := make([]byte, len(secret))
	copy(key, secret)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(key) == 0 {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}

			cookie, err := r.Cookie(CSRFCookieName)
			if isSafeMethod(r.Method) {
				var token string
				if err == nil && verifyCSRFToken(key, cookie.Value) {
					token = cookie.Value
				} else {
					token, err = generateCSRFToken(key)
					if err != nil {
						http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
						return
					}
					http.SetCookie(w, &http.Cookie{
						Name:     CSRFCookieName,
						Value:    token,
						Path:     CookiePath,
						HttpOnly: true,
						SameSite: http.SameSiteLaxMode,
						Secure:   isHTTPSRequest(r),
					})
				}
				ctx := context.WithValue(r.Context(), csrfContextKey, token)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			if err != nil || !verifyCSRFToken(key, cookie.Value) {
				http.Error(w, "invalid CSRF token", http.StatusForbidden)
				return
			}

			submitted := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
			if submitted == "" {
				// Parse the form explicitly so an over-limit body surfaces as
				// 413 (MaxBytesReader) instead of silently yielding an empty
				// token and masquerading as a 403 CSRF failure.
				var parseErr error
				if ct := r.Header.Get("Content-Type"); strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
					parseErr = r.ParseMultipartForm(8 << 20)
				} else {
					parseErr = r.ParseForm()
				}
				if parseErr != nil {
					var mbe *http.MaxBytesError
					if errors.As(parseErr, &mbe) {
						http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
					} else {
						http.Error(w, "invalid CSRF token", http.StatusForbidden)
					}
					return
				}
				submitted = strings.TrimSpace(r.PostFormValue(CSRFFormField))
			}
			if submitted == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(submitted)) != 1 {
				http.Error(w, "invalid CSRF token", http.StatusForbidden)
				return
			}

			ctx := context.WithValue(r.Context(), csrfContextKey, cookie.Value)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func isHTTPSRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func generateCSRFToken(key []byte) (string, error) {
	nonce := make([]byte, csrfNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	nonceEnc := base64.RawURLEncoding.EncodeToString(nonce)
	sig := signCSRFNonce(key, nonceEnc)
	return nonceEnc + "." + sig, nil
}

func verifyCSRFToken(key []byte, token string) bool {
	nonceEnc, sigEnc, ok := strings.Cut(token, ".")
	if !ok || nonceEnc == "" || sigEnc == "" {
		return false
	}
	expected := signCSRFNonce(key, nonceEnc)
	return subtle.ConstantTimeCompare([]byte(sigEnc), []byte(expected)) == 1
}

func signCSRFNonce(key []byte, nonceEnc string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("csrf:"))
	mac.Write([]byte(nonceEnc))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type rateEntry struct {
	count   int
	resetAt time.Time
}

// RateLimiter enforces fixed-window per-key request limits safely across goroutines.
type RateLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	buckets   map[string]rateEntry
	lastSweep time.Time
	now       func() time.Time
}

// NewRateLimiter constructs a RateLimiter allowing up to limit hits per window per key.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		limit:   limit,
		window:  window,
		buckets: make(map[string]rateEntry),
		now:     time.Now,
	}
}

// Allow reports whether a request for key is permitted and records the hit if allowed.
func (rl *RateLimiter) Allow(key string) bool {
	if rl == nil || rl.limit <= 0 {
		return false
	}
	if rl.window <= 0 {
		return true
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	if len(rl.buckets) > 1024 && (rl.lastSweep.IsZero() || now.Sub(rl.lastSweep) >= rl.window) {
		for k, entry := range rl.buckets {
			if !now.Before(entry.resetAt) {
				delete(rl.buckets, k)
			}
		}
		rl.lastSweep = now
	}

	entry, ok := rl.buckets[key]
	if !ok || !now.Before(entry.resetAt) {
		rl.buckets[key] = rateEntry{count: 1, resetAt: now.Add(rl.window)}
		return true
	}
	if entry.count >= rl.limit {
		return false
	}
	entry.count++
	rl.buckets[key] = entry
	return true
}
