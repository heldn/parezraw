package moderation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"parezraw/internal/catalog"
	"parezraw/internal/search"
)

const (
	defaultListLimit = 50
	maxListLimit     = 200
)

var (
	// ErrDuplicateExternalWork is returned when submitting a new work whose (external_source, external_id) already exists.
	ErrDuplicateExternalWork = errors.New("work already exists for external source and id")
	// ErrNotPending is returned when trying to review a submission or report that is no longer pending.
	ErrNotPending = errors.New("submission or report is not pending")
	// ErrNotFound is returned when a requested submission, report, work, or helper profile does not exist.
	ErrNotFound = errors.New("moderation record not found")
	// ErrInvalidSubmission is returned when a submission payload fails structural or domain validation.
	ErrInvalidSubmission = errors.New("invalid submission")
	// ErrInvalidReport is returned when a wrong-rating report payload or resolution status is invalid.
	ErrInvalidReport = errors.New("invalid report")
)

// SubmissionPayload holds the user- or helper-submitted metadata and safety classifications.
type SubmissionPayload struct {
	TargetWorkID   *int64                       `json:"target_work_id,omitempty"`
	MediaType      string                       `json:"media_type"`
	ExternalSource string                       `json:"external_source"`
	ExternalID     string                       `json:"external_id"`
	TitleCKB       string                       `json:"title_ckb,omitempty"`
	TitleKMR       string                       `json:"title_kmr,omitempty"`
	TitleEN        string                       `json:"title_en,omitempty"`
	TitleAR        string                       `json:"title_ar,omitempty"`
	TitleJA        string                       `json:"title_ja,omitempty"`
	TitleRomaji    string                       `json:"title_romaji,omitempty"`
	Aliases        []string                     `json:"aliases,omitempty"`
	SynopsisCKB    string                       `json:"synopsis_ckb,omitempty"`
	SynopsisEN     string                       `json:"synopsis_en,omitempty"`
	SynopsisAR     string                       `json:"synopsis_ar,omitempty"`
	Genres         []string                     `json:"genres,omitempty"`
	ReleaseYear    int                          `json:"release_year,omitempty"`
	LengthLabel    string                       `json:"length_label,omitempty"`
	PosterURL      string                       `json:"poster_url,omitempty"`
	Flags          map[string]catalog.FlagEntry `json:"flags"`
	Exceptions     map[string]bool              `json:"exceptions"`
}

// Submission represents a queued or reviewed work submission in the moderation queue.
type Submission struct {
	ID              int64
	TargetWorkID    *int64
	SubmitterUserID *int64
	SubmitterName   string
	Payload         SubmissionPayload
	Status          string
	AdminNote       string
	CreatedAt       time.Time
}

// ApproveOverrides carries optional admin edits and visibility/featured settings applied on approval.
type ApproveOverrides struct {
	TitleCKB      string
	TitleKMR      string
	TitleEN       string
	TitleAR       string
	SynopsisCKB   string
	Flags         map[string]catalog.FlagEntry
	Exceptions    map[string]bool
	IsFeatured    bool
	FeaturedOrder int
	KurdolphinURL string
	AdminNote     string
}

// Report represents a user-submitted wrong-rating report against a cataloged work.
type Report struct {
	ID             int64
	WorkID         int64
	WorkSlug       string
	WorkTitle      string
	ReporterUserID *int64
	ReporterName   string
	Reason         string
	SuggestedFlags map[string]catalog.FlagEntry
	Status         string
	CreatedAt      time.Time
}

// HelperSummary represents a contributor's leaderboard standing or public profile with credited works.
type HelperSummary struct {
	UserID        int64
	Username      string
	DisplayName   string
	Bio           string
	ApprovedCount int
	Works         []catalog.Work
}

// Activity is one moderation decision shown in the admin dashboard's recent-activity feed.
type Activity struct {
	ID         int64
	Kind       string // "submission" | "report"
	Action     string // "approved" | "rejected" | "resolved" | "dismissed"
	WorkSlug   string
	WorkTitle  string
	AdminName  string
	ReviewedAt time.Time
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type txer interface {
	querier
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

type dbHandle interface {
	querier
	BeginTx(ctx context.Context) (txer, error)
}

type pgxPoolAdapter struct {
	pool *pgxpool.Pool
}

func (p *pgxPoolAdapter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.pool.Query(ctx, sql, args...)
}

func (p *pgxPoolAdapter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.pool.QueryRow(ctx, sql, args...)
}

func (p *pgxPoolAdapter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.pool.Exec(ctx, sql, args...)
}

func (p *pgxPoolAdapter) BeginTx(ctx context.Context) (txer, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return tx, nil
}

// Repo manages moderation queues, approval transactions, wrong-rating reports, and helper credits.
type Repo struct {
	db dbHandle
}

// NewRepo constructs a moderation Repo backed by pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	if pool == nil {
		return &Repo{}
	}
	return &Repo{db: &pgxPoolAdapter{pool: pool}}
}

func (r *Repo) ensureDB() error {
	if r == nil || r.db == nil {
		return errors.New("moderation repo requires a database pool")
	}
	return nil
}

// CreateSubmission validates p against active guide_flags and inserts a pending submission.
func (r *Repo) CreateSubmission(ctx context.Context, userID *int64, ipHash string, p SubmissionPayload) (int64, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	if userID != nil && *userID <= 0 {
		return 0, fmt.Errorf("%w: submitter user_id must be positive", ErrInvalidSubmission)
	}

	flagKeys, exKeys, err := loadActiveGuideKeys(ctx, r.db)
	if err != nil {
		return 0, err
	}

	normalized, err := normalizeAndValidatePayload(p, flagKeys, exKeys)
	if err != nil {
		return 0, err
	}

	if normalized.TargetWorkID != nil {
		var exists bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM works WHERE id = $1)`, *normalized.TargetWorkID).Scan(&exists); err != nil {
			return 0, fmt.Errorf("checking target work %d: %w", *normalized.TargetWorkID, err)
		}
		if !exists {
			return 0, fmt.Errorf("%w: target work %d", ErrNotFound, *normalized.TargetWorkID)
		}
	} else if normalized.ExternalSource != "manual" {
		var exists bool
		if err := r.db.QueryRow(
			ctx,
			`SELECT EXISTS (SELECT 1 FROM works WHERE external_source = $1 AND external_id = $2)`,
			normalized.ExternalSource,
			normalized.ExternalID,
		).Scan(&exists); err != nil {
			return 0, fmt.Errorf("checking duplicate external work: %w", err)
		}
		if exists {
			return 0, ErrDuplicateExternalWork
		}
	}

	payloadJSON, err := json.Marshal(normalized)
	if err != nil {
		return 0, fmt.Errorf("encoding submission payload: %w", err)
	}

	var id int64
	err = r.db.QueryRow(ctx, `
		INSERT INTO submissions (target_work_id, submitter_user_id, submitter_ip_hash, payload)
		VALUES ($1, $2, $3, $4::jsonb)
		RETURNING id
	`, normalized.TargetWorkID, userID, strings.TrimSpace(ipHash), payloadJSON).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("creating submission: %w", err)
	}
	return id, nil
}

// ListPendingSubmissions returns pending submissions ordered oldest-first for moderation review.
func (r *Repo) ListPendingSubmissions(ctx context.Context, limit int) ([]Submission, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)

	rows, err := r.db.Query(ctx, `
		SELECT s.id, s.target_work_id, s.submitter_user_id,
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       s.payload, s.status, s.admin_note, s.created_at
		FROM submissions s
		LEFT JOIN users u ON u.id = s.submitter_user_id
		WHERE s.status = 'pending'
		ORDER BY s.created_at ASC, s.id ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing pending submissions: %w", err)
	}
	defer rows.Close()

	subs := make([]Submission, 0)
	for rows.Next() {
		sub, err := scanSubmission(rows)
		if err != nil {
			return nil, err
		}
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating pending submissions: %w", err)
	}
	return subs, nil
}

// ListSubmissionsByUser returns a helper's own submissions, newest first.
func (r *Repo) ListSubmissionsByUser(ctx context.Context, userID int64, limit int) ([]Submission, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	rows, err := r.db.Query(ctx, `
		SELECT s.id, s.target_work_id, s.submitter_user_id,
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       s.payload, s.status, s.admin_note, s.created_at
		FROM submissions s
		LEFT JOIN users u ON u.id = s.submitter_user_id
		WHERE s.submitter_user_id = $1
		ORDER BY s.created_at DESC, s.id DESC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing user submissions: %w", err)
	}
	defer rows.Close()
	subs := make([]Submission, 0)
	for rows.Next() {
		sub, err := scanSubmission(rows)
		if err != nil {
			return nil, err
		}
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating user submissions: %w", err)
	}
	return subs, nil
}

// GetSubmission loads a single submission by ID.
func (r *Repo) GetSubmission(ctx context.Context, id int64) (*Submission, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, ErrNotFound
	}

	row := r.db.QueryRow(ctx, `
		SELECT s.id, s.target_work_id, s.submitter_user_id,
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       s.payload, s.status, s.admin_note, s.created_at
		FROM submissions s
		LEFT JOIN users u ON u.id = s.submitter_user_id
		WHERE s.id = $1
	`, id)
	sub, err := scanSubmission(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

// ApproveSubmission transactionally validates merged overrides, computes max_level and search_blob,
// creates or updates the work, credits helper contributions when submitter_user_id != nil,
// marks the submission approved atomically, and returns (workID, slug, posterURL) for out-of-tx poster saving.
func (r *Repo) ApproveSubmission(ctx context.Context, submissionID, adminUserID int64, ov ApproveOverrides) (workID int64, slug string, posterURL string, err error) {
	if err := r.ensureDB(); err != nil {
		return 0, "", "", err
	}
	if submissionID <= 0 || adminUserID <= 0 {
		return 0, "", "", fmt.Errorf("%w: submissionID and adminUserID must be positive", ErrInvalidSubmission)
	}

	tx, err := r.db.BeginTx(ctx)
	if err != nil {
		return 0, "", "", fmt.Errorf("starting approval transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var targetWorkID *int64
	var submitterUserID *int64
	var payloadRaw []byte
	var status string
	err = tx.QueryRow(ctx, `
		SELECT target_work_id, submitter_user_id, payload, status
		FROM submissions
		WHERE id = $1
		FOR UPDATE
	`, submissionID).Scan(&targetWorkID, &submitterUserID, &payloadRaw, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", "", ErrNotFound
	}
	if err != nil {
		return 0, "", "", fmt.Errorf("locking submission %d: %w", submissionID, err)
	}
	if status != "pending" {
		return 0, "", "", ErrNotPending
	}

	var base SubmissionPayload
	if err := json.Unmarshal(payloadRaw, &base); err != nil {
		return 0, "", "", fmt.Errorf("decoding submission %d payload: %w", submissionID, err)
	}
	base.TargetWorkID = targetWorkID

	merged := mergeApproveOverrides(base, ov)

	flagKeys, exKeys, err := loadActiveGuideKeys(ctx, tx)
	if err != nil {
		return 0, "", "", err
	}
	validated, err := normalizeAndValidatePayload(merged, flagKeys, exKeys)
	if err != nil {
		return 0, "", "", err
	}

	maxLevel := catalog.ComputeMaxLevel(validated.Flags)
	if ov.IsFeatured && maxLevel >= 2 {
		return 0, "", "", fmt.Errorf("%w: max_level is %d", catalog.ErrFeaturedLevelTooHigh, maxLevel)
	}

	searchBlob := buildWorkSearchBlob(validated)
	flagsJSON, err := json.Marshal(validated.Flags)
	if err != nil {
		return 0, "", "", fmt.Errorf("encoding flags: %w", err)
	}
	exJSON, err := json.Marshal(validated.Exceptions)
	if err != nil {
		return 0, "", "", fmt.Errorf("encoding exceptions: %w", err)
	}
	kurdolphinURL := strings.TrimSpace(ov.KurdolphinURL)

	if targetWorkID == nil {
		workID, slug, err = insertApprovedWork(ctx, tx, validated, searchBlob, flagsJSON, exJSON, maxLevel, ov.IsFeatured, ov.FeaturedOrder, kurdolphinURL)
	} else {
		workID = *targetWorkID
		slug, err = updateApprovedWork(ctx, tx, workID, validated, searchBlob, flagsJSON, exJSON, maxLevel, ov.IsFeatured, ov.FeaturedOrder, kurdolphinURL)
	}
	if err != nil {
		return 0, "", "", err
	}

	if submitterUserID != nil {
		contribType := "initial"
		if targetWorkID != nil {
			contribType = "edit"
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO work_helpers (work_id, user_id, contribution_type)
			VALUES ($1, $2, $3)
			ON CONFLICT (work_id, user_id, contribution_type) DO NOTHING
		`, workID, *submitterUserID, contribType); err != nil {
			return 0, "", "", fmt.Errorf("crediting work helper: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users
			SET approved_count = approved_count + 1
			WHERE id = $1
		`, *submitterUserID); err != nil {
			return 0, "", "", fmt.Errorf("incrementing user approved_count: %w", err)
		}
	}

	tag, err := tx.Exec(ctx, `
		UPDATE submissions
		SET status = 'approved',
		    admin_note = $2,
		    reviewed_by = $3,
		    reviewed_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, submissionID, strings.TrimSpace(ov.AdminNote), adminUserID)
	if err != nil {
		return 0, "", "", fmt.Errorf("marking submission %d approved: %w", submissionID, err)
	}
	if tag.RowsAffected() == 0 {
		return 0, "", "", ErrNotPending
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, "", "", fmt.Errorf("committing submission %d approval: %w", submissionID, err)
	}
	return workID, slug, validated.PosterURL, nil
}

// RejectSubmission atomically transitions a pending submission to rejected with an admin note.
func (r *Repo) RejectSubmission(ctx context.Context, submissionID, adminUserID int64, note string) error {
	if err := r.ensureDB(); err != nil {
		return err
	}
	if submissionID <= 0 || adminUserID <= 0 {
		return fmt.Errorf("%w: submissionID and adminUserID must be positive", ErrInvalidSubmission)
	}

	tag, err := r.db.Exec(ctx, `
		UPDATE submissions
		SET status = 'rejected',
		    admin_note = $2,
		    reviewed_by = $3,
		    reviewed_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, submissionID, strings.TrimSpace(note), adminUserID)
	if err != nil {
		return fmt.Errorf("rejecting submission %d: %w", submissionID, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	return checkNotPendingOrNotFound(ctx, r.db, `SELECT EXISTS (SELECT 1 FROM submissions WHERE id = $1)`, submissionID)
}

// CountPendingSubmissions returns the number of submissions awaiting review.
func (r *Repo) CountPendingSubmissions(ctx context.Context) (int, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	var n int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM submissions WHERE status = 'pending'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting pending submissions: %w", err)
	}
	return n, nil
}

// CountPendingReports returns the number of wrong-rating reports awaiting review.
func (r *Repo) CountPendingReports(ctx context.Context) (int, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	var n int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM reports WHERE status = 'pending'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting pending reports: %w", err)
	}
	return n, nil
}

// ListRecentActivity returns the most recent moderation decisions (approved or
// rejected submissions, resolved or dismissed reports) ordered newest first.
func (r *Repo) ListRecentActivity(ctx context.Context, limit int) ([]Activity, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)

	rows, err := r.db.Query(ctx, `
		SELECT s.id, 'submission', s.status,
		       COALESCE(w.slug, ''),
		       COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''),
		                NULLIF(s.payload->>'title_en', ''), NULLIF(s.payload->>'title_ckb', ''), '?'),
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       s.reviewed_at
		FROM submissions s
		LEFT JOIN works w ON w.id = s.target_work_id
		LEFT JOIN users u ON u.id = s.reviewed_by
		WHERE s.status IN ('approved', 'rejected') AND s.reviewed_at IS NOT NULL
		UNION ALL
		SELECT r.id, 'report', r.status,
		       COALESCE(w.slug, ''),
		       COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''), '?'),
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       r.reviewed_at
		FROM reports r
		JOIN works w ON w.id = r.work_id
		LEFT JOIN users u ON u.id = r.reviewed_by
		WHERE r.status IN ('resolved', 'dismissed') AND r.reviewed_at IS NOT NULL
		ORDER BY reviewed_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing recent activity: %w", err)
	}
	defer rows.Close()

	out := make([]Activity, 0)
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Kind, &a.Action, &a.WorkSlug, &a.WorkTitle, &a.AdminName, &a.ReviewedAt); err != nil {
			return nil, fmt.Errorf("scanning activity row: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating recent activity: %w", err)
	}
	return out, nil
}

// CountApprovedRecent counts submissions approved within the last days window.
func (r *Repo) CountApprovedRecent(ctx context.Context, days int) (int, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	if days <= 0 {
		days = 7
	}
	var n int
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM submissions
		WHERE status = 'approved' AND reviewed_at > NOW() - ($1 * INTERVAL '1 day')
	`, days).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting recent approvals: %w", err)
	}
	return n, nil
}

// CountPendingSubmissionsBefore counts pending submissions that were created
// strictly before (createdAt, id) in queue order — used for "n of m remaining".
func (r *Repo) CountPendingSubmissionsBefore(ctx context.Context, createdAt time.Time, id int64) (int, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	var n int
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM submissions
		WHERE status = 'pending' AND (created_at, id) < ($1, $2)
	`, createdAt, id).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting pending submissions before %v/%d: %w", createdAt, id, err)
	}
	return n, nil
}

// CreateReport validates reason and suggested flags and creates a pending wrong-rating report.
func (r *Repo) CreateReport(ctx context.Context, workID int64, reporterUserID *int64, ipHash, reason string, suggested map[string]catalog.FlagEntry) (int64, error) {
	reason = strings.TrimSpace(reason)
	if workID <= 0 {
		return 0, fmt.Errorf("%w: workID must be positive", ErrInvalidReport)
	}
	if reason == "" {
		return 0, fmt.Errorf("%w: reason cannot be empty", ErrInvalidReport)
	}
	if reporterUserID != nil && *reporterUserID <= 0 {
		return 0, fmt.Errorf("%w: reporter user_id must be positive", ErrInvalidReport)
	}
	if err := r.ensureDB(); err != nil {
		return 0, err
	}

	var suggestedArg any
	if len(suggested) > 0 {
		flagKeys, _, err := loadActiveGuideKeys(ctx, r.db)
		if err != nil {
			return 0, err
		}
		if err := catalog.ValidateFlags(suggested, flagKeys); err != nil {
			return 0, err
		}
		suggestedJSON, err := json.Marshal(suggested)
		if err != nil {
			return 0, fmt.Errorf("encoding suggested flags: %w", err)
		}
		suggestedArg = suggestedJSON
	}

	var workExists bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM works WHERE id = $1 AND status = 'approved')`, workID).Scan(&workExists); err != nil {
		return 0, fmt.Errorf("checking work %d before report: %w", workID, err)
	}
	if !workExists {
		return 0, ErrNotFound
	}

	var id int64
	if err := r.db.QueryRow(ctx, `
		INSERT INTO reports (work_id, reporter_user_id, reporter_ip_hash, reason, suggested_flags)
		VALUES ($1, $2, $3, $4, $5::jsonb)
		RETURNING id
	`, workID, reporterUserID, strings.TrimSpace(ipHash), reason, suggestedArg).Scan(&id); err != nil {
		return 0, fmt.Errorf("creating report for work %d: %w", workID, err)
	}
	return id, nil
}

// ListPendingReports returns pending wrong-rating reports ordered oldest-first.
func (r *Repo) ListPendingReports(ctx context.Context, limit int) ([]Report, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)

	rows, err := r.db.Query(ctx, `
		SELECT r.id, r.work_id, w.slug,
		       COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''), NULLIF(w.title_kmr, ''), NULLIF(w.title_ar, ''), NULLIF(w.title_romaji, ''), NULLIF(w.title_ja, ''), w.slug),
		       r.reporter_user_id,
		       COALESCE(NULLIF(u.display_name, ''), u.username, ''),
		       r.reason, r.suggested_flags, r.status, r.created_at
		FROM reports r
		JOIN works w ON w.id = r.work_id
		LEFT JOIN users u ON u.id = r.reporter_user_id
		WHERE r.status = 'pending'
		ORDER BY r.created_at ASC, r.id ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing pending reports: %w", err)
	}
	defer rows.Close()

	reports := make([]Report, 0)
	for rows.Next() {
		var rep Report
		var suggestedRaw []byte
		if err := rows.Scan(
			&rep.ID, &rep.WorkID, &rep.WorkSlug, &rep.WorkTitle,
			&rep.ReporterUserID, &rep.ReporterName, &rep.Reason,
			&suggestedRaw, &rep.Status, &rep.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning report: %w", err)
		}
		if err := unmarshalJSONMap(suggestedRaw, &rep.SuggestedFlags); err != nil {
			return nil, fmt.Errorf("decoding suggested_flags for report %d: %w", rep.ID, err)
		}
		reports = append(reports, rep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating pending reports: %w", err)
	}
	return reports, nil
}

// ResolveReport atomically marks a pending report as "resolved" or "dismissed".
func (r *Repo) ResolveReport(ctx context.Context, reportID, adminUserID int64, status string) error {
	normStatus := strings.ToLower(strings.TrimSpace(status))
	if normStatus != "resolved" && normStatus != "dismissed" {
		return fmt.Errorf("%w: status must be 'resolved' or 'dismissed', got %q", ErrInvalidReport, status)
	}
	if reportID <= 0 || adminUserID <= 0 {
		return fmt.Errorf("%w: reportID and adminUserID must be positive", ErrInvalidReport)
	}
	if err := r.ensureDB(); err != nil {
		return err
	}

	tag, err := r.db.Exec(ctx, `
		UPDATE reports
		SET status = $2,
		    reviewed_by = $3,
		    reviewed_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, reportID, normStatus, adminUserID)
	if err != nil {
		return fmt.Errorf("resolving report %d: %w", reportID, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	return checkNotPendingOrNotFound(ctx, r.db, `SELECT EXISTS (SELECT 1 FROM reports WHERE id = $1)`, reportID)
}

// LeaderboardStats holds aggregate community contribution counts.
type LeaderboardStats struct {
	TotalHelpers       int
	TotalContributions int
}

// ListLeaderboard returns contributors with approved_count > 0 ordered highest first.
func (r *Repo) ListLeaderboard(ctx context.Context, limit int) ([]HelperSummary, error) {
	return r.ListLeaderboardPage(ctx, "", limit, 0)
}

// GetLeaderboardStats returns the total active helper count and total approved contributions.
func (r *Repo) GetLeaderboardStats(ctx context.Context) (LeaderboardStats, error) {
	if err := r.ensureDB(); err != nil {
		return LeaderboardStats{}, err
	}
	var st LeaderboardStats
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(approved_count), 0)
		FROM users
		WHERE approved_count > 0
	`).Scan(&st.TotalHelpers, &st.TotalContributions); err != nil {
		return LeaderboardStats{}, fmt.Errorf("counting leaderboard stats: %w", err)
	}
	return st, nil
}

// ListLeaderboardPage returns a paginated slice of contributors, optionally filtered by name/username.
func (r *Repo) ListLeaderboardPage(ctx context.Context, query string, limit, offset int) ([]HelperSummary, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	if offset < 0 {
		offset = 0
	}

	conds := []string{"approved_count > 0"}
	var args []any
	if q := strings.TrimSpace(query); q != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		args = append(args, "%"+esc+"%")
		conds = append(conds, fmt.Sprintf("(username ILIKE $%d ESCAPE '\\' OR display_name ILIKE $%d ESCAPE '\\')", len(args), len(args)))
	}
	args = append(args, limit, offset)
	sql := fmt.Sprintf(`
		SELECT id, username, display_name, bio, approved_count
		FROM users
		WHERE %s
		ORDER BY approved_count DESC, id ASC
		LIMIT $%d OFFSET $%d
	`, strings.Join(conds, " AND "), len(args)-1, len(args))

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("listing leaderboard: %w", err)
	}
	defer rows.Close()

	helpers := make([]HelperSummary, 0)
	for rows.Next() {
		var hs HelperSummary
		if err := rows.Scan(&hs.UserID, &hs.Username, &hs.DisplayName, &hs.Bio, &hs.ApprovedCount); err != nil {
			return nil, fmt.Errorf("scanning leaderboard helper: %w", err)
		}
		helpers = append(helpers, hs)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating leaderboard: %w", err)
	}
	return helpers, nil
}

// GetHelperProfile returns a contributor's public profile and deduplicated list of credited approved works.
func (r *Repo) GetHelperProfile(ctx context.Context, username string) (*HelperSummary, error) {
	return r.GetHelperProfilePage(ctx, username, "", defaultListLimit, 0)
}

// GetHelperProfilePage returns a contributor's public profile and a paginated, optionally media-type-filtered
// slice of their credited safe works (max_level <= 1).
func (r *Repo) GetHelperProfilePage(ctx context.Context, username, mediaType string, limit, offset int) (*HelperSummary, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	norm := strings.ToLower(strings.TrimSpace(username))
	if norm == "" {
		return nil, ErrNotFound
	}
	limit = clampLimit(limit)
	if offset < 0 {
		offset = 0
	}

	var hs HelperSummary
	err := r.db.QueryRow(ctx, `
		SELECT id, username, display_name, bio, approved_count
		FROM users
		WHERE LOWER(username) = $1
		LIMIT 1
	`, norm).Scan(&hs.UserID, &hs.Username, &hs.DisplayName, &hs.Bio, &hs.ApprovedCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading helper profile %q: %w", norm, err)
	}

	conds := []string{"w.status = 'approved'", "w.max_level <= 1"}
	args := []any{hs.UserID}
	if mt := strings.ToLower(strings.TrimSpace(mediaType)); mt != "" {
		args = append(args, mt)
		conds = append(conds, fmt.Sprintf("w.media_type = $%d", len(args)))
	}
	args = append(args, limit, offset)
	sql := fmt.Sprintf(`
		SELECT
			w.id, w.slug, w.media_type, w.external_source, w.external_id,
			w.title_ckb, w.title_kmr, w.title_en, w.title_ar, w.title_ja, w.title_romaji,
			COALESCE(w.aliases, '{}'), w.synopsis_ckb, w.synopsis_en, w.synopsis_ar,
			COALESCE(w.genres, '{}'), COALESCE(w.release_year, 0), w.length_label, w.poster_path,
			w.flags, w.exceptions, w.max_level, w.is_featured, w.featured_order,
			w.kurdolphin_url, w.guide_version, w.status, w.created_at, w.updated_at
		FROM works w
		JOIN (
			SELECT work_id, MAX(created_at) AS last_contributed_at
			FROM work_helpers
			WHERE user_id = $1
			GROUP BY work_id
		) hc ON hc.work_id = w.id
		WHERE %s
		ORDER BY hc.last_contributed_at DESC, w.id DESC
		LIMIT $%d OFFSET $%d
	`, strings.Join(conds, " AND "), len(args)-1, len(args))

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("loading works for helper %q: %w", norm, err)
	}
	defer rows.Close()

	works := make([]catalog.Work, 0)
	for rows.Next() {
		w, err := scanHelperWork(rows)
		if err != nil {
			return nil, err
		}
		works = append(works, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating helper works: %w", err)
	}
	hs.Works = works
	return &hs, nil
}

func insertApprovedWork(
	ctx context.Context,
	tx txer,
	p SubmissionPayload,
	searchBlob string,
	flagsJSON, exJSON []byte,
	maxLevel int16,
	isFeatured bool,
	featuredOrder int,
	kurdolphinURL string,
) (int64, string, error) {
	tempSlug, err := randomTempSlug()
	if err != nil {
		return 0, "", err
	}

	var workID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO works (
			slug, media_type, external_source, external_id,
			title_ckb, title_kmr, title_en, title_ar, title_ja, title_romaji,
			aliases, search_blob, synopsis_ckb, synopsis_en, synopsis_ar,
			genres, release_year, length_label, poster_path,
			flags, exceptions, max_level, is_featured, featured_order,
			kurdolphin_url, guide_version, status
		)
		VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15,
			$16, $17, $18, '',
			$19::jsonb, $20::jsonb, $21, $22, $23,
			$24, 1, 'approved'
		)
		RETURNING id
	`,
		tempSlug, p.MediaType, p.ExternalSource, p.ExternalID,
		p.TitleCKB, p.TitleKMR, p.TitleEN, p.TitleAR, p.TitleJA, p.TitleRomaji,
		p.Aliases, searchBlob, p.SynopsisCKB, p.SynopsisEN, p.SynopsisAR,
		p.Genres, nullableYear(p.ReleaseYear), p.LengthLabel,
		flagsJSON, exJSON, maxLevel, isFeatured, featuredOrder,
		kurdolphinURL,
	).Scan(&workID)
	if err != nil {
		if isExternalUniqueViolation(err) {
			return 0, "", ErrDuplicateExternalWork
		}
		return 0, "", fmt.Errorf("inserting approved work: %w", err)
	}

	slug := catalog.GenerateSlug(pickSlugTitle(p), workID)
	if _, err := tx.Exec(ctx, `UPDATE works SET slug = $2 WHERE id = $1`, workID, slug); err != nil {
		return 0, "", fmt.Errorf("updating slug for work %d: %w", workID, err)
	}
	return workID, slug, nil
}

func updateApprovedWork(
	ctx context.Context,
	tx txer,
	workID int64,
	p SubmissionPayload,
	searchBlob string,
	flagsJSON, exJSON []byte,
	maxLevel int16,
	isFeatured bool,
	featuredOrder int,
	kurdolphinURL string,
) (string, error) {
	var slug string
	err := tx.QueryRow(ctx, `
		UPDATE works
		SET media_type = $2,
		    external_source = CASE WHEN $3::text <> 'manual' THEN $3 ELSE external_source END,
		    external_id = CASE WHEN $3::text <> 'manual' THEN $4 ELSE external_id END,
		    title_ckb = $5,
		    title_kmr = $6,
		    title_en = $7,
		    title_ar = $8,
		    title_ja = $9,
		    title_romaji = $10,
		    aliases = $11,
		    search_blob = $12,
		    synopsis_ckb = $13,
		    synopsis_en = $14,
		    synopsis_ar = $15,
		    genres = $16,
		    release_year = $17,
		    length_label = $18,
		    flags = $19::jsonb,
		    exceptions = $20::jsonb,
		    max_level = $21,
		    is_featured = $22,
		    featured_order = $23,
		    kurdolphin_url = $24,
		    guide_version = guide_version + 1,
		    status = 'approved',
		    updated_at = NOW()
		WHERE id = $1
		RETURNING slug
	`,
		workID, p.MediaType, p.ExternalSource, p.ExternalID,
		p.TitleCKB, p.TitleKMR, p.TitleEN, p.TitleAR, p.TitleJA, p.TitleRomaji,
		p.Aliases, searchBlob, p.SynopsisCKB, p.SynopsisEN, p.SynopsisAR,
		p.Genres, nullableYear(p.ReleaseYear), p.LengthLabel,
		flagsJSON, exJSON, maxLevel, isFeatured, featuredOrder,
		kurdolphinURL,
	).Scan(&slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		if isExternalUniqueViolation(err) {
			return "", ErrDuplicateExternalWork
		}
		return "", fmt.Errorf("updating approved work %d: %w", workID, err)
	}
	return slug, nil
}

func loadActiveGuideKeys(ctx context.Context, q querier) (flagKeys map[string]bool, exKeys map[string]bool, err error) {
	rows, err := q.Query(ctx, `SELECT key, category FROM guide_flags WHERE active = TRUE`)
	if err != nil {
		return nil, nil, fmt.Errorf("loading active guide flags: %w", err)
	}
	defer rows.Close()

	flagKeys = make(map[string]bool)
	exKeys = make(map[string]bool)
	for rows.Next() {
		var key, category string
		if err := rows.Scan(&key, &category); err != nil {
			return nil, nil, fmt.Errorf("scanning guide flag: %w", err)
		}
		if category == "exception" {
			exKeys[key] = true
		} else {
			flagKeys[key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating guide flags: %w", err)
	}
	return flagKeys, exKeys, nil
}

func normalizeAndValidatePayload(p SubmissionPayload, validFlagKeys, validExKeys map[string]bool) (SubmissionPayload, error) {
	if p.TargetWorkID != nil && *p.TargetWorkID <= 0 {
		return SubmissionPayload{}, fmt.Errorf("%w: target_work_id must be positive", ErrInvalidSubmission)
	}
	if p.ReleaseYear < 0 {
		return SubmissionPayload{}, fmt.Errorf("%w: release_year cannot be negative", ErrInvalidSubmission)
	}

	out := SubmissionPayload{
		TargetWorkID:   p.TargetWorkID,
		MediaType:      strings.ToLower(strings.TrimSpace(p.MediaType)),
		ExternalSource: strings.ToLower(strings.TrimSpace(p.ExternalSource)),
		ExternalID:     strings.TrimSpace(p.ExternalID),
		TitleCKB:       strings.TrimSpace(p.TitleCKB),
		TitleKMR:       strings.TrimSpace(p.TitleKMR),
		TitleEN:        strings.TrimSpace(p.TitleEN),
		TitleAR:        strings.TrimSpace(p.TitleAR),
		TitleJA:        strings.TrimSpace(p.TitleJA),
		TitleRomaji:    strings.TrimSpace(p.TitleRomaji),
		Aliases:        cleanStringSlice(p.Aliases),
		SynopsisCKB:    strings.TrimSpace(p.SynopsisCKB),
		SynopsisEN:     strings.TrimSpace(p.SynopsisEN),
		SynopsisAR:     strings.TrimSpace(p.SynopsisAR),
		Genres:         cleanStringSlice(p.Genres),
		ReleaseYear:    p.ReleaseYear,
		LengthLabel:    strings.TrimSpace(p.LengthLabel),
		PosterURL:      strings.TrimSpace(p.PosterURL),
		Flags:          cloneFlags(p.Flags),
		Exceptions:     cloneExceptions(p.Exceptions),
	}

	if !isValidMediaType(out.MediaType) {
		return SubmissionPayload{}, fmt.Errorf("%w: invalid media_type %q", ErrInvalidSubmission, p.MediaType)
	}
	if out.ExternalSource == "" {
		out.ExternalSource = "manual"
	}
	if !isValidExternalSource(out.ExternalSource) {
		return SubmissionPayload{}, fmt.Errorf("%w: invalid external_source %q", ErrInvalidSubmission, p.ExternalSource)
	}
	if out.ExternalSource != "manual" && out.ExternalID == "" {
		return SubmissionPayload{}, fmt.Errorf("%w: external_id is required when external_source is %q", ErrInvalidSubmission, out.ExternalSource)
	}

	if out.TitleCKB == "" && out.TitleKMR == "" && out.TitleEN == "" && out.TitleAR == "" && out.TitleJA == "" && out.TitleRomaji == "" {
		return SubmissionPayload{}, fmt.Errorf("%w: at least one title is required", ErrInvalidSubmission)
	}

	if err := catalog.ValidateFlags(out.Flags, validFlagKeys); err != nil {
		return SubmissionPayload{}, err
	}
	if err := catalog.ValidateExceptions(out.Exceptions, validExKeys); err != nil {
		return SubmissionPayload{}, err
	}
	return out, nil
}

func mergeApproveOverrides(base SubmissionPayload, ov ApproveOverrides) SubmissionPayload {
	merged := base
	merged.Aliases = cleanStringSlice(base.Aliases)
	merged.Genres = cleanStringSlice(base.Genres)
	merged.Flags = cloneFlags(base.Flags)
	merged.Exceptions = cloneExceptions(base.Exceptions)

	if v := strings.TrimSpace(ov.TitleCKB); v != "" {
		merged.TitleCKB = v
	}
	if v := strings.TrimSpace(ov.TitleKMR); v != "" {
		merged.TitleKMR = v
	}
	if v := strings.TrimSpace(ov.TitleEN); v != "" {
		merged.TitleEN = v
	}
	if v := strings.TrimSpace(ov.TitleAR); v != "" {
		merged.TitleAR = v
	}
	if v := strings.TrimSpace(ov.SynopsisCKB); v != "" {
		merged.SynopsisCKB = v
	}
	if ov.Flags != nil {
		merged.Flags = cloneFlags(ov.Flags)
	}
	if ov.Exceptions != nil {
		merged.Exceptions = cloneExceptions(ov.Exceptions)
	}
	return merged
}

func buildWorkSearchBlob(p SubmissionPayload) string {
	inputs := make([]string, 0, 6+len(p.Aliases))
	inputs = append(inputs, p.TitleCKB, p.TitleKMR, p.TitleEN, p.TitleAR, p.TitleJA, p.TitleRomaji)
	inputs = append(inputs, p.Aliases...)
	return search.BuildBlob(inputs...)
}

func pickSlugTitle(p SubmissionPayload) string {
	candidates := []string{p.TitleEN, p.TitleRomaji, p.TitleKMR, p.TitleCKB, p.TitleAR, p.TitleJA}
	for _, t := range candidates {
		if t != "" && catalog.GenerateSlug(t, 0) != "work" {
			return t
		}
	}
	for _, t := range candidates {
		if t != "" {
			return t
		}
	}
	return ""
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSubmission(s rowScanner) (Submission, error) {
	var sub Submission
	var payloadRaw []byte
	err := s.Scan(
		&sub.ID, &sub.TargetWorkID, &sub.SubmitterUserID, &sub.SubmitterName,
		&payloadRaw, &sub.Status, &sub.AdminNote, &sub.CreatedAt,
	)
	if err != nil {
		return Submission{}, err
	}
	if len(payloadRaw) > 0 {
		if err := json.Unmarshal(payloadRaw, &sub.Payload); err != nil {
			return Submission{}, fmt.Errorf("decoding submission %d payload: %w", sub.ID, err)
		}
	}
	sub.Payload.TargetWorkID = sub.TargetWorkID
	if sub.Payload.Flags == nil {
		sub.Payload.Flags = make(map[string]catalog.FlagEntry)
	}
	if sub.Payload.Exceptions == nil {
		sub.Payload.Exceptions = make(map[string]bool)
	}
	return sub, nil
}

func scanHelperWork(s rowScanner) (catalog.Work, error) {
	var w catalog.Work
	var flagsRaw, exRaw []byte
	err := s.Scan(
		&w.ID, &w.Slug, &w.MediaType, &w.ExternalSource, &w.ExternalID,
		&w.TitleCKB, &w.TitleKMR, &w.TitleEN, &w.TitleAR, &w.TitleJA, &w.TitleRomaji,
		&w.Aliases, &w.SynopsisCKB, &w.SynopsisEN, &w.SynopsisAR,
		&w.Genres, &w.ReleaseYear, &w.LengthLabel, &w.PosterPath,
		&flagsRaw, &exRaw, &w.MaxLevel, &w.IsFeatured, &w.FeaturedOrder,
		&w.KurdolphinURL, &w.GuideVersion, &w.Status, &w.CreatedAt, &w.UpdatedAt,
	)
	if err != nil {
		return catalog.Work{}, err
	}
	if err := unmarshalJSONMap(flagsRaw, &w.Flags); err != nil {
		return catalog.Work{}, fmt.Errorf("decoding flags for work %d: %w", w.ID, err)
	}
	if err := unmarshalJSONMap(exRaw, &w.Exceptions); err != nil {
		return catalog.Work{}, fmt.Errorf("decoding exceptions for work %d: %w", w.ID, err)
	}
	return w, nil
}

func checkNotPendingOrNotFound(ctx context.Context, q querier, existsSQL string, id int64) error {
	var exists bool
	if err := q.QueryRow(ctx, existsSQL, id).Scan(&exists); err != nil {
		return fmt.Errorf("checking existence for id %d: %w", id, err)
	}
	if !exists {
		return ErrNotFound
	}
	return ErrNotPending
}

func isValidMediaType(mt string) bool {
	switch mt {
	case "anime", "manga", "movie", "series", "game", "book":
		return true
	default:
		return false
	}
}

func isValidExternalSource(src string) bool {
	switch src {
	case "anilist", "tmdb", "rawg", "openlibrary", "manual":
		return true
	default:
		return false
	}
}

func isExternalUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return pgErr.ConstraintName == "idx_works_external_unique" || strings.Contains(pgErr.ConstraintName, "external")
}

func cleanStringSlice(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func cloneFlags(src map[string]catalog.FlagEntry) map[string]catalog.FlagEntry {
	out := make(map[string]catalog.FlagEntry, len(src))
	for k, v := range src {
		out[k] = catalog.FlagEntry{
			Level: v.Level,
			Note:  strings.TrimSpace(v.Note),
		}
	}
	return out
}

func cloneExceptions(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func nullableYear(year int) *int {
	if year <= 0 {
		return nil
	}
	y := year
	return &y
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

func randomTempSlug() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating temporary slug: %w", err)
	}
	return "__tmp_" + hex.EncodeToString(buf), nil
}

func unmarshalJSONMap[V any](raw []byte, dst *map[string]V) error {
	if len(raw) == 0 {
		*dst = make(map[string]V)
		return nil
	}
	var m map[string]V
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if m == nil {
		m = make(map[string]V)
	}
	*dst = m
	return nil
}
