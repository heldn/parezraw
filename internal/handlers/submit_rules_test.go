package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Ratings must be answered on purpose, a title is required, and the form never
// pre-selects "0 = clean".
func TestSubmitRequiresRatingsAndTitle(t *testing.T) {
	router, _, mod, _, _, _, _ := newTestFixtures(t)
	tok, cookies := fetchCSRF(t, router, "/en/submit")

	post := func(f url.Values) *httptest.ResponseRecorder {
		f.Set("csrf_token", tok)
		req := httptest.NewRequest(http.MethodPost, "/en/submit", strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// The empty form must not pre-check any rating.
	get := httptest.NewRequest(http.MethodGet, "/en/submit", nil)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, get)
	if strings.Contains(getRec.Body.String(), `value="0" checked`) {
		t.Fatalf("empty submit form must not pre-select level 0")
	}

	// Skipped rating question -> 400 with a clear message, nothing stored.
	rec := post(url.Values{"media_type": {"anime"}, "title_en": {"Half Rated"}, "flag_blasphemy": {"0"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Please answer every rating question") {
		t.Fatalf("missing rating = %d, want 400 with message", rec.Code)
	}

	// No title -> 400 with a clear message.
	rec = post(url.Values{"media_type": {"anime"}, "flag_blasphemy": {"0"}, "flag_shocking": {"0"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Please enter at least one title") {
		t.Fatalf("missing title = %d, want 400 with message", rec.Code)
	}
	if len(mod.submissions) != 0 {
		t.Fatalf("invalid submissions must not be stored, got %d", len(mod.submissions))
	}

	// Fully answered -> accepted.
	rec = post(url.Values{"media_type": {"anime"}, "title_en": {"Fully Rated"}, "flag_blasphemy": {"0"}, "flag_shocking": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("complete submission = %d, want 303", rec.Code)
	}
}
