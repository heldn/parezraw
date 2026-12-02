package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"parezraw/internal/catalog"
)

// ErrInvalidReview is returned when a review has no flags, unknown flag keys,
// or notes that exceed the guide limits.
var ErrInvalidReview = errors.New("invalid review")

const maxReviewNoteRunes = 1000

// Review is a community rating for a cataloged work. Approved reviews are
// weighted by reviewer role and trust before being averaged into works.flags.
type Review struct {
	ID              int64
	WorkID          int64
	WorkSlug        string
	WorkTitle       string
	UserID          int64
	Username        string
	DisplayName     string
	Role            string
	ApprovedReviews int
	Flags           map[string]catalog.FlagEntry
	Note            string
	Status          string
	CreatedAt       time.Time
	ReviewedAt      *time.Time
}

type reviewVote struct {
	flags      map[string]catalog.FlagEntry
	weight     float64
	reviewedAt time.Time
}

// reviewRoleWeight is the base influence of a reviewer's role.
func reviewRoleWeight(role string) float64 {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin":
		return 4
	case "moderator":
		return 2
	default:
		return 1
	}
}

// reviewTrustFactor grows with previously approved reviews (trusted
// contributors outweigh brand-new accounts) and caps at 2x so an admin always
// stays above a moderator and a moderator above a helper.
func reviewTrustFactor(approvedReviews int) float64 {
	if approvedReviews <= 0 {
		return 1
	}
	f := 1 + 0.5*math.Log2(float64(1+approvedReviews))
	if f > 2 {
		return 2
	}
	return f
}

func reviewWeight(role string, approvedReviews int) float64 {
	return reviewRoleWeight(role) * reviewTrustFactor(approvedReviews)
}

// weightedConsensus averages approved votes per flag key. Keys with no votes
// keep their current values; keys averaging to level 0 are dropped. The note
// comes from the highest-weight reviewer who wrote one.
func weightedConsensus(current map[string]catalog.FlagEntry, votes []reviewVote) map[string]catalog.FlagEntry {
	out := make(map[string]catalog.FlagEntry, len(current))
	for k, v := range current {
		out[k] = v
	}

	type tally struct {
		sumWeight float64
		sumLevel  float64
		note      string
		noteW     float64
		noteAt    time.Time
	}
	tallies := make(map[string]*tally)
	for _, vote := range votes {
		for k, entry := range vote.flags {
			t := tallies[k]
			if t == nil {
				t = &tally{}
				tallies[k] = t
			}
			t.sumWeight += vote.weight
			t.sumLevel += float64(entry.Level) * vote.weight
			note := strings.TrimSpace(entry.Note)
			if note != "" && (vote.weight > t.noteW || (vote.weight == t.noteW && vote.reviewedAt.After(t.noteAt))) {
				t.note = note
				t.noteW = vote.weight
				t.noteAt = vote.reviewedAt
			}
		}
	}

	for k, t := range tallies {
		if t.sumWeight <= 0 {
			continue
		}
		level := int(math.Round(t.sumLevel / t.sumWeight))
		if level < 0 {
			level = 0
		}
		if level > 3 {
			level = 3
		}
		if level == 0 && t.note == "" {
			delete(out, k)
			continue
		}
		out[k] = catalog.FlagEntry{Level: level, Note: t.note}
	}
	return out
}

// UpsertReview stores a review as pending, replacing the same user's previous
// review of the work (edits re-enter moderation but keep earned trust).
func (r *Repo) UpsertReview(ctx context.Context, workID, userID int64, flags map[string]catalog.FlagEntry, note string) (int64, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	if workID <= 0 || userID <= 0 {
		return 0, fmt.Errorf("%w: workID and userID must be positive", ErrInvalidReview)
	}
	if len(flags) == 0 {
		return 0, fmt.Errorf("%w: at least one flag is required", ErrInvalidReview)
	}

	flagKeys, _, err := loadActiveGuideKeys(ctx, r.db)
	if err != nil {
		return 0, err
	}
	if err := catalog.ValidateFlags(flags, flagKeys); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalidReview, err)
	}

	note = strings.TrimSpace(note)
	if len([]rune(note)) > maxReviewNoteRunes {
		return 0, fmt.Errorf("%w: note is too long", ErrInvalidReview)
	}

	flagsJSON, err := json.Marshal(flags)
	if err != nil {
		return 0, fmt.Errorf("encoding review flags: %w", err)
	}

	var id int64
	err = r.db.QueryRow(ctx, `
		INSERT INTO work_reviews (work_id, user_id, flags, note, status)
		VALUES ($1, $2, $3::jsonb, $4, 'pending')
		ON CONFLICT (work_id, user_id) DO UPDATE
		SET flags = EXCLUDED.flags,
		    note = EXCLUDED.note,
		    status = 'pending',
		    reviewed_by = NULL,
		    reviewed_at = NULL,
		    updated_at = NOW()
		RETURNING id
	`, workID, userID, flagsJSON, note).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("saving review: %w", err)
	}
	return id, nil
}

// GetReviewForUser returns a user's review of a work in any status.
func (r *Repo) GetReviewForUser(ctx context.Context, workID, userID int64) (*Review, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	row := r.db.QueryRow(ctx, `
		SELECT r.id, r.work_id, COALESCE(w.slug, ''), COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''), NULLIF(w.title_ar, ''), NULLIF(w.title_kmr, ''), ''),
		       r.user_id, u.username, COALESCE(u.display_name, ''), u.role, u.approved_reviews,
		       r.flags, r.note, r.status, r.created_at, r.reviewed_at
		FROM work_reviews r
		JOIN works w ON w.id = r.work_id
		JOIN users u ON u.id = r.user_id
		WHERE r.work_id = $1 AND r.user_id = $2
	`, workID, userID)
	rev, err := scanReview(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading review: %w", err)
	}
	return rev, nil
}

// ListApprovedReviews returns approved reviews for a work, newest first.
func (r *Repo) ListApprovedReviews(ctx context.Context, workID int64, limit int) ([]Review, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	rows, err := r.db.Query(ctx, `
		SELECT r.id, r.work_id, COALESCE(w.slug, ''), COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''), NULLIF(w.title_ar, ''), NULLIF(w.title_kmr, ''), ''),
		       r.user_id, u.username, COALESCE(u.display_name, ''), u.role, u.approved_reviews,
		       r.flags, r.note, r.status, r.created_at, r.reviewed_at
		FROM work_reviews r
		JOIN works w ON w.id = r.work_id
		JOIN users u ON u.id = r.user_id
		WHERE r.work_id = $1 AND r.status = 'approved'
		ORDER BY r.reviewed_at DESC NULLS LAST, r.created_at DESC
		LIMIT $2
	`, workID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing approved reviews: %w", err)
	}
	defer rows.Close()
	var out []Review
	for rows.Next() {
		rev, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating approved reviews: %w", err)
	}
	return out, nil
}

// ListPendingReviews returns reviews awaiting moderation, oldest first.
func (r *Repo) ListPendingReviews(ctx context.Context, limit int) ([]Review, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	rows, err := r.db.Query(ctx, `
		SELECT r.id, r.work_id, COALESCE(w.slug, ''), COALESCE(NULLIF(w.title_ckb, ''), NULLIF(w.title_en, ''), NULLIF(w.title_ar, ''), NULLIF(w.title_kmr, ''), ''),
		       r.user_id, u.username, COALESCE(u.display_name, ''), u.role, u.approved_reviews,
		       r.flags, r.note, r.status, r.created_at, r.reviewed_at
		FROM work_reviews r
		JOIN works w ON w.id = r.work_id
		JOIN users u ON u.id = r.user_id
		WHERE r.status = 'pending'
		ORDER BY r.created_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing pending reviews: %w", err)
	}
	defer rows.Close()
	var out []Review
	for rows.Next() {
		rev, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating pending reviews: %w", err)
	}
	return out, nil
}

// CountPendingReviews returns the number of reviews awaiting moderation.
func (r *Repo) CountPendingReviews(ctx context.Context) (int, error) {
	if err := r.ensureDB(); err != nil {
		return 0, err
	}
	var n int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM work_reviews WHERE status = 'pending'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting pending reviews: %w", err)
	}
	return n, nil
}

// ApproveReview applies the review to the work's weighted consensus in one
// transaction: the reviewer earns trust, and works.flags/max_level/guide_version
// reflect the average of all approved reviews.
func (r *Repo) ApproveReview(ctx context.Context, reviewID, adminUserID int64) (workID int64, slug string, err error) {
	if err := r.ensureDB(); err != nil {
		return 0, "", err
	}
	if reviewID <= 0 || adminUserID <= 0 {
		return 0, "", fmt.Errorf("%w: reviewID and adminUserID must be positive", ErrInvalidReview)
	}

	tx, err := r.db.BeginTx(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("starting review approval transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userID int64
	var status string
	var everApproved bool
	err = tx.QueryRow(ctx, `
		SELECT work_id, user_id, status, ever_approved
		FROM work_reviews
		WHERE id = $1
		FOR UPDATE
	`, reviewID).Scan(&workID, &userID, &status, &everApproved)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("locking review %d: %w", reviewID, err)
	}
	if status != "pending" {
		return 0, "", ErrNotPending
	}

	tag, err := tx.Exec(ctx, `
		UPDATE work_reviews
		SET status = 'approved',
		    reviewed_by = $2,
		    reviewed_at = NOW(),
		    ever_approved = TRUE,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, reviewID, adminUserID)
	if err != nil {
		return 0, "", fmt.Errorf("approving review %d: %w", reviewID, err)
	}
	if tag.RowsAffected() == 0 {
		return 0, "", ErrNotPending
	}

	if !everApproved {
		if _, err := tx.Exec(ctx, `UPDATE users SET approved_reviews = approved_reviews + 1 WHERE id = $1`, userID); err != nil {
			return 0, "", fmt.Errorf("incrementing user approved_reviews: %w", err)
		}
	}

	votes, err := loadApprovedVotes(ctx, tx, workID)
	if err != nil {
		return 0, "", err
	}

	var currentRaw []byte
	var isFeatured bool
	var featuredOrder int
	err = tx.QueryRow(ctx, `
		SELECT flags, is_featured, featured_order
		FROM works
		WHERE id = $1
		FOR UPDATE
	`, workID).Scan(&currentRaw, &isFeatured, &featuredOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("locking work %d: %w", workID, err)
	}

	var currentFlags map[string]catalog.FlagEntry
	if err := json.Unmarshal(currentRaw, &currentFlags); err != nil {
		return 0, "", fmt.Errorf("decoding work %d flags: %w", workID, err)
	}

	consensus := weightedConsensus(currentFlags, votes)
	maxLevel := catalog.ComputeMaxLevel(consensus)
	// A work at level 2+ loses featured placement. Values are passed as
	// explicitly typed parameters; reusing $maxLevel inside CASE WHEN makes
	// Postgres deduce inconsistent types (SQLSTATE 42P08).
	newFeatured := isFeatured && maxLevel < 2
	newFeaturedOrder := featuredOrder
	if maxLevel >= 2 {
		newFeaturedOrder = 0
	}
	flagsJSON, err := json.Marshal(consensus)
	if err != nil {
		return 0, "", fmt.Errorf("encoding consensus flags: %w", err)
	}

	err = tx.QueryRow(ctx, `
		UPDATE works
		SET flags = $2::jsonb,
		    max_level = $3,
		    is_featured = $4,
		    featured_order = $5,
		    guide_version = guide_version + 1,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING slug
	`, workID, flagsJSON, maxLevel, newFeatured, newFeaturedOrder).Scan(&slug)
	if err != nil {
		return 0, "", fmt.Errorf("applying review consensus to work %d: %w", workID, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, "", fmt.Errorf("committing review %d approval: %w", reviewID, err)
	}
	return workID, slug, nil
}

// RejectReview marks a pending review rejected without touching the work.
func (r *Repo) RejectReview(ctx context.Context, reviewID, adminUserID int64) error {
	if err := r.ensureDB(); err != nil {
		return err
	}
	if reviewID <= 0 || adminUserID <= 0 {
		return fmt.Errorf("%w: reviewID and adminUserID must be positive", ErrInvalidReview)
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE work_reviews
		SET status = 'rejected',
		    reviewed_by = $2,
		    reviewed_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, reviewID, adminUserID)
	if err != nil {
		return fmt.Errorf("rejecting review %d: %w", reviewID, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	return checkNotPendingOrNotFound(ctx, r.db, `SELECT EXISTS (SELECT 1 FROM work_reviews WHERE id = $1)`, reviewID)
}

func loadApprovedVotes(ctx context.Context, q querier, workID int64) ([]reviewVote, error) {
	rows, err := q.Query(ctx, `
		SELECT r.flags, u.role, u.approved_reviews, COALESCE(r.reviewed_at, r.created_at)
		FROM work_reviews r
		JOIN users u ON u.id = r.user_id
		WHERE r.work_id = $1 AND r.status = 'approved'
	`, workID)
	if err != nil {
		return nil, fmt.Errorf("loading approved review votes: %w", err)
	}
	defer rows.Close()

	var votes []reviewVote
	for rows.Next() {
		var raw []byte
		var role string
		var approved int
		var reviewedAt time.Time
		if err := rows.Scan(&raw, &role, &approved, &reviewedAt); err != nil {
			return nil, fmt.Errorf("scanning approved review vote: %w", err)
		}
		var flags map[string]catalog.FlagEntry
		if err := json.Unmarshal(raw, &flags); err != nil {
			return nil, fmt.Errorf("decoding approved review flags: %w", err)
		}
		votes = append(votes, reviewVote{
			flags:      flags,
			weight:     reviewWeight(role, approved),
			reviewedAt: reviewedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating approved review votes: %w", err)
	}
	return votes, nil
}

func scanReview(s rowScanner) (*Review, error) {
	var rev Review
	var flagsRaw []byte
	var reviewedAt *time.Time
	if err := s.Scan(
		&rev.ID, &rev.WorkID, &rev.WorkSlug, &rev.WorkTitle,
		&rev.UserID, &rev.Username, &rev.DisplayName, &rev.Role, &rev.ApprovedReviews,
		&flagsRaw, &rev.Note, &rev.Status, &rev.CreatedAt, &reviewedAt,
	); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(flagsRaw, &rev.Flags); err != nil {
		return nil, fmt.Errorf("decoding review %d flags: %w", rev.ID, err)
	}
	rev.ReviewedAt = reviewedAt
	return &rev, nil
}
