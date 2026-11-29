package templates

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"parezraw/internal/auth"
	"parezraw/internal/i18n"
)

//go:embed *.html
var templateFS embed.FS

// LocaleOption represents one language selector entry in the navigation bar.
type LocaleOption struct {
	Code     string
	Label    string
	Dir      string
	URL      string
	Selected bool
}

// BaseData holds common layout, localization, auth, and CSRF fields for every page.
type BaseData struct {
	Lang string
	Dir  string
	// BasePath is the mount-point prefix (e.g. "/parezraw"); every absolute URL
	// in templates must start with it when set.
	BasePath string
	// AssetVersion cache-busts static asset URLs (?v=...).
	AssetVersion      string
	LocalePrefix      string
	PathWithoutLocale string
	Title             string
	Description       string
	CSRFToken         string
	User              *auth.User
	ActiveNav         string
	Locales           []LocaleOption
	Bundle            *i18n.Bundle
	PageCSS           string
	PageJS            string
}

// T translates key using the active request locale with bundle fallback.
func (b BaseData) T(key string) string {
	if b.Bundle == nil {
		return key
	}
	return b.Bundle.T(b.Lang, key)
}

// ExceptionBadge holds a localized positive attribute badge for card/detail display.
type ExceptionBadge struct {
	Key   string
	Label string
}

// WorkCard holds pre-localized card data shared across Home, Search, and Helper Profiles.
type WorkCard struct {
	ID            int64
	Slug          string
	URL           string
	Title         string
	AltTitle      string
	MediaType     string
	MediaLabel    string
	ReleaseYear   int
	LengthLabel   string
	BasePath      string
	PosterPath    string
	MaxLevel      int16
	LevelShort    string
	LevelName     string
	IsFeatured    bool
	KurdolphinURL string
	Exceptions    []ExceptionBadge
	WarningBadge  bool
	WarningLabel  string
	// Reasons lists the strongest content flags (level >= 1), at most 3.
	Reasons []CardReason
}

// CardReason is one "why" chip on a work card.
type CardReason struct {
	Key       string
	Label     string
	Level     int16
	LevelName string
	// Detail is the work-specific note when present, else the flag's description.
	Detail string
}

// Renderer compiles embedded HTML page templates cloned from layout.html + partials.html.
type Renderer struct {
	pages map[string]*template.Template
	// adminPages lists pages that define their own admin_content block and are
	// rendered inside the dedicated admin shell rather than the site layout.
	adminPages map[string]bool
}

// New parses all embedded templates into per-page template clones.
func New() (*Renderer, error) {
	funcMap := template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		"levelClass": func(lvl any) string {
			var v int64
			switch n := lvl.(type) {
			case int16:
				v = int64(n)
			case int:
				v = int64(n)
			default:
				return "level-0"
			}
			if v < 0 || v > 3 {
				return "level-0"
			}
			return fmt.Sprintf("level-%d", v)
		},
		"flagIcon": FlagIcon,
		"safeHref": func(raw string) template.URL {
			u, err := url.Parse(strings.TrimSpace(raw))
			if err != nil {
				return ""
			}
			if u.Scheme == "http" || u.Scheme == "https" || (u.Scheme == "" && strings.HasPrefix(u.Path, "/")) {
				return template.URL(u.String())
			}
			return ""
		},
		"join": strings.Join,
	}

	base, err := template.New("base").Funcs(funcMap).ParseFS(templateFS, "layout.html", "admin_layout.html", "partials.html")
	if err != nil {
		return nil, fmt.Errorf("parsing base templates: %w", err)
	}

	matches, err := fs.Glob(templateFS, "*.html")
	if err != nil {
		return nil, fmt.Errorf("listing templates: %w", err)
	}

	pages := make(map[string]*template.Template)
	adminPages := make(map[string]bool)
	for _, file := range matches {
		name := path.Base(file)
		if name == "layout.html" || name == "admin_layout.html" || name == "partials.html" {
			continue
		}
		// Probe the page file standalone: which templates does IT define?
		// (Clone deep-copies trees, so tree-identity against the base cannot
		// distinguish a page's own admin_content define from the inherited one.)
		if probe, err := template.New("probe").Funcs(funcMap).ParseFS(templateFS, name); err == nil && probe.Lookup("admin_content") != nil {
			adminPages[name] = true
		}
		clone, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("cloning base template for %s: %w", name, err)
		}
		if _, err := clone.ParseFS(templateFS, name); err != nil {
			return nil, fmt.Errorf("parsing page template %s: %w", name, err)
		}
		pages[name] = clone
	}

	return &Renderer{
		pages:      pages,
		adminPages: adminPages,
	}, nil
}

// Render executes page inside layout.html and writes the buffered HTML response.
func (r *Renderer) Render(w http.ResponseWriter, status int, page string, data any) {
	tmpl, ok := r.pages[page]
	if !ok {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	// Pages that define admin_content render inside the dedicated admin shell;
	// everything else uses the public site layout.
	root := "layout"
	if r.adminPages[page] {
		root = "admin_layout"
	}
	if err := tmpl.ExecuteTemplate(&buf, root, data); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	// HTML must never be cached by intermediaries/browsers; static assets carry
	// their own long-lived, versioned cache headers.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
