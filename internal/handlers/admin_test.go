package handlers_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/handlers"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
	"parezraw/internal/settings"
)

type posterURLCall struct {
	WorkID int64
	RawURL string
}

type posterUploadCall struct {
	WorkID int64
	Data   []byte
}

type recordingPosters struct {
	mu          sync.Mutex
	urlCalls    []posterURLCall
	uploadCalls []posterUploadCall
	urlErr      error
}

func (p *recordingPosters) SaveFromURL(_ context.Context, workID int64, rawURL string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.urlCalls = append(p.urlCalls, posterURLCall{WorkID: workID, RawURL: rawURL})
	if p.urlErr != nil {
		return "", p.urlErr
	}
	return fmt.Sprintf("/posters/%d.jpg", workID), nil
}

func (p *recordingPosters) SaveFromUpload(workID int64, r io.Reader) (string, error) {
	buf := &bytes.Buffer{}
	if r != nil {
		_, _ = io.Copy(buf, r)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.uploadCalls = append(p.uploadCalls, posterUploadCall{WorkID: workID, Data: buf.Bytes()})
	return fmt.Sprintf("/posters/%d.jpg", workID), nil
}

type approveCall struct {
	SubmissionID int64
	AdminUserID  int64
	Overrides    moderation.ApproveOverrides
}

type rejectCall struct {
	SubmissionID int64
	AdminUserID  int64
	Note         string
}

type resolveCall struct {
	ReportID    int64
	AdminUserID int64
	Status      string
}

type adminFakeModeration struct {
	*fakeModeration
	mu             sync.Mutex
	pendingSubs    []moderation.Submission
	pendingReports []moderation.Report
	byID           map[int64]*moderation.Submission
	approveResult  struct {
		workID    int64
		slug      string
		posterURL string
	}
	approveErr   error
	approveCalls []approveCall
	rejectCalls  []rejectCall
	resolveCalls []resolveCall
}

func (m *adminFakeModeration) CountPendingSubmissions(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pendingSubs), nil
}

func (m *adminFakeModeration) CountPendingReports(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pendingReports), nil
}

func (m *adminFakeModeration) CountPendingReviews(_ context.Context) (int, error) {
	return 0, nil
}

func (m *adminFakeModeration) ListPendingReviews(_ context.Context, _ int) ([]moderation.Review, error) {
	return nil, nil
}

func (m *adminFakeModeration) UpsertReview(_ context.Context, _, _ int64, _ map[string]catalog.FlagEntry, _ string) (int64, error) {
	return 0, nil
}

func (m *adminFakeModeration) GetReviewForUser(_ context.Context, _, _ int64) (*moderation.Review, error) {
	return nil, moderation.ErrNotFound
}

func (m *adminFakeModeration) ListApprovedReviews(_ context.Context, _ int64, _ int) ([]moderation.Review, error) {
	return nil, nil
}

func (m *adminFakeModeration) ApproveReview(_ context.Context, _, _ int64) (int64, string, error) {
	return 0, "", nil
}

func (m *adminFakeModeration) RejectReview(_ context.Context, _, _ int64) error {
	return nil
}

func (m *adminFakeModeration) ListPendingSubmissions(_ context.Context, _ int) ([]moderation.Submission, error) {
	return m.pendingSubs, nil
}

func (m *adminFakeModeration) GetSubmission(_ context.Context, id int64) (*moderation.Submission, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sub, ok := m.byID[id]; ok {
		cp := *sub
		return &cp, nil
	}
	return nil, moderation.ErrNotFound
}

func (m *adminFakeModeration) ApproveSubmission(_ context.Context, submissionID, adminUserID int64, ov moderation.ApproveOverrides) (int64, string, string, error) {
	m.mu.Lock()
	m.approveCalls = append(m.approveCalls, approveCall{SubmissionID: submissionID, AdminUserID: adminUserID, Overrides: ov})
	sub := m.byID[submissionID]
	m.mu.Unlock()
	if m.approveErr != nil {
		return 0, "", "", m.approveErr
	}
	if sub != nil {
		merged := sub.Payload.Flags
		if ov.Flags != nil {
			merged = ov.Flags
		}
		if ov.IsFeatured && catalog.ComputeMaxLevel(merged) >= 2 {
			return 0, "", "", catalog.ErrFeaturedLevelTooHigh
		}
		poster := sub.Payload.PosterURL
		if m.approveResult.posterURL != "" {
			poster = m.approveResult.posterURL
		}
		return m.approveResult.workID, m.approveResult.slug, poster, nil
	}
	return m.approveResult.workID, m.approveResult.slug, m.approveResult.posterURL, nil
}

func (m *adminFakeModeration) RejectSubmission(_ context.Context, submissionID, adminUserID int64, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rejectCalls = append(m.rejectCalls, rejectCall{SubmissionID: submissionID, AdminUserID: adminUserID, Note: note})
	return nil
}

func (m *adminFakeModeration) ListPendingReports(_ context.Context, _ int) ([]moderation.Report, error) {
	return m.pendingReports, nil
}

func (m *adminFakeModeration) ResolveReport(_ context.Context, reportID, adminUserID int64, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm := strings.ToLower(strings.TrimSpace(status))
	if norm != "resolved" && norm != "dismissed" {
		return fmt.Errorf("%w: invalid status %q", moderation.ErrInvalidReport, status)
	}
	m.resolveCalls = append(m.resolveCalls, resolveCall{ReportID: reportID, AdminUserID: adminUserID, Status: norm})
	return nil
}

type adminFakeSettings struct {
	*fakeSettings
	stored    map[string]string
	saveCalls []map[string]string
}

func (s *adminFakeSettings) GetMaskedList(_ context.Context) ([]settings.SettingView, error) {
	keys := []string{"tmdb_api_key", "rawg_api_key", "translate_api_key", "kurdolphin_banner_text", "kurdolphin_banner_url"}
	secret := map[string]bool{"tmdb_api_key": true, "rawg_api_key": true, "translate_api_key": true}
	views := make([]settings.SettingView, 0, len(keys))
	for _, key := range keys {
		val := s.stored[key]
		views = append(views, settings.SettingView{
			Key:      key,
			Label:    key,
			Value:    settings.MaskSecret(val),
			IsSecret: secret[key],
			HasValue: val != "",
		})
	}
	return views, nil
}

func (s *adminFakeSettings) SaveBulk(_ context.Context, updates map[string]string) error {
	cp := make(map[string]string, len(updates))
	for k, v := range updates {
		cp[k] = v
	}
	s.saveCalls = append(s.saveCalls, cp)

	specs := map[string]bool{"tmdb_api_key": true, "rawg_api_key": true, "translate_api_key": true, "kurdolphin_banner_text": false, "kurdolphin_banner_url": false}
	for key, isSecret := range specs {
		clearVal := updates["clear_"+key]
		if strings.TrimSpace(clearVal) == "1" || strings.EqualFold(strings.TrimSpace(clearVal), "true") {
			delete(s.stored, key)
			continue
		}
		val, provided := updates[key]
		if !provided {
			continue
		}
		if isSecret && settings.ShouldPreserveSecret(val, clearVal) {
			continue
		}
		if strings.TrimSpace(val) == "" {
			if !isSecret {
				delete(s.stored, key)
			}
			continue
		}
		s.stored[key] = val
	}
	return nil
}

func ptrInt64(v int64) *int64 { return &v }

type adminFixtures struct {
	router  http.Handler
	cat     *fakeCatalog
	mod     *adminFakeModeration
	set     *adminFakeSettings
	auth    *fakeAuth
	posts   *recordingPosters
	dataDir string
}

func newAdminFixtures(t *testing.T) *adminFixtures {
	t.Helper()
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("i18n.NewBundle: %v", err)
	}

	cat := &fakeCatalog{
		guideFlags: []catalog.GuideFlag{
			{
				Key: "shocking", Category: "moral", SortOrder: 60, Active: true,
				Labels:       map[string]string{"ckb": "توندوتیژی", "en": "Shocking"},
				Descriptions: map[string]string{"en": "Graphic gore."},
			},
			{
				Key: "no_music", Category: "exception", SortOrder: 120, Active: true,
				Labels: map[string]string{"ckb": "بێ مۆسیقا", "en": "No Music"},
			},
		},
		works: []catalog.Work{
			{
				ID: 1, Slug: "clean-journey-1", MediaType: "anime",
				TitleCKB: "گەشتی پاک", TitleEN: "Clean Journey",
				Flags: map[string]catalog.FlagEntry{}, Exceptions: map[string]bool{"no_music": true},
				MaxLevel: 0, IsFeatured: true, FeaturedOrder: 1,
				KurdolphinURL: "https://kurdolphin.example/watch/clean-journey",
				Status:        "approved",
			},
			{
				ID: 3, Slug: "attack-on-titan-3", MediaType: "anime",
				TitleEN: "Attack on Titan",
				Flags: map[string]catalog.FlagEntry{
					"shocking": {Level: 3, Note: "Persistent gore"},
				},
				Exceptions: map[string]bool{}, MaxLevel: 3, Status: "approved",
			},
			{ID: 7, Slug: "placeholder-7", MediaType: "anime", Status: "approved"},
		},
	}

	pendingEdit := &moderation.Submission{
		ID:           21,
		TargetWorkID: ptrInt64(1),
		Payload: moderation.SubmissionPayload{
			TargetWorkID: ptrInt64(1),
			MediaType:    "anime",
			TitleEN:      "Clean Journey (updated)",
			PosterURL:    "https://image.tmdb.org/edit.jpg",
			Flags: map[string]catalog.FlagEntry{
				"shocking": {Level: 1, Note: "One mild scene"},
			},
			Exceptions: map[string]bool{"no_music": true},
		},
		Status: "pending",
	}
	pendingSevere := &moderation.Submission{
		ID:           22,
		TargetWorkID: ptrInt64(3),
		Payload: moderation.SubmissionPayload{
			TargetWorkID:   ptrInt64(3),
			MediaType:      "anime",
			ExternalSource: "anilist",
			ExternalID:     "16498",
			TitleEN:        "Attack on Titan",
			PosterURL:      "https://image.tmdb.org/severe.jpg",
			Flags: map[string]catalog.FlagEntry{
				"shocking": {Level: 3, Note: "Persistent gore"},
			},
		},
		Status: "pending",
	}
	pendingNew := &moderation.Submission{
		ID: 23,
		Payload: moderation.SubmissionPayload{
			MediaType:  "anime",
			TitleEN:    "Brand New Clean Work",
			PosterURL:  "https://image.tmdb.org/new.jpg",
			Flags:      map[string]catalog.FlagEntry{},
			Exceptions: map[string]bool{},
		},
		Status: "pending",
	}
	pendingStaged := &moderation.Submission{
		ID: 24,
		Payload: moderation.SubmissionPayload{
			MediaType:  "anime",
			TitleEN:    "Staged Upload Work",
			PosterURL:  "pending:abc123.jpg",
			Flags:      map[string]catalog.FlagEntry{},
			Exceptions: map[string]bool{},
		},
		Status: "pending",
	}

	mod := &adminFakeModeration{
		fakeModeration: &fakeModeration{
			validFlags:  map[string]bool{"shocking": true},
			validEx:     map[string]bool{"no_music": true},
			existingExt: map[string]bool{},
		},
		byID:           map[int64]*moderation.Submission{},
		pendingSubs:    []moderation.Submission{*pendingNew, *pendingEdit, *pendingSevere, *pendingStaged},
		pendingReports: []moderation.Report{{ID: 9, WorkID: 1, WorkSlug: "clean-journey-1", Reason: "rating seems wrong", Status: "pending"}},
	}
	for _, sub := range []*moderation.Submission{pendingEdit, pendingSevere, pendingNew, pendingStaged} {
		cp := *sub
		mod.byID[sub.ID] = &cp
	}
	mod.approveResult.workID = 7
	mod.approveResult.slug = "approved-work-7"

	set := &adminFakeSettings{
		fakeSettings: &fakeSettings{values: map[string]string{}},
		stored:       map[string]string{},
	}

	posts := &recordingPosters{}
	authFake := newFakeAuth()
	dataDir := t.TempDir()

	router := handlers.NewRouter(handlers.Deps{
		Auth:         authFake,
		Settings:     set,
		I18N:         bundle,
		Catalog:      cat,
		Moderation:   mod,
		Posters:      posts,
		DataDir:      dataDir,
		AppSecret:    []byte("0123456789abcdef0123456789abcdef"),
		CookieSecure: false,
	})
	return &adminFixtures{
		router:  router,
		cat:     cat,
		mod:     mod,
		set:     set,
		auth:    authFake,
		posts:   posts,
		dataDir: dataDir,
	}
}

func (f *adminFixtures) loginAs(t *testing.T, role string) *http.Cookie {
	t.Helper()
	ctx := context.Background()
	name := "user-" + role
	u, err := f.auth.CreateUser(ctx, name, "Test "+role, name+"@example.test", "pw-"+role, role)
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", role, err)
	}
	tok, err := f.auth.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
}

func makeCSRFTokenCookie(secret []byte) *http.Cookie {
	nonce := make([]byte, 24)
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	nonceEnc := base64.RawURLEncoding.EncodeToString(nonce)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("csrf:"))
	mac.Write([]byte(nonceEnc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return &http.Cookie{Name: auth.CSRFCookieName, Value: nonceEnc + "." + sig}
}

var adminCSRFCookie = makeCSRFTokenCookie([]byte("0123456789abcdef0123456789abcdef"))

func adminGet(t *testing.T, f *adminFixtures, path string, session *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if session != nil {
		req.AddCookie(session)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func adminPostForm(t *testing.T, f *adminFixtures, path string, form url.Values, session *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if session != nil {
		req.AddCookie(session)
	}
	req.AddCookie(adminCSRFCookie)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *fakeCatalog) GetByID(_ context.Context, id int64) (*catalog.Work, error) {
	for i := range f.works {
		if f.works[i].ID == id {
			cp := f.works[i]
			return &cp, nil
		}
	}
	return nil, catalog.ErrNotFound
}

func (f *fakeCatalog) GetByExternal(_ context.Context, source, externalID string) (*catalog.Work, error) {
	for i := range f.works {
		if f.works[i].ExternalSource == source && f.works[i].ExternalID == externalID && f.works[i].Status == "approved" {
			cp := f.works[i]
			return &cp, nil
		}
	}
	return nil, catalog.ErrNotFound
}

func TestAdminAccessControl(t *testing.T) {
	f := newAdminFixtures(t)

	if rec := adminGet(t, f, "/admin", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous GET /admin status = %d, want 303 redirect", rec.Code)
	} else if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Fatalf("anonymous GET /admin location = %q, want /login redirect", loc)
	}

	helper := f.loginAs(t, "helper")
	if rec := adminGet(t, f, "/admin", helper); rec.Code != http.StatusForbidden {
		t.Fatalf("helper GET /admin status = %d, want 403", rec.Code)
	}

	form := url.Values{"csrf_token": {adminCSRFCookie.Value}, "title_ckb": {"x"}}
	if rec := adminPostForm(t, f, "/admin/submissions/23/approve", form, helper); rec.Code != http.StatusForbidden {
		t.Fatalf("helper POST approve status = %d, want 403", rec.Code)
	}
	if len(f.mod.approveCalls) != 0 {
		t.Fatalf("helper must not trigger approve call")
	}

	admin := f.loginAs(t, "admin")
	if rec := adminGet(t, f, "/admin", admin); rec.Code != http.StatusOK {
		t.Fatalf("admin GET /admin status = %d, want 200", rec.Code)
	}
}

func TestAdminQueueTabRendersPendingSubmissions(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/queue", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/queue status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Brand New Clean Work") {
		t.Fatalf("queue must show pending submission title")
	}
	if !strings.Contains(body, "/admin/submissions/23") {
		t.Fatalf("queue must link to the review page")
	}
	if !strings.Contains(body, "adm-shell") {
		t.Fatalf("queue must render inside the admin shell")
	}

	// Legacy list URL redirects to the queue.
	recLegacy := adminGet(t, f, "/admin/submissions", admin)
	if recLegacy.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin/submissions (legacy) = %d, want 303", recLegacy.Code)
	}
}

func TestAdminApproveNewWorkSavesPosterAfterTx(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token":     {adminCSRFCookie.Value},
		"title_ckb":      {"ناوەی نوێ"},
		"is_featured":    {"1"},
		"featured_order": {"2"},
		"kurdolphin_url": {"https://kurdolphin.example/watch/new"},
		"admin_note":     {"good work"},
	}
	rec := adminPostForm(t, f, "/admin/submissions/23/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Location"), "/admin") {
		t.Fatalf("approve redirect = %q, want /admin", rec.Header().Get("Location"))
	}

	if len(f.mod.approveCalls) != 1 {
		t.Fatalf("expected 1 approve call, got %d", len(f.mod.approveCalls))
	}
	ov := f.mod.approveCalls[0].Overrides
	if ov.TitleCKB != "ناوەی نوێ" {
		t.Fatalf("expected title_ckb override, got %q", ov.TitleCKB)
	}
	if !ov.IsFeatured || ov.FeaturedOrder != 2 {
		t.Fatalf("expected is_featured=true order=2, got %v/%d", ov.IsFeatured, ov.FeaturedOrder)
	}
	if ov.KurdolphinURL != "https://kurdolphin.example/watch/new" {
		t.Fatalf("unexpected kurdolphin_url %q", ov.KurdolphinURL)
	}
	if ov.AdminNote != "good work" {
		t.Fatalf("unexpected admin_note %q", ov.AdminNote)
	}
	if ov.Flags != nil && len(ov.Flags) != 0 {
		t.Fatalf("empty flag_ fields must not produce flag overrides, got %v", ov.Flags)
	}

	if len(f.posts.urlCalls) != 1 || f.posts.urlCalls[0].WorkID != 7 ||
		f.posts.urlCalls[0].RawURL != "https://image.tmdb.org/new.jpg" {
		t.Fatalf("unexpected SaveFromURL calls: %+v", f.posts.urlCalls)
	}
	if len(f.posts.uploadCalls) != 0 {
		t.Fatalf("no upload expected for URL poster")
	}
	found := false
	for _, wk := range f.cat.works {
		if wk.ID == 7 && wk.PosterPath == "/posters/7.jpg" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected SetPosterPath(work 7, /posters/7.jpg), works=%+v", f.cat.works)
	}
}

func TestAdminApproveClearsFeaturedOnHighMaxLevel(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token":  {adminCSRFCookie.Value},
		"is_featured": {"1"},
	}
	rec := adminPostForm(t, f, "/admin/submissions/22/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve with level-3 flags status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}
	if len(f.mod.approveCalls) != 1 {
		t.Fatalf("expected 1 approve call")
	}
	ov := f.mod.approveCalls[0].Overrides
	if ov.IsFeatured {
		t.Fatalf("is_featured must be cleared when merged max_level >= 2, got %+v", ov)
	}
	if ov.FeaturedOrder != 0 {
		t.Fatalf("featured_order must be 0 when featured cleared, got %d", ov.FeaturedOrder)
	}
}

func TestAdminApprovePreservesFeaturedDefaultsOnEdit(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token": {adminCSRFCookie.Value},
		"title_ckb":  {"گەشتی پاک (نوێ)"},
	}

	rec := adminPostForm(t, f, "/admin/submissions/21/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("edit approve status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}
	if len(f.mod.approveCalls) != 1 {
		t.Fatalf("expected 1 approve call")
	}
	ov := f.mod.approveCalls[0].Overrides
	if !ov.IsFeatured {
		t.Fatalf("edit approval must preserve existing is_featured=true, got %+v", ov)
	}
	if ov.FeaturedOrder != 1 {
		t.Fatalf("edit approval must preserve featured_order=1, got %d", ov.FeaturedOrder)
	}
	if ov.KurdolphinURL != "https://kurdolphin.example/watch/clean-journey" {
		t.Fatalf("edit approval must preserve kurdolphin_url, got %q", ov.KurdolphinURL)
	}
	if ov.TitleCKB != "گەشتی پاک (نوێ)" {
		t.Fatalf("expected title override, got %q", ov.TitleCKB)
	}
}

func TestAdminApproveStagedPendingPoster(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	pendingDir := filepath.Join(f.dataDir, "pending")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(pendingDir, "abc123.jpg")
	stagedBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3, 4}
	if err := os.WriteFile(staged, stagedBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	form := url.Values{"csrf_token": {adminCSRFCookie.Value}}
	rec := adminPostForm(t, f, "/admin/submissions/24/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}

	if len(f.posts.uploadCalls) != 1 {
		t.Fatalf("expected exactly 1 SaveFromUpload call, got %d", len(f.posts.uploadCalls))
	}
	up := f.posts.uploadCalls[0]
	if up.WorkID != 7 || string(up.Data) != string(stagedBytes) {
		t.Fatalf("unexpected upload call workID=%d len=%d", up.WorkID, len(up.Data))
	}
	found := false
	for _, wk := range f.cat.works {
		if wk.ID == 7 && wk.PosterPath == "/posters/7.jpg" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected SetPosterPath(7, /posters/7.jpg)")
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged pending file must be deleted after successful move")
	}
}

func TestAdminApproveInvalidPendingNameIsNonFatalWarning(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	pendingDir := filepath.Join(f.dataDir, "pending")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(pendingDir, "notvalid.jpg")
	if err := os.WriteFile(bad, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	f.mod.byID[24].Payload.PosterURL = "pending:../evil.jpg"
	form := url.Values{"csrf_token": {adminCSRFCookie.Value}}
	rec := adminPostForm(t, f, "/admin/submissions/24/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approval must still succeed with warn, status = %d", rec.Code)
	}
	if len(f.posts.uploadCalls) != 0 || len(f.posts.urlCalls) != 0 {
		t.Fatalf("path-like pending name must not be saved: %+v", f.posts)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Fatalf("unrelated staged file must not be deleted: %v", err)
	}

	// Invalid but flat filename: not saved, not deleted, warning redirect.
	f.mod.byID[24].Payload.PosterURL = "pending:notvalid.jpg"
	rec2 := adminPostForm(t, f, "/admin/submissions/24/approve", form, admin)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("second approve status = %d, want 303", rec2.Code)
	}
	if !strings.Contains(rec2.Header().Get("Location"), "warn=1") {
		t.Fatalf("expected warn flash in redirect, got %q", rec2.Header().Get("Location"))
	}
	if _, err := os.Stat(bad); err != nil {
		t.Fatalf("invalid-name staged file must not be deleted: %v", err)
	}
	if len(f.posts.uploadCalls) != 0 {
		t.Fatalf("invalid pending name must not trigger SaveFromUpload")
	}
}

func TestAdminRejectSubmission(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token": {adminCSRFCookie.Value},
		"admin_note": {"duplicate listing"},
	}
	rec := adminPostForm(t, f, "/admin/submissions/23/reject", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reject status = %d, want 303", rec.Code)
	}
	if len(f.mod.rejectCalls) != 1 || f.mod.rejectCalls[0].SubmissionID != 23 || f.mod.rejectCalls[0].Note != "duplicate listing" {
		t.Fatalf("unexpected reject calls: %+v", f.mod.rejectCalls)
	}
}

func TestAdminResolveReport(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token": {adminCSRFCookie.Value},
		"status":     {"dismissed"},
	}
	rec := adminPostForm(t, f, "/admin/reports/9/resolve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("resolve status = %d, want 303", rec.Code)
	}
	if len(f.mod.resolveCalls) != 1 || f.mod.resolveCalls[0].ReportID != 9 || f.mod.resolveCalls[0].Status != "dismissed" {
		t.Fatalf("unexpected resolve calls: %+v", f.mod.resolveCalls)
	}

	formBad := url.Values{
		"csrf_token": {adminCSRFCookie.Value},
		"status":     {"deleted"},
	}
	recBad := adminPostForm(t, f, "/admin/reports/9/resolve", formBad, admin)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid status resolve = %d, want 400", recBad.Code)
	}
	if len(f.mod.resolveCalls) != 1 {
		t.Fatalf("invalid status must not resolve report")
	}
}

func TestAdminFeaturedLevelTooHighRefused(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token":     {adminCSRFCookie.Value},
		"work_id":        {"3"},
		"is_featured":    {"1"},
		"featured_order": {"1"},
		"kurdolphin_url": {"https://kurdolphin.example/watch/titan"},
	}
	rec := adminPostForm(t, f, "/admin/featured", form, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("featuring max_level 3 work status = %d, want 400", rec.Code)
	}
	for _, wk := range f.cat.works {
		if wk.ID == 3 && wk.IsFeatured {
			t.Fatalf("level 3 work must NEVER be featured")
		}
	}

	formOK := url.Values{
		"csrf_token":     {adminCSRFCookie.Value},
		"work_id":        {"1"},
		"is_featured":    {"1"},
		"featured_order": {"3"},
		"kurdolphin_url": {"https://kurdolphin.example/watch/journey"},
	}
	recOK := adminPostForm(t, f, "/admin/featured", formOK, admin)
	if recOK.Code != http.StatusSeeOther {
		t.Fatalf("featuring level 0 work status = %d, want 303", recOK.Code)
	}
	for _, wk := range f.cat.works {
		if wk.ID == 1 {
			if !wk.IsFeatured || wk.FeaturedOrder != 3 || wk.KurdolphinURL != "https://kurdolphin.example/watch/journey" {
				t.Fatalf("SetFeatured not applied: %+v", wk)
			}
		}
	}
}

func TestAdminFlagsUpsert(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{
		"csrf_token":      {adminCSRFCookie.Value},
		"key":             {"violence"},
		"category":        {"moral"},
		"sort_order":      {"30"},
		"labels_ckb":      {"توندوتیژی"},
		"labels_en":       {"Violence"},
		"descriptions_en": {"Graphic or intense violence."},
		"active":          {"1"},
	}
	rec := adminPostForm(t, f, "/admin/flags", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("flags upsert status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}
	var found *catalog.GuideFlag
	for i := range f.cat.guideFlags {
		if f.cat.guideFlags[i].Key == "violence" {
			found = &f.cat.guideFlags[i]
		}
	}
	if found == nil {
		t.Fatalf("expected guide flag violence upserted, got %+v", f.cat.guideFlags)
	}
	if found.Category != "moral" || found.SortOrder != 30 || found.Labels["en"] != "Violence" || !found.Active {
		t.Fatalf("unexpected guide flag: %+v", found)
	}

	formBad := url.Values{
		"csrf_token": {adminCSRFCookie.Value},
		"key":        {"x", "other"},
		"category":   {"weird"},
	}
	recBad := adminPostForm(t, f, "/admin/flags", formBad, admin)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid category status = %d, want 400", recBad.Code)
	}
}

func TestAdminSettingsSavePreservesMaskedSecrets(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	// 1. Save a new secret key.
	form1 := url.Values{
		"csrf_token":   {adminCSRFCookie.Value},
		"tmdb_api_key": {"super-secret-tmdb"},
	}
	if rec := adminPostForm(t, f, "/admin/settings", form1, admin); rec.Code != http.StatusSeeOther {
		t.Fatalf("settings save status = %d, want 303 (body %s)", rec.Code, rec.Body.String())
	}
	if f.set.stored["tmdb_api_key"] != "super-secret-tmdb" {
		t.Fatalf("expected tmdb_api_key stored, got %q", f.set.stored["tmdb_api_key"])
	}

	// 2. Re-save with masked "••••" value -> must NOT clobber the stored key.
	form2 := url.Values{
		"csrf_token":   {adminCSRFCookie.Value},
		"tmdb_api_key": {"••••"},
	}
	if rec := adminPostForm(t, f, "/admin/settings", form2, admin); rec.Code != http.StatusSeeOther {
		t.Fatalf("masked re-save status = %d, want 303", rec.Code)
	}
	if f.set.stored["tmdb_api_key"] != "super-secret-tmdb" {
		t.Fatalf("masked input must preserve existing secret, got %q", f.set.stored["tmdb_api_key"])
	}

	// 3. clear_translate_api_key=1 must delete that key.
	f.set.stored["translate_api_key"] = "legacy-key"
	form3 := url.Values{
		"csrf_token":              {adminCSRFCookie.Value},
		"clear_translate_api_key": {"1"},
	}
	if rec := adminPostForm(t, f, "/admin/settings", form3, admin); rec.Code != http.StatusSeeOther {
		t.Fatalf("clear save status = %d, want 303", rec.Code)
	}
	if _, ok := f.set.stored["translate_api_key"]; ok {
		t.Fatalf("clear_translate_api_key=1 must delete the stored key")
	}

	// 4. GET /admin?tab=settings renders masked value without exposing the secret.
	rec := adminGet(t, f, "/admin/settings", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/settings status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "super-secret-tmdb") {
		t.Fatalf("settings page must not render plaintext secret")
	}
	if !strings.Contains(rec.Body.String(), "••••") {
		t.Fatalf("settings page must render masked value")
	}
}

func TestAdminApproveCheckboxUploadValidationAndTabs(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	// 1. Browser hidden "0" + checked "1" on is_featured must evaluate to true.
	formFeat := url.Values{
		"csrf_token":  {adminCSRFCookie.Value},
		"is_featured": {"0", "1"},
	}
	recFeat := adminPostForm(t, f, "/admin/submissions/23/approve", formFeat, admin)
	if recFeat.Code != http.StatusSeeOther {
		t.Fatalf("approve with hidden+checked is_featured = %d, want 303", recFeat.Code)
	}
	last := f.mod.approveCalls[len(f.mod.approveCalls)-1]
	if !last.Overrides.IsFeatured {
		t.Fatalf("expected IsFeatured=true when form sends [0, 1]")
	}

	// 2. flags_submitted=1 with empty exceptions must pass non-nil empty Exceptions map to clear them.
	formClear := url.Values{
		"csrf_token":      {adminCSRFCookie.Value},
		"flags_submitted": {"1"},
		"kurdolphin_url":  {""},
	}
	recClear := adminPostForm(t, f, "/admin/submissions/23/approve", formClear, admin)
	if recClear.Code != http.StatusSeeOther {
		t.Fatalf("approve clearing exceptions = %d, want 303", recClear.Code)
	}
	lastClear := f.mod.approveCalls[len(f.mod.approveCalls)-1]
	if lastClear.Overrides.Exceptions == nil || len(lastClear.Overrides.Exceptions) != 0 {
		t.Fatalf("expected non-nil empty Exceptions map, got %#v", lastClear.Overrides.Exceptions)
	}

	// 3. Invalid flag level in approve form must return 400 (not silently ignored).
	formBadFlag := url.Values{
		"csrf_token":      {adminCSRFCookie.Value},
		"flags_submitted": {"1"},
		"flag_magic":      {"9"},
	}
	recBadFlag := adminPostForm(t, f, "/admin/submissions/23/approve", formBadFlag, admin)
	if recBadFlag.Code != http.StatusBadRequest {
		t.Fatalf("invalid flag level status = %d, want 400", recBadFlag.Code)
	}

	// 4. Direct multipart poster_file upload on a submission with empty PosterURL.
	f.mod.byID[23].Payload.PosterURL = ""
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", adminCSRFCookie.Value)
	fw, err := mw.CreateFormFile("poster_file", "cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("fake-jpeg-bytes"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/admin/submissions/23/approve", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(admin)
	req.AddCookie(adminCSRFCookie)
	recMP := httptest.NewRecorder()
	f.router.ServeHTTP(recMP, req)
	if recMP.Code != http.StatusSeeOther || strings.Contains(recMP.Header().Get("Location"), "warn=1") {
		t.Fatalf("multipart poster_file approve = %d loc=%q, want 303 without warn", recMP.Code, recMP.Header().Get("Location"))
	}
	if len(f.posts.uploadCalls) == 0 {
		t.Fatalf("expected SaveFromUpload to be called for multipart poster_file")
	}

	// 5. SaveFromURL failure produces warn=1 redirect without failing approval.
	f.posts.urlErr = errors.New("upstream 503")
	f.mod.byID[23].Payload.PosterURL = "https://image.tmdb.org/t/p/w500/test.jpg"
	recWarn := adminPostForm(t, f, "/admin/submissions/23/approve", url.Values{"csrf_token": {adminCSRFCookie.Value}}, admin)
	if recWarn.Code != http.StatusSeeOther || !strings.Contains(recWarn.Header().Get("Location"), "warn=1") {
		t.Fatalf("expected 303 warn=1 on poster failure, got %d %q", recWarn.Code, recWarn.Header().Get("Location"))
	}

	// 6. GET every admin section renders 200 without missing-key placeholders or panics.
	for _, section := range []string{"", "/queue", "/reports", "/featured", "/flags", "/settings", "/submissions/23"} {
		recTab := adminGet(t, f, "/admin"+section, admin)
		if recTab.Code != http.StatusOK {
			t.Fatalf("GET /admin%s = %d, want 200", section, recTab.Code)
		}
		if strings.Contains(recTab.Body.String(), "admin.section.") || strings.Contains(recTab.Body.String(), "admin.flash_") || strings.Contains(recTab.Body.String(), "admin.review.") {
			t.Fatalf("admin%s rendered raw missing i18n key", section)
		}
	}
	// Legacy tab aliases redirect to the new sections.
	for _, tab := range []string{"queue", "reports", "featured", "flags", "settings"} {
		recTab := adminGet(t, f, "/admin?tab="+tab, admin)
		if recTab.Code != http.StatusSeeOther {
			t.Fatalf("GET /admin?tab=%s = %d, want 303 redirect", tab, recTab.Code)
		}
	}
}

var _ handlers.PosterService = (*recordingPosters)(nil)
var _ handlers.CatalogService = (*fakeCatalog)(nil)

func TestAccountPasswordChange(t *testing.T) {
	f := newAdminFixtures(t)
	session := f.loginAs(t, "helper")
	csrf := url.Values{"csrf_token": {adminCSRFCookie.Value}}

	// Anonymous visitor gets redirected to login.
	if rec := adminGet(t, f, "/account", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous GET /account status = %d, want 303 redirect", rec.Code)
	}

	// Signed-in helper sees the account page.
	if rec := adminGet(t, f, "/account", session); rec.Code != http.StatusOK {
		t.Fatalf("GET /account status = %d, want 200", rec.Code)
	}

	// Wrong current password -> 401 with friendly error.
	form := url.Values{"old_password": {"nope-wrong"}, "new_password": {"brand-new-pw"}, "confirm_password": {"brand-new-pw"}}
	for k := range csrf {
		form.Set(k, csrf.Get(k))
	}
	if rec := adminPostForm(t, f, "/account/password", form, session); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong old password status = %d, want 401", rec.Code)
	}

	// Mismatched confirmation -> 400.
	form = url.Values{"old_password": {"pw-helper"}, "new_password": {"brand-new-pw"}, "confirm_password": {"different-pw"}}
	for k := range csrf {
		form.Set(k, csrf.Get(k))
	}
	if rec := adminPostForm(t, f, "/account/password", form, session); rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched confirm status = %d, want 400", rec.Code)
	}

	// Valid change -> redirect with success flag, and the new password authenticates.
	form = url.Values{"old_password": {"pw-helper"}, "new_password": {"brand-new-pw"}, "confirm_password": {"brand-new-pw"}}
	for k := range csrf {
		form.Set(k, csrf.Get(k))
	}
	rec := adminPostForm(t, f, "/account/password", form, session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("valid change status = %d, want 303", rec.Code)
	}
	if _, err := f.auth.Authenticate(context.Background(), "user-helper", "brand-new-pw"); err != nil {
		t.Fatalf("Authenticate with new password: %v", err)
	}
	if _, err := f.auth.Authenticate(context.Background(), "user-helper", "pw-helper"); err == nil {
		t.Fatalf("old password must no longer authenticate")
	}
}

func TestAdminDashboardShowsActivityAndCards(t *testing.T) {
	f := newAdminFixtures(t)
	f.mod.mu.Lock()
	f.mod.activity = []moderation.Activity{{
		ID: 5, Kind: "submission", Action: "approved",
		WorkSlug: "approved-work", WorkTitle: "Approved Work",
		AdminName: "Admin", ReviewedAt: time.Now(),
	}}
	f.mod.approvedRecent = 3
	f.mod.mu.Unlock()
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/admin/queue/next"`) {
		t.Error("dashboard missing review-oldest action linking /admin/queue/next")
	}
	if !strings.Contains(body, "Approved Work") {
		t.Error("activity feed missing seeded entry")
	}
	if !strings.Contains(body, `data-approved-recent>3<`) {
		t.Error("approved-last-7-days count missing or wrong")
	}
	if strings.Contains(body, `class="site-header"`) {
		t.Error("dashboard must render inside the admin shell, not the site layout")
	}
}

func (m *adminFakeModeration) ListRecentActivity(_ context.Context, limit int) ([]moderation.Activity, error) {
	if len(m.activity) > limit {
		return m.activity[:limit], nil
	}
	return m.activity, nil
}

func (m *adminFakeModeration) CountApprovedRecent(_ context.Context, _ int) (int, error) {
	return m.approvedRecent, nil
}

func (m *adminFakeModeration) CountPendingSubmissionsBefore(_ context.Context, createdAt time.Time, id int64) (int, error) {
	n := 0
	for _, s := range m.pendingSubs {
		if s.CreatedAt.Before(createdAt) || (s.CreatedAt.Equal(createdAt) && s.ID < id) {
			n++
		}
	}
	return n, nil
}

func TestAdminQueueTabsAndRows(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/queue", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/queue = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Clean Journey (updated)") {
		t.Error("queue submissions tab missing seeded pending submission title")
	}
	if strings.Contains(body, "rating seems wrong") {
		t.Error("submissions tab must not show report rows")
	}

	recR := adminGet(t, f, "/admin/queue?tab=reports", admin)
	if recR.Code != http.StatusOK {
		t.Fatalf("GET /admin/queue?tab=reports = %d, want 200", recR.Code)
	}
	if !strings.Contains(recR.Body.String(), "rating seems wrong") {
		t.Error("reports tab missing seeded report reason")
	}

	// Unknown tab falls back to submissions rather than erroring.
	recB := adminGet(t, f, "/admin/queue?tab=bogus", admin)
	if recB.Code != http.StatusOK {
		t.Fatalf("GET /admin/queue?tab=bogus = %d, want 200", recB.Code)
	}
	if !strings.Contains(recB.Body.String(), "Clean Journey (updated)") {
		t.Error("bogus tab must fall back to the submissions tab")
	}
}

func TestAdminQueueNextRedirects(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/queue/next", admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin/queue/next = %d, want 303", rec.Code)
	}
	want := fmt.Sprintf("/admin/submissions/%d", f.mod.pendingSubs[0].ID)
	if !strings.HasSuffix(rec.Header().Get("Location"), want) {
		t.Fatalf("Location = %q, want suffix %q", rec.Header().Get("Location"), want)
	}

	// Clear the queue: next must land on the queue page, never loop on itself.
	f.mod.mu.Lock()
	f.mod.pendingSubs = nil
	f.mod.mu.Unlock()
	rec2 := adminGet(t, f, "/admin/queue/next", admin)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin/queue/next (empty) = %d, want 303", rec2.Code)
	}
	if !strings.HasSuffix(rec2.Header().Get("Location"), "/admin/queue") {
		t.Fatalf("empty-queue Location = %q, want /admin/queue", rec2.Header().Get("Location"))
	}
	if strings.Contains(rec2.Header().Get("Location"), "/admin/queue/next") {
		t.Fatal("empty-queue redirect must not loop on /admin/queue/next")
	}
}

func TestLegacySubmissionsListRedirects(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/submissions", admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /admin/submissions = %d, want 303", rec.Code)
	}
	if !strings.HasSuffix(rec.Header().Get("Location"), "/admin/queue") {
		t.Fatalf("Location = %q, want /admin/queue", rec.Header().Get("Location"))
	}

	recRev := adminGet(t, f, "/admin/submissions/21", admin)
	if recRev.Code != http.StatusOK {
		t.Fatalf("GET /admin/submissions/21 = %d, want 200", recRev.Code)
	}
}

func TestReviewPageTwoColumnAndCounter(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/submissions/21", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET review = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "adm-review-split") {
		t.Error("review page must use the side-by-side split layout")
	}
	if !strings.Contains(body, `data-remaining>3<`) {
		t.Errorf("review page must show 3 remaining after the oldest of 4 pending (got marker missing)")
	}
	if !strings.Contains(body, `data-remaining-total>4<`) {
		t.Error("review page must show the total pending count")
	}

	// A submission whose target work vanished must still render.
	f.mod.mu.Lock()
	ghost := &moderation.Submission{
		ID:           30,
		TargetWorkID: ptrInt64(999),
		Payload: moderation.SubmissionPayload{
			TargetWorkID: ptrInt64(999),
			MediaType:    "anime",
			TitleEN:      "Ghost Target Work",
		},
		Status: "pending",
	}
	f.mod.pendingSubs = append(f.mod.pendingSubs, *ghost)
	f.mod.byID[30] = ghost
	f.mod.mu.Unlock()

	recGhost := adminGet(t, f, "/admin/submissions/30", admin)
	if recGhost.Code != http.StatusOK {
		t.Fatalf("GET review (missing target work) = %d, want 200", recGhost.Code)
	}
}

func TestApproveRedirectsToNext(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	form := url.Values{"csrf_token": {adminCSRFCookie.Value}}
	rec := adminPostForm(t, f, "/admin/submissions/23/approve", form, admin)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d, want 303", rec.Code)
	}
	if !strings.HasSuffix(rec.Header().Get("Location"), "/admin/queue/next") {
		t.Fatalf("approve Location = %q, want suffix /admin/queue/next", rec.Header().Get("Location"))
	}

	recRej := adminPostForm(t, f, "/admin/submissions/21/reject", url.Values{"csrf_token": {adminCSRFCookie.Value}}, admin)
	if recRej.Code != http.StatusSeeOther {
		t.Fatalf("reject = %d, want 303", recRej.Code)
	}
	if !strings.HasSuffix(recRej.Header().Get("Location"), "/admin/queue/next") {
		t.Fatalf("reject Location = %q, want suffix /admin/queue/next", recRej.Header().Get("Location"))
	}
}

func TestAdminReportsInlineActions(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/reports", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/reports = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "adm-shell") {
		t.Error("reports page must render inside the admin shell")
	}
	for _, want := range []string{
		`action="/admin/reports/9/resolve"`,
		`name="status" value="resolved"`,
		`name="status" value="dismissed"`,
		`data-confirm`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reports page missing %q", want)
		}
	}
}

func TestDashboardAndReportLinksWorkInDefaultLocale(t *testing.T) {
	f := newAdminFixtures(t)
	f.mod.mu.Lock()
	f.mod.activity = []moderation.Activity{{
		ID: 5, Kind: "submission", Action: "approved",
		WorkSlug: "approved-work", WorkTitle: "Approved Work",
		AdminName: "Admin", ReviewedAt: time.Now(),
	}}
	f.mod.mu.Unlock()
	admin := f.loginAs(t, "admin")

	// Default locale (ckb) has no URL prefix: /ckb/work/... must never appear.
	rec := adminGet(t, f, "/admin", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/work/approved-work"`) {
		t.Errorf("dashboard activity link must be /work/approved-work in ckb, got body without it")
	}
	if strings.Contains(body, "/ckb/work/") {
		t.Error("dashboard emits /ckb/work/ links which 404 (ckb has no URL prefix)")
	}

	recR := adminGet(t, f, "/admin/reports", admin)
	if recR.Code != http.StatusOK {
		t.Fatalf("GET /admin/reports = %d, want 200", recR.Code)
	}
	if !strings.Contains(recR.Body.String(), `href="/work/clean-journey-1"`) {
		t.Errorf("reports page must link /work/clean-journey-1 in ckb")
	}
	if strings.Contains(recR.Body.String(), "/ckb/work/") {
		t.Error("reports page emits /ckb/work/ links which 404")
	}

	// English keeps its prefix.
	recEn := adminGet(t, f, "/en/admin", admin)
	if !strings.Contains(recEn.Body.String(), `href="/en/work/approved-work"`) {
		t.Errorf("dashboard must keep the locale prefix in en")
	}
}

func TestQueueShowsWarnFlash(t *testing.T) {
	f := newAdminFixtures(t)
	admin := f.loginAs(t, "admin")

	rec := adminGet(t, f, "/admin/queue?warn=1", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/queue?warn=1 = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "alert-warning") {
		t.Error("queue page drops the warn flash — poster failures would be invisible")
	}

	recOK := adminGet(t, f, "/admin/queue?msg=ok", admin)
	if !strings.Contains(recOK.Body.String(), "alert-success") {
		t.Error("queue page drops the ok flash")
	}
}
