package handlers_test

import (
	"strings"
	"testing"
)

// Cards show their strongest flagged reasons; the home page shows removable chips for active filters.
func TestCardReasonsAndFilterChips(t *testing.T) {
	f := newAdminFixtures(t)

	body := adminGet(t, f, "/en/search?q=Attack", nil).Body.String()
	if !strings.Contains(body, `badge-reason">Shocking<`) {
		t.Fatalf("search card for a level-3 work should list its 'Shocking' reason")
	}

	home := adminGet(t, f, "/en?type=anime&strict=1", nil).Body.String()
	if !strings.Contains(home, "data-filter-sheet") || !strings.Contains(home, "filter-chip") {
		t.Fatalf("home should render the filter sheet and active-filter chips")
	}
	if !strings.Contains(home, `href="/en?strict=1&"`) {
		t.Fatalf("type chip should link to the same filters without the type")
	}
}
