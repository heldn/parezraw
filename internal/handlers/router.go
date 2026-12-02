package handlers

import (
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"parezraw/internal/auth"
	"parezraw/internal/i18n"
	"parezraw/internal/templates"
	"parezraw/static"
)

const (
	maxUploadBodyBytes  int64 = 6 << 20 // 6 MB for /submit (5 MB poster + form fields)
	maxDefaultBodyBytes int64 = 1 << 20 // 1 MB for all other state-changing bodies
)

type server struct {
	deps     Deps
	renderer *templates.Renderer
	// tooLargeRender is the 413 renderer wrapped in session+CSRF so the layout
	// shows the signed-in user and a valid CSRF token (the logout form needs
	// one). tooLarge adapts the over-limit request to a safe GET for it.
	tooLarge       http.Handler
	tooLargeRender http.Handler
}

// NewRouter builds the HTTP handler tree with security headers, body limits,
// i18n prefix routing, session resolution, and CSRF protection.
func NewRouter(deps Deps) http.Handler {
	if deps.I18N == nil {
		if b, err := i18n.NewBundle(); err == nil {
			deps.I18N = b
		}
	}
	if deps.Auth == nil && deps.AuthStore != nil {
		deps.Auth = deps.AuthStore
	}

	renderer, err := templates.New()
	if err != nil {
		panic(err)
	}

	srv := &server{
		deps:     deps,
		renderer: renderer,
	}
	srv.tooLargeRender = srv.sessionMiddleware()(auth.CSRFMiddleware(deps.AppSecret)(http.HandlerFunc(srv.renderTooLarge)))
	srv.tooLarge = http.HandlerFunc(srv.serveTooLarge)

	root := chi.NewRouter()
	root.Use(middleware.Recoverer)
	root.Use(securityHeadersMiddleware)
	root.Use(srv.maxBodyMiddleware)

	// Fast paths without session/CSRF overhead.
	root.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	root.Get("/static/*", srv.handleStatic)
	root.Get("/posters/{file}", srv.handlePoster)

	// Localized & stateful routes.
	root.Group(func(app chi.Router) {
		app.Use(srv.sessionMiddleware())
		app.Use(auth.CSRFMiddleware(deps.AppSecret))

		app.Get("/", srv.handleHome)
		app.Get("/random", srv.handleRandom)
		app.Get("/search", srv.handleSearch)
		app.Get("/api/search", srv.handleAPISearch)
		app.Get("/work/{slug}", srv.handleWorkDetail)
		app.Post("/work/{slug}/report", srv.handleCreateReport)

		app.Get("/submit", srv.handleSubmitGet)
		app.Post("/submit", srv.handleSubmitPost)
		app.Get("/api/lookup", srv.handleAPILookup)
		app.Get("/api/kurdish-titles", srv.handleAPIKurdishTitles)
		app.Post("/api/translate-draft", srv.handleAPITranslateDraft)

		app.Get("/guide", srv.handleGuide)
		app.Get("/about", srv.handleAbout)
		app.Get("/helpers", srv.handleHelpersLeaderboard)
		app.Get("/helpers/{username}", srv.handleHelperProfile)

		app.Get("/login", srv.handleLoginGet)
		app.Post("/login", srv.handleLoginPost)
		app.Get("/register", srv.handleRegisterGet)
		app.Post("/register", srv.handleRegisterPost)
		app.Post("/logout", srv.handleLogoutPost)

		app.Group(func(account chi.Router) {
			account.Use(srv.requireUserPage)
			account.Get("/account", srv.handleAccountGet)
			account.Post("/account/password", srv.handleAccountPasswordPost)
			account.Post("/work/{slug}/review", srv.handleCreateReview)
		})

		app.Group(func(admin chi.Router) {
			admin.Use(srv.requireAdminPage)
			admin.Get("/admin", srv.handleAdmin)
			admin.Get("/admin/queue", srv.handleAdminQueue)
			admin.Get("/admin/queue/next", srv.handleAdminQueueNext)
			admin.Get("/admin/submissions", srv.handleAdminSubmissions)
			admin.Get("/admin/{section}", srv.handleAdminSectionGet)
			admin.Get("/admin/submissions/{id}", srv.handleAdminSubmissionReview)
			admin.Post("/admin/submissions/{id}/approve", srv.handleAdminApprove)
			admin.Post("/admin/submissions/{id}/reject", srv.handleAdminReject)
			admin.Post("/admin/submissions/{id}/ai-review", srv.handleAdminAIReview)
			admin.Post("/admin/submissions/{id}/signals", srv.handleAdminSignals)
			admin.Post("/admin/reports/{id}/resolve", srv.handleAdminResolve)
			admin.Post("/admin/reviews/{id}/approve", srv.handleAdminApproveReview)
			admin.Post("/admin/reviews/{id}/reject", srv.handleAdminRejectReview)
			admin.Post("/admin/featured", srv.handleAdminFeatured)
			admin.Post("/admin/flags", srv.handleAdminFlags)
			admin.Post("/admin/settings", srv.handleAdminSettings)
		})
	})

	notFound := srv.sessionMiddleware()(auth.CSRFMiddleware(deps.AppSecret)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.renderError(w, r, http.StatusNotFound, srv.t(r, "error.not_found"))
	})))
	root.NotFound(notFound.ServeHTTP)

	// Run i18n.Middleware outside chi so locale prefixes are stripped before chi populates RouteContext.
	var handler http.Handler = root
	if deps.I18N != nil {
		handler = deps.I18N.Middleware(handler)
	}
	// Strip the mount-point base path (outermost) so "/parezraw/en/work/x" routes
	// like "/en/work/x" while every generated URL re-adds the prefix.
	if deps.BasePath != "" {
		handler = basePathMiddleware(deps.BasePath, handler)
	}
	return handler
}

// basePathMiddleware strips the configured mount prefix from incoming paths.
// Requests outside the prefix still reach the router (useful for direct
// container access such as health checks); proxied traffic always carries it.
func basePathMiddleware(basePath string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == basePath {
			r.URL.Path = "/"
		} else if strings.HasPrefix(p, basePath+"/") {
			r.URL.Path = strings.TrimPrefix(p, basePath)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) handleStatic(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/static/")
	if rel == "" || strings.HasSuffix(rel, "/") {
		http.NotFound(w, r)
		return
	}
	info, err := fs.Stat(static.FS, rel)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=604800, stale-while-revalidate=86400")
	http.StripPrefix("/static/", http.FileServer(http.FS(static.FS))).ServeHTTP(w, r)
}

func (s *server) sessionMiddleware() func(http.Handler) http.Handler {
	if s.deps.AuthStore != nil {
		return auth.SessionMiddleware(s.deps.AuthStore, s.deps.CookieSecure)
	}
	if s.deps.Auth == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie(auth.SessionCookieName)
			if err == nil && cookie.Value != "" {
				user, err := s.deps.Auth.GetSessionUser(r.Context(), cookie.Value)
				switch {
				case err == nil && user != nil:
					r = r.WithContext(auth.ContextWithUser(r.Context(), user))
				case (err == nil && user == nil) || errors.Is(err, auth.ErrInvalidSession):
					auth.ClearSessionCookie(w, s.deps.CookieSecure)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// serveTooLarge renders the 413 page through the session+CSRF pipeline. The
// request is re-issued as a safe GET (no body) so CSRFMiddleware takes its
// page-load path — issuing/validating the cookie and injecting the context
// token — instead of parsing a body that is already known to be over limit.
// That keeps the signed-in header state and a working logout form on the
// error page without ever consuming the oversized payload.
func (s *server) serveTooLarge(w http.ResponseWriter, r *http.Request) {
	if s.tooLargeRender == nil {
		s.renderTooLarge(w, r)
		return
	}
	safe := *r
	safe.Method = http.MethodGet
	safe.Body = http.NoBody
	safe.ContentLength = 0
	s.tooLargeRender.ServeHTTP(w, &safe)
}

func (s *server) maxBodyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			limit := maxDefaultBodyBytes
			p := r.URL.Path
			if p == "/submit" || strings.HasPrefix(p, "/admin/submissions/") {
				limit = maxUploadBodyBytes
			}
			if r.ContentLength > limit {
				// Serve through session+CSRF so the error page keeps the
				// signed-in header state instead of pretending logout. The
				// reader stays capped so CSRF's form parse trips 413 rather
				// than consuming the whole body.
				r.Body = http.MaxBytesReader(w, r.Body, limit)
				s.tooLarge.ServeHTTP(w, r)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) renderTooLarge(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
		return
	}
	s.renderError(w, r, http.StatusRequestEntityTooLarge, s.t(r, "error.bad_request"))
}

// appContentSecurityPolicy mirrors the policy the host Caddy site applies for
// kurdolphin.com/parezraw. Caddy strips this header on that mount (header_down),
// so it only matters for root/subdomain deployments — where the app must be
// able to stand on its own. style-src keeps 'unsafe-inline' because templates
// use style attributes; img-src https: allows remote poster previews on /submit.
const appContentSecurityPolicy = "default-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'self'; form-action 'self'; img-src 'self' data: https:; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-src 'self' https:; media-src 'self' https: blob:; connect-src 'self' https:"

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Content-Security-Policy", appContentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}
