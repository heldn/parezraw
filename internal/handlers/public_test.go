package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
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
	"parezraw/internal/metadata"
	"parezraw/internal/moderation"
	"parezraw/internal/search"
	"parezraw/internal/settings"
)

type fakeCatalog struct {
	works      []catalog.Work
	guideFlags []catalog.GuideFlag
	browseErr  error
	guideErr   error
}

func (f *fakeCatalog) ListBrowse(_ context.Context, bf catalog.BrowseFilter) ([]catalog.Work, error) {
	if f.browseErr != nil {
		return nil, f.browseErr
	}
	var out []catalog.Work
	for _, w := range f.works {
		if w.Status != "approved" {
			continue
		}
		if bf.StrictClean && w.MaxLevel > 0 {
			continue
		}
		if !bf.StrictClean && w.MaxLevel > 1 {
			continue
		}
		if bf.MediaType != "" && w.MediaType != strings.ToLower(bf.MediaType) {
			continue
		}
		if bf.Exception != "" && !w.Exceptions[bf.Exception] {
			continue
		}
		out = append(out, w)
	}
	return out, nil
}

func (f *fakeCatalog) SearchWorks(ctx context.Context, sf catalog.SearchFilter) ([]catalog.Work, error) {
	normQ := search.Normalize(sf.Query)
	if normQ == "" {
		return f.ListBrowse(ctx, catalog.BrowseFilter{
			MediaType:   sf.MediaType,
			StrictClean: sf.StrictClean,
			Limit:       sf.Limit,
			Offset:      sf.Offset,
		})
	}
	var out []catalog.Work
	for _, w := range f.works {
		if w.Status != "approved" {
			continue
		}
		if sf.StrictClean && w.MaxLevel > 0 {
			continue
		}
		if sf.MediaType != "" && w.MediaType != strings.ToLower(sf.MediaType) {
			continue
		}
		blob := search.BuildBlob(w.TitleCKB, w.TitleKMR, w.TitleEN, w.TitleAR, w.TitleJA, w.TitleRomaji)
		if strings.Contains(blob, normQ) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeCatalog) ListFeatured(_ context.Context, limit int) ([]catalog.Work, error) {
	var out []catalog.Work
	for _, w := range f.works {
		if w.Status == "approved" && w.IsFeatured && w.MaxLevel <= 1 {
			out = append(out, w)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeCatalog) GetBySlug(_ context.Context, slug string) (*catalog.Work, error) {
	for i := range f.works {
		if f.works[i].Slug == slug && f.works[i].Status == "approved" {
			cp := f.works[i]
			return &cp, nil
		}
	}
	return nil, catalog.ErrNotFound
}

func (f *fakeCatalog) ListGuideFlags(_ context.Context, includeInactive bool) ([]catalog.GuideFlag, error) {
	if f.guideErr != nil {
		return nil, f.guideErr
	}
	var out []catalog.GuideFlag
	for _, gf := range f.guideFlags {
		if includeInactive || gf.Active {
			out = append(out, gf)
		}
	}
	return out, nil
}

func (f *fakeCatalog) SetPosterPath(_ context.Context, workID int64, posterPath string) error {
	for i := range f.works {
		if f.works[i].ID == workID {
			f.works[i].PosterPath = posterPath
			return nil
		}
	}
	return catalog.ErrNotFound
}

func (f *fakeCatalog) SetFeatured(_ context.Context, workID int64, featured bool, order int, kurdolphinURL string) error {
	for i := range f.works {
		if f.works[i].ID == workID {
			if featured && f.works[i].MaxLevel > 1 {
				return catalog.ErrFeaturedLevelTooHigh
			}
			f.works[i].IsFeatured = featured
			f.works[i].FeaturedOrder = order
			f.works[i].KurdolphinURL = kurdolphinURL
			return nil
		}
	}
	return catalog.ErrNotFound
}

func (f *fakeCatalog) UpsertGuideFlag(_ context.Context, gf catalog.GuideFlag) error {
	for i := range f.guideFlags {
		if f.guideFlags[i].Key == gf.Key {
			f.guideFlags[i] = gf
			return nil
		}
	}
	f.guideFlags = append(f.guideFlags, gf)
	return nil
}

type recordedSubmission struct {
	UserID  *int64
	IPHash  string
	Payload moderation.SubmissionPayload
}

type recordedReport struct {
	WorkID         int64
	ReporterUserID *int64
	IPHash         string
	Reason         string
	SuggestedFlags map[string]catalog.FlagEntry
}

type fakeModeration struct {
	mu             sync.Mutex
	submissions    []recordedSubmission
	reports        []recordedReport
	pendingSubs    []moderation.Submission
	activity       []moderation.Activity
	approvedRecent int
	helpers        map[string]moderation.HelperSummary
	existingExt    map[string]bool
	validFlags     map[string]bool
	validEx        map[string]bool
	nextSubID      int64
	nextReportID   int64
}

func (m *fakeModeration) CreateSubmission(_ context.Context, userID *int64, ipHash string, p moderation.SubmissionPayload) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(p.TitleCKB) == "" && strings.TrimSpace(p.TitleKMR) == "" &&
		strings.TrimSpace(p.TitleEN) == "" && strings.TrimSpace(p.TitleAR) == "" &&
		strings.TrimSpace(p.TitleJA) == "" && strings.TrimSpace(p.TitleRomaji) == "" {
		return 0, moderation.ErrInvalidSubmission
	}
	if err := catalog.ValidateFlags(p.Flags, m.validFlags); err != nil {
		return 0, err
	}
	if err := catalog.ValidateExceptions(p.Exceptions, m.validEx); err != nil {
		return 0, err
	}
	if p.TargetWorkID == nil && p.ExternalSource != "" && p.ExternalSource != "manual" {
		key := p.ExternalSource + ":" + p.ExternalID
		if m.existingExt[key] {
			return 0, moderation.ErrDuplicateExternalWork
		}
	}
	m.nextSubID++
	m.submissions = append(m.submissions, recordedSubmission{
		UserID:  userID,
		IPHash:  ipHash,
		Payload: p,
	})
	return m.nextSubID, nil
}

func (m *fakeModeration) CountPendingSubmissions(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.submissions), nil
}

func (m *fakeModeration) CountPendingReports(_ context.Context) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.reports), nil
}

func (m *fakeModeration) CountPendingReviews(_ context.Context) (int, error) {
	return 0, nil
}

func (m *fakeModeration) ListPendingReviews(_ context.Context, _ int) ([]moderation.Review, error) {
	return nil, nil
}

func (m *fakeModeration) UpsertReview(_ context.Context, _, _ int64, flags map[string]catalog.FlagEntry, _ string) (int64, error) {
	if err := catalog.ValidateFlags(flags, m.validFlags); err != nil {
		return 0, err
	}
	return 1, nil
}

func (m *fakeModeration) GetReviewForUser(_ context.Context, _, _ int64) (*moderation.Review, error) {
	return nil, moderation.ErrNotFound
}

func (m *fakeModeration) ListApprovedReviews(_ context.Context, _ int64, _ int) ([]moderation.Review, error) {
	return nil, nil
}

func (m *fakeModeration) ApproveReview(_ context.Context, _, _ int64) (int64, string, error) {
	return 0, "", nil
}

func (m *fakeModeration) RejectReview(_ context.Context, _, _ int64) error {
	return nil
}

func (m *fakeModeration) ListRecentActivity(_ context.Context, limit int) ([]moderation.Activity, error) {
	if len(m.activity) > limit {
		return m.activity[:limit], nil
	}
	return m.activity, nil
}

func (m *fakeModeration) CountApprovedRecent(_ context.Context, _ int) (int, error) {
	return m.approvedRecent, nil
}

func (m *fakeModeration) CountPendingSubmissionsBefore(_ context.Context, createdAt time.Time, id int64) (int, error) {
	n := 0
	for _, s := range m.pendingSubs {
		if s.CreatedAt.Before(createdAt) || (s.CreatedAt.Equal(createdAt) && s.ID < id) {
			n++
		}
	}
	return n, nil
}

func (m *fakeModeration) ListPendingSubmissions(_ context.Context, _ int) ([]moderation.Submission, error) {
	return nil, nil
}

func (m *fakeModeration) GetSubmission(_ context.Context, _ int64) (*moderation.Submission, error) {
	return nil, moderation.ErrNotFound
}

func (m *fakeModeration) ApproveSubmission(_ context.Context, _, _ int64, _ moderation.ApproveOverrides) (int64, string, string, error) {
	return 0, "", "", moderation.ErrNotFound
}

func (m *fakeModeration) RejectSubmission(_ context.Context, _, _ int64, _ string) error {
	return nil
}

func (m *fakeModeration) CreateReport(_ context.Context, workID int64, reporterUserID *int64, ipHash, reason string, suggested map[string]catalog.FlagEntry) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(reason) == "" {
		return 0, moderation.ErrInvalidReport
	}
	if len(suggested) > 0 {
		if err := catalog.ValidateFlags(suggested, m.validFlags); err != nil {
			return 0, err
		}
	}
	m.nextReportID++
	m.reports = append(m.reports, recordedReport{
		WorkID:         workID,
		ReporterUserID: reporterUserID,
		IPHash:         ipHash,
		Reason:         reason,
		SuggestedFlags: suggested,
	})
	return m.nextReportID, nil
}

func (m *fakeModeration) ListPendingReports(_ context.Context, _ int) ([]moderation.Report, error) {
	return nil, nil
}

func (m *fakeModeration) ResolveReport(_ context.Context, _, _ int64, _ string) error {
	return nil
}

func (m *fakeModeration) ListLeaderboard(_ context.Context, limit int) ([]moderation.HelperSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []moderation.HelperSummary
	for _, h := range m.helpers {
		if h.ApprovedCount > 0 {
			out = append(out, h)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *fakeModeration) GetHelperProfile(_ context.Context, username string) (*moderation.HelperSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm := strings.ToLower(strings.TrimSpace(username))
	if h, ok := m.helpers[norm]; ok {
		cp := h
		return &cp, nil
	}
	return nil, moderation.ErrNotFound
}

type fakeSettings struct {
	values map[string]string
}

func (s *fakeSettings) Get(_ context.Context, key string) (string, error) {
	return s.values[key], nil
}

func (s *fakeSettings) GetMaskedList(_ context.Context) ([]settings.SettingView, error) {
	return nil, nil
}

func (s *fakeSettings) SaveBulk(_ context.Context, updates map[string]string) error {
	for k, v := range updates {
		s.values[k] = v
	}
	return nil
}

type fakeMetadata struct {
	results        []metadata.LookupResult
	err            error
	translatedText string
	translateErr   error
}

func (m *fakeMetadata) Search(_ context.Context, mediaType, query string) ([]metadata.LookupResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	switch mediaType {
	case "anime", "manga", "movie", "series", "game", "book":
	default:
		return nil, metadata.ErrUnsupportedMediaType
	}
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	return m.results, nil
}

func (m *fakeMetadata) TranslateDraft(_ context.Context, text, targetLang string) (string, error) {
	if m.translateErr != nil {
		return "", m.translateErr
	}
	return m.translatedText, nil
}

type fakeAuth struct {
	mu       sync.Mutex
	users    map[string]*auth.User
	pwds     map[string]string
	sessions map[string]*auth.User
	nextID   int64
}

func newFakeAuth() *fakeAuth {
	return &fakeAuth{
		users:    make(map[string]*auth.User),
		pwds:     make(map[string]string),
		sessions: make(map[string]*auth.User),
		nextID:   10,
	}
}

func (a *fakeAuth) CreateUser(_ context.Context, username, displayName, email, password, role string) (*auth.User, error) {
	norm, err := auth.NormalizeUsername(username)
	if err != nil {
		return nil, err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") || password == "" {
		return nil, errors.New("valid email and password required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.users[norm]; exists {
		return nil, auth.ErrUserExists
	}
	for _, u := range a.users {
		if strings.EqualFold(u.Email, email) {
			return nil, auth.ErrUserExists
		}
	}
	a.nextID++
	u := &auth.User{
		ID:          a.nextID,
		Username:    norm,
		DisplayName: displayName,
		Email:       email,
		Role:        role,
	}
	a.users[norm] = u
	a.pwds[norm] = password
	return u, nil
}

func (a *fakeAuth) Authenticate(_ context.Context, ident, password string) (*auth.User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	norm := strings.ToLower(strings.TrimSpace(ident))
	for uname, u := range a.users {
		if uname == norm || strings.EqualFold(u.Email, norm) {
			if a.pwds[uname] == password {
				cp := *u
				return &cp, nil
			}
			return nil, auth.ErrInvalidCredentials
		}
	}
	return nil, auth.ErrInvalidCredentials
}

func (a *fakeAuth) CreateSession(_ context.Context, userID int64, _ time.Duration) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, u := range a.users {
		if u.ID == userID {
			tok := "sess-" + u.Username
			cp := *u
			a.sessions[tok] = &cp
			return tok, nil
		}
	}
	return "", errors.New("unknown user")
}

func (a *fakeAuth) GetSessionUser(_ context.Context, rawToken string) (*auth.User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u, ok := a.sessions[rawToken]
	if !ok {
		return nil, nil
	}
	cp := *u
	return &cp, nil
}

func (a *fakeAuth) DeleteSession(_ context.Context, rawToken string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, rawToken)
	return nil
}

func (a *fakeAuth) UpdatePassword(_ context.Context, userID int64, oldPassword, newPassword string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for uname, u := range a.users {
		if u.ID == userID {
			if a.pwds[uname] != oldPassword {
				return auth.ErrInvalidCredentials
			}
			if len(newPassword) < 8 {
				return errors.New("password too short")
			}
			a.pwds[uname] = newPassword
			return nil
		}
	}
	return auth.ErrInvalidSession
}

type fakePosters struct{}

func (fakePosters) SaveFromURL(_ context.Context, workID int64, _ string) (string, error) {
	return "", nil
}

func (fakePosters) SaveFromUpload(_ int64, _ io.Reader) (string, error) {
	return "", nil
}

func newTestFixtures(t *testing.T) (http.Handler, *fakeCatalog, *fakeModeration, *fakeSettings, *fakeMetadata, *fakeAuth, string) {
	t.Helper()
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatalf("i18n.NewBundle: %v", err)
	}

	cat := &fakeCatalog{
		guideFlags: []catalog.GuideFlag{
			{
				Key:       "blasphemy",
				Category:  "creedal",
				SortOrder: 10,
				Labels: map[string]string{
					"ckb": "کوفری و بێڕێزی",
					"en":  "Blasphemy & Creedal Issues",
				},
				Descriptions: map[string]string{
					"ckb": "گاڵتەکردن بە ئایین",
					"en":  "Mocking religion or creedal violations.",
				},
				Active: true,
			},
			{
				Key:       "shocking",
				Category:  "moral",
				SortOrder: 60,
				Labels: map[string]string{
					"ckb": "توندوتیژیی سەخت",
					"en":  "Shocking & Graphic Content",
				},
				Descriptions: map[string]string{
					"ckb": "خوێنڕشتنی قێزەون",
					"en":  "Graphic gore and cruelty.",
				},
				Active: true,
			},
			{
				Key:       "no_music",
				Category:  "exception",
				SortOrder: 120,
				Labels: map[string]string{
					"ckb": "بێ مۆسیقا و گۆرانی",
					"en":  "No Music",
				},
				Descriptions: map[string]string{
					"ckb": "بەرهەمەکە بێ مۆسیقایە",
					"en":  "Free of music and songs.",
				},
				Active: true,
			},
		},
		works: []catalog.Work{
			{
				ID:            1,
				Slug:          "clean-journey-1",
				MediaType:     "anime",
				TitleCKB:      "گەشتی پاک",
				TitleEN:       "Clean Journey",
				SynopsisCKB:   "چیرۆکێکی پاک و خێزانی.",
				SynopsisEN:    "A clean family adventure.",
				Genres:        []string{"Adventure", "Family"},
				ReleaseYear:   2022,
				LengthLabel:   "12 eps",
				PosterPath:    "/posters/1.jpg",
				Flags:         map[string]catalog.FlagEntry{},
				Exceptions:    map[string]bool{"no_music": true},
				MaxLevel:      0,
				IsFeatured:    true,
				FeaturedOrder: 1,
				KurdolphinURL: "https://kurdolphin.example/watch/clean-journey",
				GuideVersion:  1,
				Status:        "approved",
				Helpers: []catalog.HelperCredit{
					{Username: "ari", DisplayName: "Ari Kurdish", ContributionType: "initial"},
				},
			},
			{
				ID:          2,
				Slug:        "mild-mystery-2",
				MediaType:   "movie",
				TitleCKB:    "نهێنی تێپەڕ",
				TitleEN:     "Mild Mystery",
				SynopsisEN:  "A mystery with one mild passing scene.",
				ReleaseYear: 2021,
				Flags: map[string]catalog.FlagEntry{
					"shocking": {Level: 1, Note: "Brief scary scene at 14:20"},
				},
				Exceptions: map[string]bool{},
				MaxLevel:   1,
				Status:     "approved",
			},
			{
				ID:            4,
				Slug:          "featured-mild-4",
				MediaType:     "series",
				TitleCKB:      "زنجیرەی هەڵبژێردراوی تێپەڕ",
				TitleEN:       "Featured Mild Series",
				ReleaseYear:   2020,
				Flags:         map[string]catalog.FlagEntry{"shocking": {Level: 1}},
				Exceptions:    map[string]bool{},
				MaxLevel:      1,
				IsFeatured:    true,
				FeaturedOrder: 2,
				KurdolphinURL: "https://kurdolphin.example/watch/featured-mild",
				Status:        "approved",
			},
			{
				ID:             3,
				Slug:           "attack-on-titan-3",
				MediaType:      "anime",
				ExternalSource: "anilist",
				ExternalID:     "16498",
				TitleCKB:       "هێرش بۆ سەر تایتانەکان",
				TitleEN:        "Attack on Titan",
				TitleJA:        "進撃の巨人",
				TitleRomaji:    "Shingeki no Kyojin",
				SynopsisEN:     "Humanity fights giant titans.",
				ReleaseYear:    2013,
				LengthLabel:    "25 eps",
				Flags: map[string]catalog.FlagEntry{
					"shocking": {Level: 3, Note: "Persistent graphic violence throughout"},
				},
				Exceptions: map[string]bool{},
				MaxLevel:   3,
				Status:     "approved",
			},
		},
	}

	mod := &fakeModeration{
		validFlags: map[string]bool{"blasphemy": true, "shocking": true},
		validEx:    map[string]bool{"no_music": true},
		existingExt: map[string]bool{
			"anilist:16498": true,
		},
		helpers: map[string]moderation.HelperSummary{
			"ari": {
				UserID:        1,
				Username:      "ari",
				DisplayName:   "Ari Kurdish",
				Bio:           "Reviewing clean anime for Kurdish families.",
				ApprovedCount: 5,
				Works:         []catalog.Work{cat.works[0]},
			},
		},
	}

	set := &fakeSettings{
		values: map[string]string{
			"kurdolphin_banner_text": "سەیری بەرهەمە پاکەکان بکە لە کوردۆڵفین",
			"kurdolphin_banner_url":  "https://kurdolphin.example/clean",
			"translate_api_key":      "test-translate-key",
		},
	}

	meta := &fakeMetadata{
		results: []metadata.LookupResult{
			{
				ExternalSource: "anilist",
				ExternalID:     "99999",
				MediaType:      "anime",
				TitleEN:        "Test Anime",
				TitleJA:        "テスト",
				ReleaseYear:    2024,
				LengthLabel:    "12 eps",
				PosterURL:      "https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/99999.jpg",
			},
		},
		translatedText: "وەرگێڕانی تاقیکاری",
	}

	authFake := newFakeAuth()
	dataDir := t.TempDir()

	router := handlers.NewRouter(handlers.Deps{
		Auth:          authFake,
		Settings:      set,
		I18N:          bundle,
		Catalog:       cat,
		Moderation:    mod,
		Metadata:      meta,
		Posters:       fakePosters{},
		DataDir:       dataDir,
		AppSecret:     []byte("0123456789abcdef0123456789abcdef"),
		CookieSecure:  false,
		SubmitLimiter: auth.NewRateLimiter(20, time.Minute),
		LookupLimiter: auth.NewRateLimiter(20, time.Minute),
	})

	return router, cat, mod, set, meta, authFake, dataDir
}

func fetchCSRF(t *testing.T, handler http.Handler, path string, cookies ...*http.Cookie) (string, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
	}
	var csrfTok string
	resCookies := rec.Result().Cookies()
	for _, c := range resCookies {
		if c.Name == auth.CSRFCookieName {
			csrfTok = c.Value
		}
	}
	if csrfTok == "" {
		for _, c := range cookies {
			if c.Name == auth.CSRFCookieName {
				csrfTok = c.Value
			}
		}
	}
	if csrfTok == "" {
		t.Fatalf("missing %s cookie on GET %s", auth.CSRFCookieName, path)
	}
	return csrfTok, resCookies
}

func TestHomeRendersCKBRTLAndExcludesLevel2And3(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `lang="ckb"`) || !strings.Contains(body, `dir="rtl"`) {
		t.Fatalf("expected lang=\"ckb\" dir=\"rtl\" in home response")
	}
	if !strings.Contains(body, "گەشتی پاک") {
		t.Fatalf("expected Level 0 featured work on home page")
	}
	if !strings.Contains(body, "نهێنی تێپەڕ") || !strings.Contains(body, "زنجیرەی هەڵبژێردراوی تێپەڕ") {
		t.Fatalf("expected Level 1 browse and featured works on default home page")
	}
	if !strings.Contains(body, "سەیری بەرهەمە پاکەکان بکە لە کوردۆڵفین") {
		t.Fatalf("expected Kurdolphin banner text on home page")
	}
	if strings.Contains(body, "Attack on Titan") || strings.Contains(body, "هێرش بۆ سەر تایتانەکان") {
		t.Fatalf("Level 3 work MUST NOT appear on home page")
	}

	// StrictClean (?strict=1) must exclude Level 1 works from BOTH featured and browse.
	reqStrict := httptest.NewRequest(http.MethodGet, "/?strict=1", nil)
	recStrict := httptest.NewRecorder()
	router.ServeHTTP(recStrict, reqStrict)
	if recStrict.Code != http.StatusOK {
		t.Fatalf("GET /?strict=1 status = %d, want 200", recStrict.Code)
	}
	strictBody := recStrict.Body.String()
	if !strings.Contains(strictBody, "گەشتی پاک") {
		t.Fatalf("expected Level 0 work in strict mode")
	}
	if strings.Contains(strictBody, "نهێنی تێپەڕ") {
		t.Fatalf("Level 1 browse work must be excluded when strict=1")
	}
	if strings.Contains(strictBody, "زنجیرەی هەڵبژێردراوی تێپەڕ") {
		t.Fatalf("Level 1 featured work must be excluded when strict=1")
	}
}

func TestEnglishSearchRevealsLevel3AndPunctuationFallsBackToSafeBrowse(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	req := httptest.NewRequest(http.MethodGet, "/en/search?q=Attack", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /en/search?q=Attack status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `lang="en"`) || !strings.Contains(body, `dir="ltr"`) {
		t.Fatalf("expected lang=\"en\" dir=\"ltr\" on /en/search")
	}
	if !strings.Contains(body, "Attack on Titan") {
		t.Fatalf("expected Level 3 match on direct search")
	}
	if !strings.Contains(body, "Sensitive Content") && !strings.Contains(body, "Level 3") {
		t.Fatalf("expected explicit warning badge on Level 3 search match")
	}

	// Punctuation-only query must fall back to max_level <= 1 safe browse.
	reqPunct := httptest.NewRequest(http.MethodGet, "/en/search?q=???", nil)
	recPunct := httptest.NewRecorder()
	router.ServeHTTP(recPunct, reqPunct)
	if recPunct.Code != http.StatusOK {
		t.Fatalf("GET /en/search?q=??? status = %d, want 200", recPunct.Code)
	}
	punctBody := recPunct.Body.String()
	if strings.Contains(punctBody, "Attack on Titan") {
		t.Fatalf("punctuation-only search MUST NOT reveal Level 3 work")
	}
	if !strings.Contains(punctBody, "Clean Journey") {
		t.Fatalf("punctuation-only search should fall back to safe browse")
	}

	// JSON live search endpoint obeys the exact same rule.
	reqAPI := httptest.NewRequest(http.MethodGet, "/api/search?q=Attack&lang=en", nil)
	recAPI := httptest.NewRecorder()
	router.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusOK {
		t.Fatalf("GET /api/search status = %d, want 200", recAPI.Code)
	}
	if !strings.Contains(recAPI.Body.String(), "Attack on Titan") {
		t.Fatalf("expected Attack on Titan in /api/search?q=Attack")
	}

	reqAPIPunct := httptest.NewRequest(http.MethodGet, "/api/search?q=???", nil)
	recAPIPunct := httptest.NewRecorder()
	router.ServeHTTP(recAPIPunct, reqAPIPunct)
	if recAPIPunct.Code != http.StatusOK {
		t.Fatalf("GET /api/search?q=??? status = %d, want 200", recAPIPunct.Code)
	}
	if strings.Contains(recAPIPunct.Body.String(), "Attack on Titan") {
		t.Fatalf("/api/search?q=??? MUST NOT leak Level 3 work")
	}
}

func TestSubmitAnonymousValidationCSRFHoneypotAndRateLimit(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatal(err)
	}
	router, _, mod, _, _, _, dataDir := newTestFixtures(t)
	_ = bundle

	// 1. Missing CSRF -> 403
	formNoCSRF := url.Values{
		"media_type":     {"anime"},
		"title_en":       {"No CSRF Work"},
		"flag_blasphemy": {"0"},
	}
	reqNoCSRF := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formNoCSRF.Encode()))
	reqNoCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recNoCSRF := httptest.NewRecorder()
	router.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF POST /submit status = %d, want 403", recNoCSRF.Code)
	}

	csrfTok, cookies := fetchCSRF(t, router, "/submit")

	// 2. Honeypot populated -> 400 and no submission stored
	formHP := url.Values{
		"csrf_token":     {csrfTok},
		"hp_website":     {"https://spam.invalid"},
		"media_type":     {"anime"},
		"title_en":       {"Spam Work"},
		"flag_blasphemy": {"0"},
	}
	reqHP := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formHP.Encode()))
	reqHP.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqHP.AddCookie(c)
	}
	recHP := httptest.NewRecorder()
	router.ServeHTTP(recHP, reqHP)
	if recHP.Code != http.StatusBadRequest {
		t.Fatalf("honeypot POST /submit status = %d, want 400", recHP.Code)
	}
	if len(mod.submissions) != 0 {
		t.Fatalf("honeypot should not create submission")
	}

	// 3. Invalid flag level (4) -> 400
	formBadFlag := url.Values{
		"csrf_token":     {csrfTok},
		"media_type":     {"anime"},
		"title_en":       {"Bad Flag Work"},
		"flag_blasphemy": {"4"},
	}
	reqBad := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formBadFlag.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqBad.AddCookie(c)
	}
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid flag level POST /submit status = %d, want 400", recBad.Code)
	}

	// 4. Valid anonymous multipart submit with PNG poster upload -> 303 & pending file stored
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	_ = mw.WriteField("csrf_token", csrfTok)
	_ = mw.WriteField("media_type", "anime")
	_ = mw.WriteField("external_source", "manual")
	_ = mw.WriteField("title_ckb", "کوردستان")
	_ = mw.WriteField("title_en", "Kurdish Story")
	_ = mw.WriteField("flag_blasphemy", "0")
	_ = mw.WriteField("flag_shocking", "1")
	_ = mw.WriteField("note_shocking", "Minor battle scene")
	_ = mw.WriteField("exception_no_music", "1")
	fw, err := mw.CreateFormFile("poster_file", "cover.png")
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 16, G: 185, B: 129, A: 255})
	if err := png.Encode(fw, img); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	reqOK := httptest.NewRequest(http.MethodPost, "/submit", &mbuf)
	reqOK.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		reqOK.AddCookie(c)
	}
	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusSeeOther && recOK.Code != http.StatusCreated {
		t.Fatalf("valid POST /submit status = %d, want 303 or 201 (body: %s)", recOK.Code, recOK.Body.String())
	}
	if len(mod.submissions) != 1 {
		t.Fatalf("expected 1 submission, got %d", len(mod.submissions))
	}
	sub := mod.submissions[0]
	if sub.UserID != nil {
		t.Fatalf("expected anonymous submission UserID nil, got %v", *sub.UserID)
	}
	if sub.Payload.Flags["shocking"].Level != 1 || sub.Payload.Flags["shocking"].Note != "Minor battle scene" {
		t.Fatalf("unexpected flags stored: %+v", sub.Payload.Flags)
	}
	if !sub.Payload.Exceptions["no_music"] {
		t.Fatalf("expected exception no_music=true")
	}
	if !strings.HasPrefix(sub.Payload.PosterURL, "pending:") {
		t.Fatalf("expected pending poster URL, got %q", sub.Payload.PosterURL)
	}
	pendingFile := strings.TrimPrefix(sub.Payload.PosterURL, "pending:")
	if _, err := os.Stat(filepath.Join(dataDir, "pending", pendingFile)); err != nil {
		t.Fatalf("expected pending poster file on disk: %v", err)
	}

	// 5. Duplicate external_source + external_id -> 409 Conflict
	formDup := url.Values{
		"csrf_token":      {csrfTok},
		"media_type":      {"anime"},
		"external_source": {"anilist"},
		"external_id":     {"16498"},
		"title_en":        {"Attack on Titan"},
		"flag_blasphemy":  {"0"},
		"flag_shocking":   {"3"},
	}
	reqDup := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(formDup.Encode()))
	reqDup.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqDup.AddCookie(c)
	}
	recDup := httptest.NewRecorder()
	router.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusSeeOther {
		t.Fatalf("duplicate external work status = %d, want 303 redirect", recDup.Code)
	}
	if loc := recDup.Header().Get("Location"); !strings.Contains(loc, "/work/attack-on-titan-3?exists=1#reviews") {
		t.Fatalf("duplicate external work location = %q, want existing work page", loc)
	}

	// 6. Rate limiting -> 429 Too Many Requests
	limitedRouter := handlers.NewRouter(handlers.Deps{
		Auth:          newFakeAuth(),
		Settings:      &fakeSettings{values: map[string]string{}},
		I18N:          bundle,
		Catalog:       &fakeCatalog{},
		Moderation:    mod,
		Metadata:      &fakeMetadata{},
		Posters:       fakePosters{},
		DataDir:       t.TempDir(),
		AppSecret:     []byte("0123456789abcdef0123456789abcdef"),
		SubmitLimiter: auth.NewRateLimiter(1, time.Minute),
	})
	tok2, c2 := fetchCSRF(t, limitedRouter, "/submit")
	for i := 0; i < 2; i++ {
		f := url.Values{"csrf_token": {tok2}, "media_type": {"anime"}, "title_en": {"Rate Test"}, "flag_blasphemy": {"0"}, "flag_shocking": {"0"}}
		r := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader(f.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "203.0.113.9:1234"
		for _, c := range c2 {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		limitedRouter.ServeHTTP(w, r)
		if i == 0 && w.Code != http.StatusSeeOther {
			t.Fatalf("1st rate-limited submit = %d, want 303", w.Code)
		}
		if i == 1 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("2nd rate-limited submit = %d, want 429", w.Code)
		}
	}
}

func TestWorkDetailAndReportCreation(t *testing.T) {
	router, _, mod, _, _, _, _ := newTestFixtures(t)

	// GET /en/work/clean-journey-1
	req := httptest.NewRequest(http.MethodGet, "/en/work/clean-journey-1", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /en/work/clean-journey-1 status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Clean Journey") || !strings.Contains(body, "Ari Kurdish") {
		t.Fatalf("expected work title and credited helper on work detail page")
	}
	if !strings.Contains(body, "https://kurdolphin.example/watch/clean-journey") {
		t.Fatalf("expected Kurdolphin CTA link on work detail page")
	}

	// POST /en/work/clean-journey-1/report
	csrfTok, cookies := fetchCSRF(t, router, "/en/work/clean-journey-1")
	form := url.Values{
		"csrf_token": {csrfTok},
		"reason":     {"Episode 3 contains mild background music"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/en/work/clean-journey-1/report", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /en/work/clean-journey-1/report status = %d, want 303", postRec.Code)
	}
	if len(mod.reports) != 1 {
		t.Fatalf("expected 1 report created, got %d", len(mod.reports))
	}
	if mod.reports[0].WorkID != 1 || !strings.Contains(mod.reports[0].Reason, "Episode 3") {
		t.Fatalf("unexpected report recorded: %+v", mod.reports[0])
	}
}

func TestHelpersLeaderboardAndProfile(t *testing.T) {
	router, _, _, _, _, _, _ := newTestFixtures(t)

	req := httptest.NewRequest(http.MethodGet, "/en/helpers", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /en/helpers status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Ari Kurdish") || !strings.Contains(rec.Body.String(), "5") {
		t.Fatalf("expected helper name and approved count on leaderboard")
	}

	reqProf := httptest.NewRequest(http.MethodGet, "/en/helpers/ari", nil)
	recProf := httptest.NewRecorder()
	router.ServeHTTP(recProf, reqProf)
	if recProf.Code != http.StatusOK {
		t.Fatalf("GET /en/helpers/ari status = %d, want 200", recProf.Code)
	}
	profBody := recProf.Body.String()
	if !strings.Contains(profBody, "Ari Kurdish") || !strings.Contains(profBody, "Clean Journey") {
		t.Fatalf("expected helper profile bio and credited works")
	}

	reqMissing := httptest.NewRequest(http.MethodGet, "/en/helpers/nonexistent", nil)
	recMissing := httptest.NewRecorder()
	router.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("GET /en/helpers/nonexistent status = %d, want 404", recMissing.Code)
	}
}

func TestGuideAboutStaticHealthzPostersAndAuthFlow(t *testing.T) {
	router, _, mod, _, _, _, dataDir := newTestFixtures(t)

	// /healthz
	recH := httptest.NewRecorder()
	router.ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recH.Code != http.StatusOK || strings.TrimSpace(recH.Body.String()) != "ok" {
		t.Fatalf("/healthz = %d %q, want 200 ok", recH.Code, recH.Body.String())
	}

	// /static/css/app.css & /static/js/app.js
	for _, p := range []string{"/static/css/app.css", "/static/js/app.js"} {
		recS := httptest.NewRecorder()
		router.ServeHTTP(recS, httptest.NewRequest(http.MethodGet, p, nil))
		if recS.Code != http.StatusOK || recS.Body.Len() == 0 {
			t.Fatalf("GET %s = %d (len %d), want 200 non-empty", p, recS.Code, recS.Body.Len())
		}
	}

	// /posters/{file} strict safety
	postersDir := filepath.Join(dataDir, "posters")
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(postersDir, "1.jpg"), []byte("fakejpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	recP := httptest.NewRecorder()
	router.ServeHTTP(recP, httptest.NewRequest(http.MethodGet, "/posters/1.jpg", nil))
	if recP.Code != http.StatusOK {
		t.Fatalf("GET /posters/1.jpg = %d, want 200", recP.Code)
	}
	for _, bad := range []string{"/posters/..%2Fsecret.jpg", "/posters/abc.jpg", "/posters/1.png", "/posters/999.jpg"} {
		recBad := httptest.NewRecorder()
		router.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, bad, nil))
		if recBad.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", bad, recBad.Code)
		}
	}

	// /guide & /about
	recG := httptest.NewRecorder()
	router.ServeHTTP(recG, httptest.NewRequest(http.MethodGet, "/en/guide", nil))
	if recG.Code != http.StatusOK || !strings.Contains(recG.Body.String(), "Blasphemy") {
		t.Fatalf("GET /en/guide failed or missing dynamic guide_flags")
	}
	recA := httptest.NewRecorder()
	router.ServeHTTP(recA, httptest.NewRequest(http.MethodGet, "/kmr/about", nil))
	if recA.Code != http.StatusOK || !strings.Contains(recA.Body.String(), `lang="kmr"`) || !strings.Contains(recA.Body.String(), `dir="ltr"`) {
		t.Fatalf("GET /kmr/about failed RTL/LTR or locale check")
	}

	// /api/lookup & /api/translate-draft
	recL := httptest.NewRecorder()
	router.ServeHTTP(recL, httptest.NewRequest(http.MethodGet, "/api/lookup?type=anime&q=Test", nil))
	if recL.Code != http.StatusOK {
		t.Fatalf("GET /api/lookup = %d, want 200", recL.Code)
	}
	var lookupResp struct {
		Results []metadata.LookupResult `json:"results"`
	}
	if err := json.Unmarshal(recL.Body.Bytes(), &lookupResp); err != nil || len(lookupResp.Results) != 1 {
		t.Fatalf("unexpected lookup JSON: %v %s", err, recL.Body.String())
	}

	csrfTok, cookies := fetchCSRF(t, router, "/submit")
	trBody := `{"text":"Hello world","target":"ckb"}`
	reqT := httptest.NewRequest(http.MethodPost, "/api/translate-draft", strings.NewReader(trBody))
	reqT.Header.Set("Content-Type", "application/json")
	reqT.Header.Set(auth.CSRFHeaderName, csrfTok)
	for _, c := range cookies {
		reqT.AddCookie(c)
	}
	recT := httptest.NewRecorder()
	router.ServeHTTP(recT, reqT)
	if recT.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /api/translate-draft = %d %s, want 401 (paid/quota API needs sign-in)", recT.Code, recT.Body.String())
	}

	// Register -> session cookie -> authenticated submit credits helper -> logout
	regTok, regCookies := fetchCSRF(t, router, "/en/register")
	regForm := url.Values{
		"csrf_token":   {regTok},
		"username":     {"Helper_Two"},
		"display_name": {"Helper Two"},
		"email":        {"helper2@example.com"},
		"password":     {"strongpassword123"},
	}
	reqReg := httptest.NewRequest(http.MethodPost, "/en/register", strings.NewReader(regForm.Encode()))
	reqReg.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range regCookies {
		reqReg.AddCookie(c)
	}
	recReg := httptest.NewRecorder()
	router.ServeHTTP(recReg, reqReg)
	if recReg.Code != http.StatusSeeOther {
		t.Fatalf("POST /en/register = %d, want 303 (body: %s)", recReg.Code, recReg.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range recReg.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected session cookie after register")
	}

	trTok, trCookies := fetchCSRF(t, router, "/en/submit", sessionCookie)
	reqT2 := httptest.NewRequest(http.MethodPost, "/api/translate-draft", strings.NewReader(trBody))
	reqT2.Header.Set("Content-Type", "application/json")
	reqT2.Header.Set(auth.CSRFHeaderName, trTok)
	reqT2.AddCookie(sessionCookie)
	for _, c := range trCookies {
		reqT2.AddCookie(c)
	}
	recT2 := httptest.NewRecorder()
	router.ServeHTTP(recT2, reqT2)
	if recT2.Code != http.StatusOK || !strings.Contains(recT2.Body.String(), "وەرگێڕانی تاقیکاری") {
		t.Fatalf("signed-in POST /api/translate-draft = %d %s, want 200 with translated text", recT2.Code, recT2.Body.String())
	}

	subTok, subCookies := fetchCSRF(t, router, "/en/submit", sessionCookie)
	subForm := url.Values{
		"csrf_token":     {subTok},
		"media_type":     {"book"},
		"title_en":       {"Helper Credited Book"},
		"flag_blasphemy": {"0"},
		"flag_shocking":  {"0"},
	}
	reqSub := httptest.NewRequest(http.MethodPost, "/en/submit", strings.NewReader(subForm.Encode()))
	reqSub.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqSub.AddCookie(sessionCookie)
	for _, c := range subCookies {
		reqSub.AddCookie(c)
	}
	recSub := httptest.NewRecorder()
	router.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusSeeOther {
		t.Fatalf("authenticated POST /en/submit = %d, want 303", recSub.Code)
	}
	if len(mod.submissions) == 0 || mod.submissions[len(mod.submissions)-1].UserID == nil {
		t.Fatalf("expected authenticated submission to record helper UserID")
	}

	// Logout clears session cookie
	outTok, outCookies := fetchCSRF(t, router, "/en/", sessionCookie)
	outForm := url.Values{"csrf_token": {outTok}}
	reqOut := httptest.NewRequest(http.MethodPost, "/en/logout", strings.NewReader(outForm.Encode()))
	reqOut.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOut.AddCookie(sessionCookie)
	for _, c := range outCookies {
		reqOut.AddCookie(c)
	}
	recOut := httptest.NewRecorder()
	router.ServeHTTP(recOut, reqOut)
	if recOut.Code != http.StatusSeeOther {
		t.Fatalf("POST /en/logout = %d, want 303", recOut.Code)
	}
	var cleared bool
	for _, c := range recOut.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expected session cookie cleared on logout")
	}

	// Wrong login -> 401; valid login with unsafe next=//evil.com -> safe redirect to /en
	loginTok, loginCookies := fetchCSRF(t, router, "/en/login")
	badLogin := url.Values{
		"csrf_token":        {loginTok},
		"email_or_username": {"helper_two"},
		"password":          {"wrong-pass"},
	}
	reqBadLogin := httptest.NewRequest(http.MethodPost, "/en/login", strings.NewReader(badLogin.Encode()))
	reqBadLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range loginCookies {
		reqBadLogin.AddCookie(c)
	}
	recBadLogin := httptest.NewRecorder()
	router.ServeHTTP(recBadLogin, reqBadLogin)
	if recBadLogin.Code != http.StatusUnauthorized {
		t.Fatalf("wrong login status = %d, want 401", recBadLogin.Code)
	}

	goodLogin := url.Values{
		"csrf_token":        {loginTok},
		"email_or_username": {"helper_two"},
		"password":          {"strongpassword123"},
		"next":              {"//evil.example"},
	}
	reqGoodLogin := httptest.NewRequest(http.MethodPost, "/en/login", strings.NewReader(goodLogin.Encode()))
	reqGoodLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range loginCookies {
		reqGoodLogin.AddCookie(c)
	}
	recGoodLogin := httptest.NewRecorder()
	router.ServeHTTP(recGoodLogin, reqGoodLogin)
	if recGoodLogin.Code != http.StatusSeeOther || recGoodLogin.Header().Get("Location") != "/en" {
		t.Fatalf("valid login = %d loc=%q, want 303 /en", recGoodLogin.Code, recGoodLogin.Header().Get("Location"))
	}
}

func TestUploadValidationSuggestEditReportGuardsAndLocalized404(t *testing.T) {
	bundle, err := i18n.NewBundle()
	if err != nil {
		t.Fatal(err)
	}
	router, _, mod, _, _, _, _ := newTestFixtures(t)

	// 1. Invalid SVG upload rejected with 400
	csrfTok, cookies := fetchCSRF(t, router, "/submit")
	var svgBuf bytes.Buffer
	mw := multipart.NewWriter(&svgBuf)
	_ = mw.WriteField("csrf_token", csrfTok)
	_ = mw.WriteField("media_type", "anime")
	_ = mw.WriteField("title_en", "SVG Test")
	fw, _ := mw.CreateFormFile("poster_file", "evil.svg")
	_, _ = fw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	_ = mw.Close()

	reqSVG := httptest.NewRequest(http.MethodPost, "/submit", &svgBuf)
	reqSVG.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		reqSVG.AddCookie(c)
	}
	recSVG := httptest.NewRecorder()
	router.ServeHTTP(recSVG, reqSVG)
	if recSVG.Code != http.StatusBadRequest {
		t.Fatalf("SVG upload status = %d, want 400", recSVG.Code)
	}

	// 2. Oversized > 6 MB browser-style form upload (NO X-CSRF-Token header) rejected with 413 Request Entity Too Large
	var bigBuf bytes.Buffer
	mwBig := multipart.NewWriter(&bigBuf)
	_ = mwBig.WriteField("csrf_token", csrfTok)
	_ = mwBig.WriteField("media_type", "anime")
	_ = mwBig.WriteField("title_en", "Huge File")
	fwBig, _ := mwBig.CreateFormFile("poster_file", "huge.png")
	_, _ = fwBig.Write(bytes.Repeat([]byte{'A'}, (6<<20)+1024))
	_ = mwBig.Close()

	reqBig := httptest.NewRequest(http.MethodPost, "/submit", &bigBuf)
	reqBig.Header.Set("Content-Type", mwBig.FormDataContentType())
	for _, c := range cookies {
		reqBig.AddCookie(c)
	}
	recBig := httptest.NewRecorder()
	router.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("browser oversized upload status = %d, want 413", recBig.Code)
	}
	if len(mod.submissions) != 0 {
		t.Fatalf("oversized upload must not create submission")
	}

	// 2b. Oversized POST to non-existent route is capped on root (413 when Content-Length > 1 MB, and chunked capped at 1 MB)
	var notFoundBuf bytes.Buffer
	mwNF := multipart.NewWriter(&notFoundBuf)
	_ = mwNF.WriteField("csrf_token", csrfTok)
	fwNF, _ := mwNF.CreateFormFile("file", "big.bin")
	_, _ = fwNF.Write(bytes.Repeat([]byte{'B'}, (1<<20)+2048))
	_ = mwNF.Close()

	reqNF := httptest.NewRequest(http.MethodPost, "/en/nonexistent", &notFoundBuf)
	reqNF.Header.Set("Content-Type", mwNF.FormDataContentType())
	for _, c := range cookies {
		reqNF.AddCookie(c)
	}
	recNF := httptest.NewRecorder()
	router.ServeHTTP(recNF, reqNF)
	if recNF.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST to 404 path status = %d, want 413", recNF.Code)
	}

	// Chunked (ContentLength = -1) POST > 1 MB to 404 must stop reading at 1 MB via MaxBytesReader
	var chunkBuf bytes.Buffer
	mwChunk := multipart.NewWriter(&chunkBuf)
	_ = mwChunk.WriteField("csrf_token", csrfTok)
	fwChunk, _ := mwChunk.CreateFormFile("file", "chunk.bin")
	_, _ = fwChunk.Write(bytes.Repeat([]byte{'C'}, (2<<20)+2048))
	_ = mwChunk.Close()
	chunkReader := bytes.NewReader(chunkBuf.Bytes())
	reqChunk := httptest.NewRequest(http.MethodPost, "/en/nonexistent", chunkReader)
	reqChunk.ContentLength = -1
	reqChunk.Header.Set("Content-Type", mwChunk.FormDataContentType())
	for _, c := range cookies {
		reqChunk.AddCookie(c)
	}
	recChunk := httptest.NewRecorder()
	router.ServeHTTP(recChunk, reqChunk)
	bytesConsumed := chunkReader.Size() - int64(chunkReader.Len())
	if bytesConsumed > (1<<20)+4096 {
		t.Fatalf("404 chunked POST consumed %d bytes, expected MaxBytesReader cap near 1 MiB", bytesConsumed)
	}
	if recChunk.Code != http.StatusForbidden && recChunk.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized POST to 404 status = %d, want 403 or 413", recChunk.Code)
	}

	// 3. Suggest Edit (?edit=clean-journey-1) pre-populates & submits with TargetWorkID
	reqEditGet := httptest.NewRequest(http.MethodGet, "/en/submit?edit=clean-journey-1", nil)
	recEditGet := httptest.NewRecorder()
	router.ServeHTTP(recEditGet, reqEditGet)
	if recEditGet.Code != http.StatusOK || !strings.Contains(recEditGet.Body.String(), "Clean Journey") {
		t.Fatalf("GET /en/submit?edit=clean-journey-1 failed: %d", recEditGet.Code)
	}
	editForm := url.Values{
		"csrf_token":     {csrfTok},
		"target_work_id": {"1"},
		"media_type":     {"anime"},
		"title_en":       {"Clean Journey Edited"},
		"flag_blasphemy": {"0"},
		"flag_shocking":  {"0"},
	}
	reqEditPost := httptest.NewRequest(http.MethodPost, "/en/submit", strings.NewReader(editForm.Encode()))
	reqEditPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqEditPost.AddCookie(c)
	}
	recEditPost := httptest.NewRecorder()
	router.ServeHTTP(recEditPost, reqEditPost)
	if recEditPost.Code != http.StatusSeeOther {
		t.Fatalf("POST edit submit status = %d, want 303", recEditPost.Code)
	}
	if len(mod.submissions) == 0 || mod.submissions[len(mod.submissions)-1].Payload.TargetWorkID == nil || *mod.submissions[len(mod.submissions)-1].Payload.TargetWorkID != 1 {
		t.Fatalf("expected TargetWorkID = 1 on suggest edit submission")
	}

	// 4. Report guards: missing CSRF -> 403, empty reason -> 400
	reqRepNoCSRF := httptest.NewRequest(http.MethodPost, "/work/clean-journey-1/report", strings.NewReader("reason=test"))
	reqRepNoCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recRepNoCSRF := httptest.NewRecorder()
	router.ServeHTTP(recRepNoCSRF, reqRepNoCSRF)
	if recRepNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("report without CSRF = %d, want 403", recRepNoCSRF.Code)
	}

	reqRepEmpty := httptest.NewRequest(http.MethodPost, "/work/clean-journey-1/report", strings.NewReader(url.Values{"csrf_token": {csrfTok}, "reason": {"   "}}.Encode()))
	reqRepEmpty.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		reqRepEmpty.AddCookie(c)
	}
	recRepEmpty := httptest.NewRecorder()
	router.ServeHTTP(recRepEmpty, reqRepEmpty)
	if recRepEmpty.Code != http.StatusBadRequest {
		t.Fatalf("empty report reason = %d, want 400", recRepEmpty.Code)
	}

	// 5. /api/lookup unsupported type -> 400 & rate limit -> 429
	recBadType := httptest.NewRecorder()
	router.ServeHTTP(recBadType, httptest.NewRequest(http.MethodGet, "/api/lookup?type=podcast&q=test", nil))
	if recBadType.Code != http.StatusBadRequest {
		t.Fatalf("/api/lookup unsupported type = %d, want 400", recBadType.Code)
	}

	limitedLookupRouter := handlers.NewRouter(handlers.Deps{
		I18N:          bundle,
		Metadata:      &fakeMetadata{results: []metadata.LookupResult{{ExternalID: "1"}}},
		AppSecret:     []byte("0123456789abcdef0123456789abcdef"),
		LookupLimiter: auth.NewRateLimiter(1, time.Minute),
	})
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodGet, "/api/lookup?type=anime&q=test", nil)
		r.RemoteAddr = "198.51.100.7:4444"
		w := httptest.NewRecorder()
		limitedLookupRouter.ServeHTTP(w, r)
		if i == 0 && w.Code != http.StatusOK {
			t.Fatalf("1st lookup = %d, want 200", w.Code)
		}
		if i == 1 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("2nd lookup = %d, want 429", w.Code)
		}
	}

	// 6. Localized 404 page & locale switcher protocol-relative path guard
	rec404 := httptest.NewRecorder()
	router.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/en/does-not-exist", nil))
	if rec404.Code != http.StatusNotFound || !strings.Contains(rec404.Body.String(), `lang="en"`) || !strings.Contains(rec404.Body.String(), `dir="ltr"`) {
		t.Fatalf("GET /en/does-not-exist = %d, expected localized 404", rec404.Code)
	}

	recEvilPath := httptest.NewRecorder()
	router.ServeHTTP(recEvilPath, httptest.NewRequest(http.MethodGet, "/en//evil.com", nil))
	if strings.Contains(recEvilPath.Body.String(), `value="//evil.com"`) {
		t.Fatalf("locale switcher emitted protocol-relative URL //evil.com")
	}

	// 7. ListGuideFlags error surfaces as 500 instead of silently ignored
	errRouterCat := &fakeCatalog{
		works: []catalog.Work{
			{ID: 1, Slug: "clean-journey-1", MediaType: "anime", TitleEN: "Clean Journey", Status: "approved"},
		},
		guideErr: errors.New("db unavailable"),
	}
	errRouter := handlers.NewRouter(handlers.Deps{
		I18N:      bundle,
		Catalog:   errRouterCat,
		AppSecret: []byte("0123456789abcdef0123456789abcdef"),
	})
	recGuideErr := httptest.NewRecorder()
	errRouter.ServeHTTP(recGuideErr, httptest.NewRequest(http.MethodGet, "/", nil))
	if recGuideErr.Code != http.StatusInternalServerError {
		t.Fatalf("GET / when ListGuideFlags fails = %d, want 500", recGuideErr.Code)
	}
}
