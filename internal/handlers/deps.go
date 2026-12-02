package handlers

import (
	"context"
	"io"
	"time"

	"parezraw/internal/ai"
	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/media"
	"parezraw/internal/metadata"
	"parezraw/internal/moderation"
	"parezraw/internal/settings"
	"parezraw/internal/signals"
)

// AuthService abstracts user authentication and session lifecycle operations.
type AuthService interface {
	CreateUser(ctx context.Context, username, displayName, email, password, role string) (*auth.User, error)
	Authenticate(ctx context.Context, emailOrUsername, password string) (*auth.User, error)
	CreateSession(ctx context.Context, userID int64, ttl time.Duration) (string, error)
	GetSessionUser(ctx context.Context, rawToken string) (*auth.User, error)
	DeleteSession(ctx context.Context, rawToken string) error
	UpdatePassword(ctx context.Context, userID int64, oldPassword, newPassword string) error
}

// SettingsService abstracts encrypted application settings lookup and updates.
type SettingsService interface {
	Get(ctx context.Context, key string) (string, error)
	GetMaskedList(ctx context.Context) ([]settings.SettingView, error)
	SaveBulk(ctx context.Context, updates map[string]string) error
}

// CatalogService abstracts read/write operations on works and guide_flags.
type CatalogService interface {
	ListBrowse(ctx context.Context, f catalog.BrowseFilter) ([]catalog.Work, error)
	SearchWorks(ctx context.Context, f catalog.SearchFilter) ([]catalog.Work, error)
	ListFeatured(ctx context.Context, limit int) ([]catalog.Work, error)
	GetBySlug(ctx context.Context, slug string) (*catalog.Work, error)
	GetByID(ctx context.Context, id int64) (*catalog.Work, error)
	GetByExternal(ctx context.Context, source, externalID string) (*catalog.Work, error)
	ListGuideFlags(ctx context.Context, includeInactive bool) ([]catalog.GuideFlag, error)
	SetPosterPath(ctx context.Context, workID int64, posterPath string) error
	SetFeatured(ctx context.Context, workID int64, featured bool, order int, kurdolphinURL string) error
	UpsertGuideFlag(ctx context.Context, gf catalog.GuideFlag) error
}

// ModerationService abstracts submissions, moderation review, reports, and helper profiles.
type ModerationService interface {
	CreateSubmission(ctx context.Context, userID *int64, ipHash string, p moderation.SubmissionPayload) (int64, error)
	ListPendingSubmissions(ctx context.Context, limit int) ([]moderation.Submission, error)
	CountPendingSubmissions(ctx context.Context) (int, error)
	GetSubmission(ctx context.Context, id int64) (*moderation.Submission, error)
	ListSubmissionsByUser(ctx context.Context, userID int64, limit int) ([]moderation.Submission, error)
	ApproveSubmission(ctx context.Context, submissionID, adminUserID int64, ov moderation.ApproveOverrides) (workID int64, slug string, posterURL string, err error)
	RejectSubmission(ctx context.Context, submissionID, adminUserID int64, note string) error
	CreateReport(ctx context.Context, workID int64, reporterUserID *int64, ipHash, reason string, suggested map[string]catalog.FlagEntry) (int64, error)
	ListPendingReports(ctx context.Context, limit int) ([]moderation.Report, error)
	CountPendingReports(ctx context.Context) (int, error)
	ResolveReport(ctx context.Context, reportID, adminUserID int64, status string) error
	ListRecentActivity(ctx context.Context, limit int) ([]moderation.Activity, error)
	CountApprovedRecent(ctx context.Context, days int) (int, error)
	CountPendingSubmissionsBefore(ctx context.Context, createdAt time.Time, id int64) (int, error)
	ListLeaderboard(ctx context.Context, limit int) ([]moderation.HelperSummary, error)
	GetHelperProfile(ctx context.Context, username string) (*moderation.HelperSummary, error)
	UpsertReview(ctx context.Context, workID, userID int64, flags map[string]catalog.FlagEntry, note string) (int64, error)
	GetReviewForUser(ctx context.Context, workID, userID int64) (*moderation.Review, error)
	ListApprovedReviews(ctx context.Context, workID int64, limit int) ([]moderation.Review, error)
	ListPendingReviews(ctx context.Context, limit int) ([]moderation.Review, error)
	CountPendingReviews(ctx context.Context) (int, error)
	ApproveReview(ctx context.Context, reviewID, adminUserID int64) (workID int64, slug string, err error)
	RejectReview(ctx context.Context, reviewID, adminUserID int64) error
}

// MetadataService abstracts external metadata lookup and optional draft translation.
type MetadataService interface {
	Search(ctx context.Context, mediaType, query string) ([]metadata.LookupResult, error)
	TranslateDraft(ctx context.Context, text, targetLang string) (string, error)
}

// AIService abstracts the Gemini-backed translation and moderation pre-review.
type AIService interface {
	Configured(ctx context.Context) bool
	ModelName(ctx context.Context) string
	Translate(ctx context.Context, text, target string) (string, error)
	ReviewSubmission(ctx context.Context, in ai.ReviewInput) (*ai.Review, error)
}

// AICache stores AI results so each submission is reviewed once.
type AICache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, payload []byte, expiresAt time.Time) error
}

// SignalsService gathers third-party content signals and Kurdish titles for a work.
type SignalsService interface {
	Fetch(ctx context.Context, w signals.Work, refresh bool) (*signals.Signals, error)
	KurdishTitlesFor(ctx context.Context, w signals.Work) (signals.KurdishTitles, error)
}

// PosterService abstracts SSRF-safe poster fetching and image transcoding.
type PosterService interface {
	SaveFromURL(ctx context.Context, workID int64, rawURL string) (string, error)
	SaveFromUpload(workID int64, r io.Reader) (string, error)
}

// RateLimiter checks per-key request rate limits.
type RateLimiter interface {
	Allow(key string) bool
}

var (
	_ AuthService       = (*auth.Store)(nil)
	_ SettingsService   = (*settings.Store)(nil)
	_ CatalogService    = (*catalog.Repo)(nil)
	_ ModerationService = (*moderation.Repo)(nil)
	_ MetadataService   = (*metadata.Client)(nil)
	_ PosterService     = (*media.PosterStore)(nil)
	_ RateLimiter       = (*auth.RateLimiter)(nil)
	_ AIService         = (*ai.Client)(nil)
	_ AICache           = (*ai.Cache)(nil)
	_ SignalsService    = (*signals.Client)(nil)
)

// Deps holds runtime dependencies injected into HTTP handlers.
type Deps struct {
	Auth       AuthService
	AuthStore  *auth.Store
	Settings   SettingsService
	I18N       *i18n.Bundle
	Catalog    CatalogService
	Moderation ModerationService
	Metadata   MetadataService
	Posters    PosterService
	// AI is optional: nil (or unconfigured) disables translation via Gemini and the admin pre-review.
	AI      AIService
	AICache AICache
	// Signals is optional: nil disables the external-signals panel and Kurdish title lookup.
	Signals       SignalsService
	DataDir       string
	AppSecret     []byte
	CookieSecure  bool
	SubmitLimiter RateLimiter
	LookupLimiter RateLimiter
	// LoginLimiter caps login attempts per client IP; LoginAccountLimiter caps
	// attempts per account name/email so one account cannot be guessed from many IPs.
	LoginLimiter        RateLimiter
	LoginAccountLimiter RateLimiter
	// BasePath is the URL prefix the app is mounted under ("" for root).
	// All generated URLs (links, redirects, API payloads) include it.
	BasePath string
	// AssetVersion is appended to static asset URLs for cache busting
	// (set from the build stamp; "dev" for local runs).
	AssetVersion string
}
