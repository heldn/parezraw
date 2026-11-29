package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"parezraw/internal/auth"
	"parezraw/internal/i18n"
	"parezraw/internal/templates"
)

const (
	sessionTTL        = 7 * 24 * time.Hour
	minPasswordLength = 8
)

type authView struct {
	templates.BaseData
	Mode          string
	Error         string
	MySubmissions []mySubmissionRow
	Success       string
	Username      string
	DisplayName   string
	Email         string
	Next          string
}

// requireAdminPage protects the admin dashboard: anonymous visitors are sent to
// the login page (returning them here afterwards); signed-in non-admins get 403.
// loginNextPath returns the current path (locale prefix included) so post-login
// redirects land the user back in the language they were browsing.
func (s *server) loginNextPath(r *http.Request) string {
	return i18n.LocalePrefix(r.Context()) + i18n.PathWithoutLocale(r.Context())
}

func (s *server) requireAdminPage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := auth.UserFromContext(r.Context())
		if u == nil {
			loginURL := s.pagePrefix(r.Context()) + "/login?next=" + url.QueryEscape(s.loginNextPath(r))
			http.Redirect(w, r, loginURL, http.StatusSeeOther)
			return
		}
		if u.Role != "admin" {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireUserPage protects account pages: anonymous visitors go to login.
func (s *server) requireUserPage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFromContext(r.Context()) == nil {
			loginURL := s.pagePrefix(r.Context()) + "/login?next=" + url.QueryEscape(s.loginNextPath(r))
			http.Redirect(w, r, loginURL, http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) handleAccountGet(w http.ResponseWriter, r *http.Request) {
	view := authView{
		BaseData:      s.baseData(r, "", s.t(r, "account.title")),
		Mode:          "account",
		MySubmissions: s.mySubmissions(r),
	}
	if r.URL.Query().Get("changed") == "1" {
		view.Success = s.t(r, "account.success")
	}
	s.renderer.Render(w, http.StatusOK, "account.html", view)
}

func (s *server) handleAccountPasswordPost(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	u := auth.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	oldPassword := r.PostForm.Get("old_password")
	newPassword := r.PostForm.Get("new_password")
	confirm := r.PostForm.Get("confirm_password")

	renderErr := func(status int, msg string) {
		view := authView{
			BaseData:      s.baseData(r, "", s.t(r, "account.title")),
			Mode:          "account",
			Error:         msg,
			MySubmissions: s.mySubmissions(r),
		}
		s.renderer.Render(w, status, "account.html", view)
	}

	if len(newPassword) < minPasswordLength {
		renderErr(http.StatusBadRequest, s.t(r, "account.err_length"))
		return
	}
	if newPassword != confirm {
		renderErr(http.StatusBadRequest, s.t(r, "account.err_mismatch"))
		return
	}

	if err := s.deps.Auth.UpdatePassword(r.Context(), u.ID, oldPassword, newPassword); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			renderErr(http.StatusUnauthorized, s.t(r, "account.err_old_wrong"))
			return
		}
		renderErr(http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	http.Redirect(w, r, s.pagePrefix(r.Context())+"/account?changed=1", http.StatusSeeOther)
}

func (s *server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, s.homeRedirectPath(r), http.StatusSeeOther)
		return
	}
	view := authView{
		BaseData: s.baseData(r, "login", s.t(r, "auth.login_title")),
		Mode:     "login",
		Next:     safeRedirectPath(r.URL.Query().Get("next")),
	}
	s.renderer.Render(w, http.StatusOK, "auth.html", view)
}

func (s *server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	// Login attempts are governed exclusively by the dedicated login limiters
	// (per-IP + per-account) so they never consume the shared submit/report
	// budget of the same IP.
	if s.deps.Auth == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	ident := strings.TrimSpace(r.PostForm.Get("email_or_username"))
	password := r.PostForm.Get("password")
	next := safeRedirectPath(r.PostForm.Get("next"))

	if s.deps.LoginLimiter != nil && !s.deps.LoginLimiter.Allow(clientIP(r)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}
	if ident != "" && s.deps.LoginAccountLimiter != nil && !s.deps.LoginAccountLimiter.Allow(strings.ToLower(ident)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}

	if !acquirePasswordSlot(r) {
		return
	}
	user, err := s.deps.Auth.Authenticate(r.Context(), ident, password)
	releasePasswordSlot()
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			view := authView{
				BaseData: s.baseData(r, "login", s.t(r, "auth.login_title")),
				Mode:     "login",
				Error:    s.t(r, "auth.invalid_credentials"),
				Username: ident,
				Next:     next,
			}
			s.renderer.Render(w, http.StatusUnauthorized, "auth.html", view)
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	tok, err := s.deps.Auth.CreateSession(r.Context(), user.ID, sessionTTL)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	auth.SetSessionCookie(w, tok, sessionTTL, s.deps.CookieSecure)

	dest := s.homeRedirectPath(r)
	if next != "" {
		dest = s.deps.BasePath + next
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *server) handleRegisterGet(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) != nil {
		http.Redirect(w, r, s.homeRedirectPath(r), http.StatusSeeOther)
		return
	}
	view := authView{
		BaseData: s.baseData(r, "register", s.t(r, "auth.register_title")),
		Mode:     "register",
	}
	s.renderer.Render(w, http.StatusOK, "auth.html", view)
}

func (s *server) handleRegisterPost(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubmitLimiter != nil && !s.deps.SubmitLimiter.Allow(clientIP(r)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}
	if s.deps.Auth == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	username := strings.TrimSpace(r.PostForm.Get("username"))
	displayName := strings.TrimSpace(r.PostForm.Get("display_name"))
	email := strings.TrimSpace(r.PostForm.Get("email"))
	password := r.PostForm.Get("password")

	renderRegErr := func(status int, msg string) {
		view := authView{
			BaseData:    s.baseData(r, "register", s.t(r, "auth.register_title")),
			Mode:        "register",
			Error:       msg,
			Username:    username,
			DisplayName: displayName,
			Email:       email,
		}
		s.renderer.Render(w, status, "auth.html", view)
	}

	if _, err := auth.NormalizeUsername(username); err != nil {
		renderRegErr(http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if len(password) < minPasswordLength {
		renderRegErr(http.StatusBadRequest, s.t(r, "auth.password_min"))
		return
	}

	if !acquirePasswordSlot(r) {
		return
	}
	user, err := s.deps.Auth.CreateUser(r.Context(), username, displayName, email, password, "helper")
	releasePasswordSlot()
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrUserExists):
			renderRegErr(http.StatusConflict, s.t(r, "auth.user_exists"))
		case errors.Is(err, auth.ErrInvalidUsername):
			renderRegErr(http.StatusBadRequest, s.t(r, "error.bad_request"))
		default:
			renderRegErr(http.StatusBadRequest, s.t(r, "error.bad_request"))
		}
		return
	}

	tok, err := s.deps.Auth.CreateSession(r.Context(), user.ID, sessionTTL)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	auth.SetSessionCookie(w, tok, sessionTTL, s.deps.CookieSecure)
	http.Redirect(w, r, s.homeRedirectPath(r), http.StatusSeeOther)
}

func (s *server) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	if s.deps.Auth != nil {
		if cookie, err := r.Cookie(auth.SessionCookieName); err == nil && cookie.Value != "" {
			_ = s.deps.Auth.DeleteSession(r.Context(), cookie.Value)
		}
	}
	auth.ClearSessionCookie(w, s.deps.CookieSecure)
	http.Redirect(w, r, s.homeRedirectPath(r), http.StatusSeeOther)
}

func (s *server) homeRedirectPath(r *http.Request) string {
	if p := s.pagePrefix(r.Context()); p != "" {
		return p
	}
	return "/"
}

func safeRedirectPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.ContainsAny(trimmed, "\r\n\\") {
		return ""
	}
	return trimmed
}

// passwordSlots bounds how many Argon2id hashes (64 MB each) run at once, so a
// burst of login/register requests cannot exhaust the server memory.
var passwordSlots = make(chan struct{}, 4)

// acquirePasswordSlot waits for a free hashing slot; it returns false when the
// client gave up (request cancelled) while waiting.
func acquirePasswordSlot(r *http.Request) bool {
	select {
	case passwordSlots <- struct{}{}:
		return true
	case <-r.Context().Done():
		return false
	}
}

func releasePasswordSlot() { <-passwordSlots }

// mySubmissionRow is one line of the "My submissions" list on the account page.
type mySubmissionRow struct {
	Title     string
	MediaType string
	Status    string
	IsEdit    bool
	AdminNote string
	Date      string
	SearchURL string
}

// mySubmissions loads the signed-in helper's own submissions (newest first).
// Errors are swallowed: the account page must still work without the list.
func (s *server) mySubmissions(r *http.Request) []mySubmissionRow {
	u := auth.UserFromContext(r.Context())
	if u == nil || s.deps.Moderation == nil {
		return nil
	}
	subs, err := s.deps.Moderation.ListSubmissionsByUser(r.Context(), u.ID, 50)
	if err != nil {
		return nil
	}
	labels := map[string]string{}
	for _, opt := range s.mediaOptions(i18n.LocaleFromContext(r.Context())) {
		labels[opt.Value] = opt.Label
	}
	rows := make([]mySubmissionRow, 0, len(subs))
	for _, sub := range subs {
		p := sub.Payload
		title := firstNonEmpty(p.TitleCKB, p.TitleEN, p.TitleKMR, p.TitleAR, p.TitleRomaji, p.TitleJA)
		mt := labels[p.MediaType]
		if mt == "" {
			mt = p.MediaType
		}
		row := mySubmissionRow{
			Title:     title,
			MediaType: mt,
			Status:    sub.Status,
			IsEdit:    sub.TargetWorkID != nil,
			Date:      sub.CreatedAt.Format("2006-01-02"),
		}
		if sub.Status == "rejected" {
			row.AdminNote = sub.AdminNote
		}
		if sub.Status == "approved" && title != "" {
			row.SearchURL = s.pagePrefix(r.Context()) + "/search?q=" + url.QueryEscape(title)
		}
		rows = append(rows, row)
	}
	return rows
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
