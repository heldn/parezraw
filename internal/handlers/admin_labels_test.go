package handlers_test

import (
	"net/http"
	"strings"
	"testing"
)

// The admin pages must show translated labels (not raw field keys) and let an
// existing flag be edited with its current values filled in.
func TestAdminPagesUseTranslatedLabels(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	flags := adminGet(t, f, "/admin/flags", admin)
	if flags.Code != http.StatusOK {
		t.Fatalf("GET /admin/flags = %d", flags.Code)
	}
	body := flags.Body.String()
	for _, raw := range []string{">sort_order<", ">labels_ckb<", ">descriptions_en<", "sort_order: "} {
		if strings.Contains(body, raw) {
			t.Fatalf("flags page still shows raw key %q", raw)
		}
	}
	// Edit form for the existing "shocking" flag, pre-filled with its Kurdish label.
	if !strings.Contains(body, `name="key" value="shocking"`) {
		t.Fatalf("flags page has no edit form for an existing flag")
	}
	if !strings.Contains(body, `value="توندوتیژی"`) {
		t.Fatalf("edit form is not pre-filled with the flag's label")
	}

	settings := adminGet(t, f, "/admin/settings", admin)
	if s := settings.Body.String(); strings.Contains(s, `field-label">tmdb_api_key<`) || !strings.Contains(s, "TMDB API") {
		t.Fatalf("settings page should show a translated label for tmdb_api_key")
	}

	featured := adminGet(t, f, "/admin/featured", admin)
	if s := featured.Body.String(); strings.Contains(s, `field-label">work_id<`) || strings.Contains(s, "max_level ") {
		t.Fatalf("featured page still shows raw keys")
	}
}
