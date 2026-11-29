package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"parezraw/internal/ai"
	"parezraw/internal/handlers"
	"parezraw/internal/i18n"
)

type fakeAI struct {
	configured bool
	calls      int
	lastInput  ai.ReviewInput
	err        error
}

func (f *fakeAI) Configured(context.Context) bool  { return f.configured }
func (f *fakeAI) ModelName(context.Context) string { return "fake-model" }
func (f *fakeAI) Translate(_ context.Context, text, _ string) (string, error) {
	return "AI:" + text, f.err
}
func (f *fakeAI) ReviewSubmission(_ context.Context, in ai.ReviewInput) (*ai.Review, error) {
	f.calls++
	f.lastInput = in
	if f.err != nil {
		return nil, f.err
	}
	return &ai.Review{
		Summary: "ok", Risk: "low",
		FlagSuggestions: []ai.FlagSuggestion{{Key: "shocking", Level: 2, Reason: "battle gore"}},
	}, nil
}

type memCache struct{ m map[string][]byte }

func (c *memCache) Get(_ context.Context, k string) ([]byte, bool, error) {
	v, ok := c.m[k]
	return v, ok, nil
}
func (c *memCache) Put(_ context.Context, k string, v []byte, _ time.Time) error {
	c.m[k] = v
	return nil
}

// withAI rebuilds the fixture router with the given AI deps.
func withAI(t *testing.T, f *adminFixtures, a handlers.AIService, cache handlers.AICache) {
	t.Helper()
	withAIAndSignals(t, f, a, cache, nil)
}

func withAIAndSignals(t *testing.T, f *adminFixtures, a handlers.AIService, cache handlers.AICache, sig handlers.SignalsService) {
	t.Helper()
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatal(err)
	}
	f.router = handlers.NewRouter(handlers.Deps{
		Auth: f.auth, Settings: f.set, I18N: bundle, Catalog: f.cat, Moderation: f.mod,
		Posters: f.posts, DataDir: f.dataDir, AppSecret: []byte("0123456789abcdef0123456789abcdef"),
		AI: a, AICache: cache, Signals: sig,
	})
}

func TestAdminAIReviewRequiresAdminAndConfig(t *testing.T) {
	f := newAdminFixtures(t)
	fa := &fakeAI{configured: false}
	withAI(t, f, fa, &memCache{m: map[string][]byte{}})

	helper := f.loginAs(t, "helper")
	if rec := adminPostForm(t, f, "/admin/submissions/22/ai-review", url.Values{"csrf_token": {adminCSRFCookie.Value}}, helper); rec.Code != http.StatusForbidden {
		t.Fatalf("helper ai-review = %d, want 403", rec.Code)
	}
	admin := f.loginAs(t, "admin")
	if rec := adminPostForm(t, f, "/admin/submissions/22/ai-review", url.Values{"csrf_token": {adminCSRFCookie.Value}}, admin); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured ai-review = %d, want 503", rec.Code)
	}
	if rec := adminPostForm(t, f, "/admin/submissions/22/ai-review", url.Values{}, admin); rec.Code != http.StatusForbidden {
		t.Fatalf("ai-review without CSRF = %d, want 403", rec.Code)
	}
	// Review page shows the setup hint, not the panel.
	body := adminGet(t, f, "/admin/submissions/22", admin).Body.String()
	if strings.Contains(body, "data-ai-review") || !strings.Contains(body, "ai-review-off") {
		t.Fatal("unconfigured review page must show setup hint only")
	}
}

func TestAdminAIReviewCachesAndSendsPendingPoster(t *testing.T) {
	f := newAdminFixtures(t)
	fa := &fakeAI{configured: true}
	cache := &memCache{m: map[string][]byte{}}
	withAI(t, f, fa, cache)
	admin := f.loginAs(t, "admin")

	if err := os.MkdirAll(filepath.Join(f.dataDir, "pending"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, "pending", "abc123.jpg"), []byte{0xff, 0xd8, 0xff, 0xe0}, 0o644); err != nil {
		t.Fatal(err)
	}

	csrf := url.Values{"csrf_token": {adminCSRFCookie.Value}}
	rec := adminPostForm(t, f, "/admin/submissions/24/ai-review", csrf, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("ai-review = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Review ai.Review         `json:"review"`
		Cached bool              `json:"cached"`
		Labels map[string]string `json:"labels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Cached || resp.Review.Model != "fake-model" || len(resp.Review.FlagSuggestions) != 1 {
		t.Fatalf("unexpected response %+v", resp)
	}
	if len(fa.lastInput.Poster) != 4 {
		t.Fatalf("staged upload must be sent to the model, got %d bytes", len(fa.lastInput.Poster))
	}
	if len(fa.lastInput.Flags) != 1 || fa.lastInput.Flags[0].Key != "shocking" {
		t.Fatalf("exception flags must not be scored: %+v", fa.lastInput.Flags)
	}
	if resp.Labels["shocking"] == "" {
		t.Fatal("labels must be returned for display")
	}

	rec2 := adminPostForm(t, f, "/admin/submissions/24/ai-review", csrf, admin)
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp)
	if !resp.Cached || fa.calls != 1 {
		t.Fatalf("second call must hit cache (calls=%d cached=%v)", fa.calls, resp.Cached)
	}
	rec3 := adminPostForm(t, f, "/admin/submissions/24/ai-review?refresh=1", csrf, admin)
	if rec3.Code != http.StatusOK || fa.calls != 2 {
		t.Fatalf("refresh=1 must call the model again (calls=%d)", fa.calls)
	}

	// Remote posters are not sent; review page renders the panel and script.
	_ = adminPostForm(t, f, "/admin/submissions/22/ai-review", csrf, admin)
	if fa.lastInput.Poster != nil {
		t.Fatal("remote poster URLs must not be fetched for the model")
	}
	page := adminGet(t, f, "/admin/submissions/22", admin).Body.String()
	if !strings.Contains(page, "data-ai-review") || !strings.Contains(page, "/static/js/admin-ai.js") {
		t.Fatal("configured review page must render the AI panel and its script")
	}
}

func TestAdminAIReviewQuotaReturns429(t *testing.T) {
	f := newAdminFixtures(t)
	withAI(t, f, &fakeAI{configured: true, err: ai.ErrQuotaExceeded}, &memCache{m: map[string][]byte{}})
	admin := f.loginAs(t, "admin")
	rec := adminPostForm(t, f, "/admin/submissions/22/ai-review", url.Values{"csrf_token": {adminCSRFCookie.Value}}, admin)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("quota = %d, want 429", rec.Code)
	}
}
