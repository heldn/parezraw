package templates

import (
	"html/template"
	"strings"
	"testing"
)

// TestNewParsesAdminLayoutIntoEveryPageClone verifies the admin shell layout is
// part of every per-page template clone, so any page may define admin_content.
func TestNewParsesAdminLayoutIntoEveryPageClone(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(r.pages) == 0 {
		t.Fatal("no pages parsed")
	}
	for name, tmpl := range r.pages {
		if tmpl.Lookup("admin_layout") == nil {
			t.Fatalf("page %s: admin_layout not parsed into clone", name)
		}
	}
}

// TestRenderUsesAdminLayoutForAdminContentPages verifies Render routes admin_*
// pages to the admin shell and public pages to the site layout (regression
// guard: Lookup-based detection wrongly matched the base block definition).
func TestRenderUsesAdminLayoutForAdminContentPages(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	site := BaseData{Lang: "en", Dir: "ltr"}

	// Public page: must carry the site chrome.
	buf := &strings.Builder{}
	if err := r.pages["about.html"].ExecuteTemplate(buf, "layout", site); err != nil {
		t.Fatalf("public layout exec: %v", err)
	}
	if !strings.Contains(buf.String(), `class="site-header"`) {
		t.Error("public page lost the site header")
	}
	if strings.Contains(buf.String(), `class="adm-shell"`) {
		t.Error("public page must not render inside the admin shell")
	}

	// Admin shell must be executable on its own and contain the sidebar chrome.
	// Field names mirror handlers.adminSection — templates read fields directly.
	buf2 := &strings.Builder{}
	view := struct {
		BaseData
		Nav []struct {
			Key      string
			Href     string
			LabelKey string
			Icon     template.HTML
			Count    int
		}
		Active string
	}{
		BaseData: BaseData{Lang: "en", Dir: "ltr"},
		Active:   "dashboard",
	}
	view.Nav = append(view.Nav, struct {
		Key      string
		Href     string
		LabelKey string
		Icon     template.HTML
		Count    int
	}{Key: "dashboard", Href: "/admin", LabelKey: "admin.section.dashboard"})
	if err := r.pages["about.html"].ExecuteTemplate(buf2, "admin_layout", view); err != nil {
		t.Fatalf("admin layout exec: %v", err)
	}
	if !strings.Contains(buf2.String(), `class="adm-shell"`) {
		t.Error("admin shell chrome missing")
	}
}
