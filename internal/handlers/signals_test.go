package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"parezraw/internal/signals"
)

type fakeSignals struct {
	calls     int
	lastWork  signals.Work
	lastTitle signals.Work
}

func (f *fakeSignals) Fetch(_ context.Context, w signals.Work, _ bool) (*signals.Signals, error) {
	f.calls++
	f.lastWork = w
	return &signals.Signals{
		AgeRating: "R", AgeRatingGuide: "Violence",
		Tags:        []signals.Tag{{Name: "Gore", Rank: 90}},
		Warnings:    []signals.Warning{{Topic: "there's blood/gore", Yes: 10, No: 1}},
		Attribution: "Powered by DoesTheDogDie.com", AttributionURL: "https://www.doesthedogdie.com",
		Sources: []string{"anilist", "kitsu"},
	}, nil
}

func (f *fakeSignals) KurdishTitlesFor(_ context.Context, w signals.Work) (signals.KurdishTitles, error) {
	f.lastTitle = w
	return signals.KurdishTitles{CKB: "ناروتۆ"}, nil
}

func TestAdminSignalsPanelAndEndpoint(t *testing.T) {
	f := newAdminFixtures(t)
	fs := &fakeSignals{}
	withAIAndSignals(t, f, nil, nil, fs)
	admin := f.loginAs(t, "admin")
	csrf := url.Values{"csrf_token": {adminCSRFCookie.Value}}

	// Submission 22 comes from AniList -> panel + script; 23 has no source -> no panel.
	page := adminGet(t, f, "/admin/submissions/22", admin).Body.String()
	if !strings.Contains(page, "data-signals") || !strings.Contains(page, "/static/js/admin-ai.js") {
		t.Fatal("AniList submission must render the signals panel and its script")
	}
	if strings.Contains(adminGet(t, f, "/admin/submissions/23", admin).Body.String(), "data-signals") {
		t.Fatal("submission without external source must not render the signals panel")
	}

	helper := f.loginAs(t, "helper")
	if rec := adminPostForm(t, f, "/admin/submissions/22/signals", csrf, helper); rec.Code != http.StatusForbidden {
		t.Fatalf("helper signals = %d, want 403", rec.Code)
	}

	rec := adminPostForm(t, f, "/admin/submissions/22/signals", csrf, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("signals = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Signals signals.Signals `json:"signals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Signals.AgeRating != "R" || resp.Signals.Attribution == "" {
		t.Fatalf("unexpected signals %+v", resp.Signals)
	}
	if fs.lastWork.Source != "anilist" || fs.lastWork.ExternalID != "16498" || fs.lastWork.Title != "Attack on Titan" {
		t.Fatalf("work mapped wrong: %+v", fs.lastWork)
	}
}

func TestAIReviewReceivesSignals(t *testing.T) {
	f := newAdminFixtures(t)
	fa := &fakeAI{configured: true}
	withAIAndSignals(t, f, fa, &memCache{m: map[string][]byte{}}, &fakeSignals{})
	admin := f.loginAs(t, "admin")
	rec := adminPostForm(t, f, "/admin/submissions/22/ai-review", url.Values{"csrf_token": {adminCSRFCookie.Value}}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("ai-review = %d", rec.Code)
	}
	sig, ok := fa.lastInput.Signals.(*signals.Signals)
	if !ok || sig.AgeRating != "R" {
		t.Fatalf("Gemini must receive external signals, got %#v", fa.lastInput.Signals)
	}
}

func TestAPIKurdishTitles(t *testing.T) {
	f := newAdminFixtures(t)
	fs := &fakeSignals{}
	withAIAndSignals(t, f, nil, nil, fs)

	rec := adminGet(t, f, "/api/kurdish-titles?type=anime&source=anilist&id=20&title=Naruto", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ناروتۆ") {
		t.Fatalf("kurdish titles = %d %s", rec.Code, rec.Body.String())
	}
	if fs.lastTitle.ExternalID != "20" || fs.lastTitle.Title != "Naruto" {
		t.Fatalf("work passed wrong: %+v", fs.lastTitle)
	}
	fs.lastTitle = signals.Work{}
	for _, bad := range []string{
		"/api/kurdish-titles?type=anime&source=anilist&id=abc",
		"/api/kurdish-titles?type=game&source=rawg&id=1",
	} {
		rec := adminGet(t, f, bad, nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "{}" || fs.lastTitle.ExternalID != "" {
			t.Fatalf("%s should return {} without lookup, got %d %s", bad, rec.Code, rec.Body.String())
		}
	}
}
