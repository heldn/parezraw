package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"parezraw/internal/catalog"
)

type cardFlagPayload struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Level      int    `json:"level"`
	LevelShort string `json:"level_short"`
	LevelLabel string `json:"level_label"`
	Note       string `json:"note"`
}

type cardExceptionPayload struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type cardPayload struct {
	Title          string                 `json:"title"`
	AltTitle       string                 `json:"alt_title"`
	MediaTypeLabel string                 `json:"media_type_label"`
	ReleaseYear    int                    `json:"release_year"`
	LengthLabel    string                 `json:"length_label"`
	Genres         []string               `json:"genres"`
	PosterURL      string                 `json:"poster_url"`
	MaxLevel       int                    `json:"max_level"`
	LevelShort     string                 `json:"level_short"`
	LevelLabel     string                 `json:"level_label"`
	GuideVersion   int                    `json:"guide_version"`
	Locale         string                 `json:"locale"`
	Dir            string                 `json:"dir"`
	Brand          string                 `json:"brand"`
	Flags          []cardFlagPayload      `json:"flags"`
	Exceptions     []cardExceptionPayload `json:"exceptions"`
	Helpers        []string               `json:"helpers"`
	CopyFail       string                 `json:"copy_fail"`
}

const cardScriptStart = `<script id="work-card-data" type="application/json">`

func extractCardPayload(t *testing.T, body string) cardPayload {
	t.Helper()
	i := strings.Index(body, cardScriptStart)
	if i < 0 {
		t.Fatalf("work page must embed %s", cardScriptStart)
	}
	rest := body[i+len(cardScriptStart):]
	j := strings.Index(rest, "</script>")
	if j < 0 {
		t.Fatalf("card data script block has no closing </script>")
	}
	raw := rest[:j]
	var cd cardPayload
	if err := json.Unmarshal([]byte(raw), &cd); err != nil {
		t.Fatalf("card data must be valid JSON: %v (raw=%q)", err, raw)
	}
	return cd
}

func workGet(t *testing.T, router http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
	}
	return rec
}

func TestWorkCardPayload(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	// English page of a clean, helper-credited work with a same-origin poster.
	rec := workGet(t, router, "/en/work/clean-journey-1")
	card := extractCardPayload(t, rec.Body.String())
	if card.Title != "Clean Journey" {
		t.Fatalf("card title = %q, want Clean Journey", card.Title)
	}
	if card.AltTitle != "گەشتی پاک" {
		t.Fatalf("card alt_title = %q", card.AltTitle)
	}
	if card.Locale != "en" || card.Dir != "ltr" {
		t.Fatalf("card locale/dir = %q/%q, want en/ltr", card.Locale, card.Dir)
	}
	if card.Brand != "Parezraw · پارێزراو" {
		t.Fatalf("card brand = %q", card.Brand)
	}
	if card.PosterURL != "/posters/1.jpg" || !strings.HasPrefix(card.PosterURL, "/") {
		t.Fatalf("card poster_url must be a same-origin path, got %q", card.PosterURL)
	}
	if card.MaxLevel != 0 || card.LevelShort == "" || card.LevelLabel == "" {
		t.Fatalf("card level labels missing: %q/%q (max %d)", card.LevelShort, card.LevelLabel, card.MaxLevel)
	}
	if card.MediaTypeLabel == "" || card.ReleaseYear != 2022 || card.LengthLabel != "12 eps" || card.GuideVersion != 1 {
		t.Fatalf("card meta missing: media=%q year=%d len=%q v=%d", card.MediaTypeLabel, card.ReleaseYear, card.LengthLabel, card.GuideVersion)
	}
	if len(card.Flags) != 0 {
		t.Fatalf("clean work must have no active flags, got %+v", card.Flags)
	}
	if len(card.Exceptions) != 1 || card.Exceptions[0].Key != "no_music" || card.Exceptions[0].Label != "No Music" {
		t.Fatalf("card exceptions = %+v, want [{no_music No Music}]", card.Exceptions)
	}
	if len(card.Helpers) != 1 || card.Helpers[0] != "Ari Kurdish" {
		t.Fatalf("card helpers = %+v, want [Ari Kurdish]", card.Helpers)
	}

	// Kurdish page of a level-3 work: active flag (level > 0) with localized label.
	rec2 := workGet(t, router, "/work/attack-on-titan-3")
	card2 := extractCardPayload(t, rec2.Body.String())
	if card2.Title != "هێرش بۆ سەر تایتانەکان" {
		t.Fatalf("card2 title = %q", card2.Title)
	}
	if card2.Locale != "ckb" || card2.Dir != "rtl" {
		t.Fatalf("card2 locale/dir = %q/%q, want ckb/rtl", card2.Locale, card2.Dir)
	}
	if card2.MaxLevel != 3 {
		t.Fatalf("card2 max_level = %d, want 3", card2.MaxLevel)
	}
	if len(card2.Flags) != 1 {
		t.Fatalf("card2 flags = %+v, want exactly one active flag", card2.Flags)
	}
	f := card2.Flags[0]
	if f.Key != "shocking" || f.Level != 3 || f.Note != "Persistent graphic violence throughout" {
		t.Fatalf("unexpected flag payload: %+v", f)
	}
	if f.Label == "" || f.LevelShort == "" || f.LevelLabel == "" {
		t.Fatalf("flag must carry localized labels: %+v", f)
	}
	if len(card2.Exceptions) != 0 || len(card2.Helpers) != 0 {
		t.Fatalf("titan card must have no exceptions/helpers, got %+v / %+v", card2.Exceptions, card2.Helpers)
	}
	if !strings.Contains(rec2.Body.String(), "card-export-section") {
		t.Fatalf("work page must keep the card export section")
	}

	// Card assets are embedded and linked from the work detail page.
	for _, p := range []string{"/static/css/card.css", "/static/js/card.js"} {
		recA := httptest.NewRecorder()
		router.ServeHTTP(recA, httptest.NewRequest(http.MethodGet, p, nil))
		if recA.Code != http.StatusOK || recA.Body.Len() == 0 {
			t.Fatalf("GET %s = %d (len %d), want 200 non-empty", p, recA.Code, recA.Body.Len())
		}
	}
	if !strings.Contains(rec.Body.String(), `<link rel="stylesheet" href="/static/css/card.css?v=`) {
		t.Fatalf("work page must link versioned card.css")
	}
	if !strings.Contains(rec.Body.String(), `<script src="/static/js/card.js?v=`) {
		t.Fatalf("work page must load versioned card.js")
	}

	// Cross-origin poster_url must be stripped to "" to keep canvas export untainted.
	t.Run("cross-origin poster sanitized", func(t *testing.T) {
		router2, cat2, _, _, _, _, _ := newTestFixtures(t)
		cat2.works[0].PosterPath = "https://evil.com/x.jpg"
		cat2.works[0].Flags = map[string]catalog.FlagEntry{
			"magic": {Level: 0, Note: "none"},
		}
		cat2.works[0].Exceptions = map[string]bool{
			"no_music":     true,
			"no_profanity": false,
		}
		recX := workGet(t, router2, "/en/work/clean-journey-1")
		cardX := extractCardPayload(t, recX.Body.String())
		if cardX.PosterURL != "" {
			t.Fatalf("cross-origin poster must be stripped to \"\", got %q", cardX.PosterURL)
		}
		if len(cardX.Flags) != 0 {
			t.Fatalf("level 0 flag must be excluded, got %+v", cardX.Flags)
		}
		if len(cardX.Exceptions) != 1 || cardX.Exceptions[0].Key != "no_music" {
			t.Fatalf("false exception must be excluded, got %+v", cardX.Exceptions)
		}
	})
}
