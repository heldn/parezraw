package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"parezraw/internal/search"
)

const (
	// MaxNoteRunes is the maximum allowed rune length for a per-flag explanation note.
	MaxNoteRunes = 240

	defaultPageLimit     = 24
	defaultFeaturedLimit = 12
	maxPageLimit         = 100
	maxSlugBaseLen       = 80
)

var (
	// ErrNotFound is returned when a requested work does not exist or is not approved.
	ErrNotFound = errors.New("work not found")
	// ErrInvalidFlag is returned when content flag keys, levels, or notes fail validation.
	ErrInvalidFlag = errors.New("invalid flag")
	// ErrInvalidException is returned when positive exception keys fail validation.
	ErrInvalidException = errors.New("invalid exception")
	// ErrFeaturedLevelTooHigh is returned when attempting to feature a work with max_level > 1.
	ErrFeaturedLevelTooHigh = errors.New("cannot feature work with max_level > 1")
	// ErrFeaturedNotAllowed is returned when attempting to feature a non-approved work.
	ErrFeaturedNotAllowed = errors.New("cannot feature non-approved work")

	likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
)

// FlagEntry represents a single content flag severity level (0..3) and optional note.
type FlagEntry struct {
	Level int    `json:"level"`
	Note  string `json:"note,omitempty"`
}

// GuideFlag represents a classification flag or positive exception defined in guide_flags.
type GuideFlag struct {
	Key          string            `json:"key"`
	Category     string            `json:"category"`
	SortOrder    int               `json:"sort_order"`
	Labels       map[string]string `json:"labels"`
	Descriptions map[string]string `json:"descriptions"`
	Active       bool              `json:"active"`
}

// HelperCredit represents a credited contributor on a work detail page.
type HelperCredit struct {
	Username         string `json:"username"`
	DisplayName      string `json:"display_name"`
	ContributionType string `json:"contribution_type"`
}

// Work represents a cataloged creative work with content flags, exceptions, and credits.
type Work struct {
	ID             int64
	Slug           string
	MediaType      string
	ExternalSource string
	ExternalID     string
	TitleCKB       string
	TitleKMR       string
	TitleEN        string
	TitleAR        string
	TitleJA        string
	TitleRomaji    string
	Aliases        []string
	SynopsisCKB    string
	SynopsisEN     string
	SynopsisAR     string
	Genres         []string
	ReleaseYear    int
	LengthLabel    string
	PosterPath     string
	Flags          map[string]FlagEntry
	Exceptions     map[string]bool
	MaxLevel       int16
	IsFeatured     bool
	FeaturedOrder  int
	KurdolphinURL  string
	GuideVersion   int
	Status         string
	Helpers        []HelperCredit
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// BrowseFilter specifies safe browse filtering and pagination parameters.
type BrowseFilter struct {
	MediaType   string
	Exception   string
	StrictClean bool
	Sort        string
	Limit       int
	Offset      int
}

// SearchFilter specifies direct search filtering and pagination parameters.
type SearchFilter struct {
	Query       string
	MediaType   string
	Exception   string
	StrictClean bool
	Sort        string
	Limit       int
	Offset      int
}

// ValidateFlags checks that all flag keys exist in validKeys (with value true),
// levels are within 0..3, and notes do not exceed MaxNoteRunes.
func ValidateFlags(flags map[string]FlagEntry, validKeys map[string]bool) error {
	if len(flags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(flags))
	for k := range flags {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if k == "" || !validKeys[k] {
			return fmt.Errorf("%w: unknown flag key %q", ErrInvalidFlag, k)
		}
		entry := flags[k]
		if entry.Level < 0 || entry.Level > 3 {
			return fmt.Errorf("%w: flag %q level %d out of range 0..3", ErrInvalidFlag, k, entry.Level)
		}
		if utf8.RuneCountInString(entry.Note) > MaxNoteRunes {
			return fmt.Errorf("%w: flag %q note exceeds %d runes", ErrInvalidFlag, k, MaxNoteRunes)
		}
	}
	return nil
}

// ValidateExceptions checks that all exception keys exist in validExceptionKeys (with value true).
func ValidateExceptions(ex map[string]bool, validExceptionKeys map[string]bool) error {
	if len(ex) == 0 {
		return nil
	}
	keys := make([]string, 0, len(ex))
	for k := range ex {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if k == "" || !validExceptionKeys[k] {
			return fmt.Errorf("%w: unknown exception key %q", ErrInvalidException, k)
		}
	}
	return nil
}

// ComputeMaxLevel returns the highest severity level across flags, clamped to 0..3.
func ComputeMaxLevel(flags map[string]FlagEntry) int16 {
	var maxLevel int
	for _, entry := range flags {
		if entry.Level > maxLevel {
			maxLevel = entry.Level
		}
	}
	if maxLevel > 3 {
		maxLevel = 3
	}
	return int16(maxLevel)
}

// GenerateSlug produces a URL-safe ASCII slug from title and optional positive work ID,
// folding Latin diacritics and falling back to "work" for non-ASCII or empty titles.
func GenerateSlug(title string, id int64) string {
	norm := search.Normalize(title)
	var b strings.Builder
	b.Grow(len(norm))
	lastHyphen := false

	for _, r := range norm {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
			continue
		}
		if b.Len() > 0 && !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
	}

	base := strings.TrimRight(b.String(), "-")
	if len(base) > maxSlugBaseLen {
		base = strings.TrimRight(base[:maxSlugBaseLen], "-")
	}
	if base == "" {
		base = "work"
	}
	if id > 0 {
		return fmt.Sprintf("%s-%d", base, id)
	}
	return base
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type rowScanner interface {
	Scan(dest ...any) error
}

// Repo provides PostgreSQL queries and updates for works and guide flags.
type Repo struct {
	db querier
}

// NewRepo constructs a Repo backed by pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	var q querier
	if pool != nil {
		q = pool
	}
	return &Repo{db: q}
}

func (r *Repo) ensureDB() error {
	if r == nil || r.db == nil {
		return errors.New("catalog repo requires a database pool")
	}
	return nil
}

const workSelectColumns = `
	id, slug, media_type, external_source, external_id,
	title_ckb, title_kmr, title_en, title_ar, title_ja, title_romaji,
	COALESCE(aliases, '{}'), synopsis_ckb, synopsis_en, synopsis_ar,
	COALESCE(genres, '{}'), COALESCE(release_year, 0), length_label, poster_path,
	flags, exceptions, max_level, is_featured, featured_order,
	kurdolphin_url, guide_version, status, created_at, updated_at`

// ListBrowse returns approved safe works (max_level <= 1, or max_level = 0 when StrictClean is true).
func (r *Repo) ListBrowse(ctx context.Context, f BrowseFilter) ([]Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	sql, args := buildBrowseQuery(f)
	return r.queryWorks(ctx, sql, args...)
}

// SearchWorks normalizes f.Query and searches approved works. Empty or punctuation-only queries
// delegate to ListBrowse so Level 2-3 works never leak outside explicit title searches.
func (r *Repo) SearchWorks(ctx context.Context, f SearchFilter) ([]Work, error) {
	normQuery := search.Normalize(f.Query)
	if normQuery == "" {
		return r.ListBrowse(ctx, BrowseFilter{
			MediaType:   f.MediaType,
			Exception:   f.Exception,
			StrictClean: f.StrictClean,
			Sort:        f.Sort,
			Limit:       f.Limit,
			Offset:      f.Offset,
		})
	}
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	sql, args := buildSearchQuery(f.Query, normQuery, f)
	return r.queryWorks(ctx, sql, args...)
}

// ListFeatured returns approved featured safe works (max_level <= 1) ordered by featured_order.
func (r *Repo) ListFeatured(ctx context.Context, limit int) ([]Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	sql, args := buildFeaturedQuery(limit)
	return r.queryWorks(ctx, sql, args...)
}

// CountBrowseByMediaType returns approved safe work counts grouped by media_type.
func (r *Repo) CountBrowseByMediaType(ctx context.Context, strict bool, exception string) (map[string]int, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	conds := []string{"status = 'approved'"}
	if strict {
		conds = append(conds, "max_level = 0")
	} else {
		conds = append(conds, "max_level <= 1")
	}
	var args []any
	if ex := strings.TrimSpace(exception); ex != "" {
		args = append(args, ex)
		conds = append(conds, fmt.Sprintf("exceptions -> $%d::text = 'true'::jsonb", len(args)))
	}
	sql := fmt.Sprintf(`SELECT media_type, COUNT(*) FROM works WHERE %s GROUP BY media_type`, strings.Join(conds, " AND "))
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("counting works by media type: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var mt string
		var cnt int
		if err := rows.Scan(&mt, &cnt); err != nil {
			return nil, fmt.Errorf("scanning media type count: %w", err)
		}
		counts[mt] = cnt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating media type counts: %w", err)
	}
	return counts, nil
}

// RandomSafeWork returns a random approved safe work (max_level <= 1, or 0 when strict).
func (r *Repo) RandomSafeWork(ctx context.Context, mediaType, exception string, strict bool) (*Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	conds := []string{"status = 'approved'"}
	if strict {
		conds = append(conds, "max_level = 0")
	} else {
		conds = append(conds, "max_level <= 1")
	}
	var args []any
	if mt := strings.ToLower(strings.TrimSpace(mediaType)); mt != "" {
		args = append(args, mt)
		conds = append(conds, fmt.Sprintf("media_type = $%d", len(args)))
	}
	if ex := strings.TrimSpace(exception); ex != "" {
		args = append(args, ex)
		conds = append(conds, fmt.Sprintf("exceptions -> $%d::text = 'true'::jsonb", len(args)))
	}
	sql := fmt.Sprintf(`SELECT %s FROM works WHERE %s ORDER BY RANDOM() LIMIT 1`, workSelectColumns, strings.Join(conds, " AND "))
	w, err := scanWork(r.db.QueryRow(ctx, sql, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("selecting random safe work: %w", err)
	}
	return &w, nil
}

// GetBySlug loads an approved work by slug along with its credited helpers.
func (r *Repo) GetBySlug(ctx context.Context, slug string) (*Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, ErrNotFound
	}

	sql := `SELECT ` + workSelectColumns + ` FROM works WHERE slug = $1 AND status = 'approved'`
	w, err := scanWork(r.db.QueryRow(ctx, sql, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading work %q: %w", slug, err)
	}

	helpers, err := r.listWorkHelpers(ctx, w.ID)
	if err != nil {
		return nil, err
	}
	w.Helpers = helpers
	return &w, nil
}

// GetByExternal loads an approved work by its upstream source and ID so
// submitters can be guided to the existing page instead of re-adding it.
func (r *Repo) GetByExternal(ctx context.Context, source, externalID string) (*Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	source = strings.ToLower(strings.TrimSpace(source))
	externalID = strings.TrimSpace(externalID)
	if source == "" || externalID == "" {
		return nil, ErrNotFound
	}
	sql := `SELECT ` + workSelectColumns + ` FROM works WHERE external_source = $1 AND external_id = $2 AND status = 'approved'`
	w, err := scanWork(r.db.QueryRow(ctx, sql, source, externalID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading work %s:%s: %w", source, externalID, err)
	}
	return &w, nil
}

// GetByID loads a work by primary key regardless of status; used by the admin dashboard
// to preserve existing featured/Kurdolphin state on edit approvals.
func (r *Repo) GetByID(ctx context.Context, id int64) (*Work, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, ErrNotFound
	}

	sql := `SELECT ` + workSelectColumns + ` FROM works WHERE id = $1`
	w, err := scanWork(r.db.QueryRow(ctx, sql, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading work %d: %w", id, err)
	}

	helpers, err := r.listWorkHelpers(ctx, w.ID)
	if err != nil {
		return nil, err
	}
	w.Helpers = helpers
	return &w, nil
}

func (r *Repo) listWorkHelpers(ctx context.Context, workID int64) ([]HelperCredit, error) {
	rows, err := r.db.Query(ctx, `
		SELECT u.username, u.display_name, wh.contribution_type
		FROM work_helpers wh
		JOIN users u ON u.id = wh.user_id
		WHERE wh.work_id = $1
		ORDER BY CASE WHEN wh.contribution_type = 'initial' THEN 0 ELSE 1 END, wh.created_at ASC, u.id ASC
	`, workID)
	if err != nil {
		return nil, fmt.Errorf("listing helpers for work %d: %w", workID, err)
	}
	defer rows.Close()

	helpers := make([]HelperCredit, 0)
	for rows.Next() {
		var hc HelperCredit
		if err := rows.Scan(&hc.Username, &hc.DisplayName, &hc.ContributionType); err != nil {
			return nil, fmt.Errorf("scanning helper credit: %w", err)
		}
		helpers = append(helpers, hc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating helper credits: %w", err)
	}
	return helpers, nil
}

// SetPosterPath updates poster_path for workID, returning ErrNotFound if no row matches.
func (r *Repo) SetPosterPath(ctx context.Context, workID int64, posterPath string) error {
	if err := r.ensureDB(); err != nil {
		return err
	}
	if workID <= 0 {
		return errors.New("workID must be positive")
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE works
		SET poster_path = $2, updated_at = NOW()
		WHERE id = $1
	`, workID, strings.TrimSpace(posterPath))
	if err != nil {
		return fmt.Errorf("updating poster_path for work %d: %w", workID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetFeatured updates featured status, ordering, and Kurdolphin link for workID.
// Featuring works with max_level > 1 or status != 'approved' is strictly rejected.
func (r *Repo) SetFeatured(ctx context.Context, workID int64, featured bool, order int, kurdolphinURL string) error {
	if err := r.ensureDB(); err != nil {
		return err
	}
	if workID <= 0 {
		return errors.New("workID must be positive")
	}

	var status string
	var maxLevel int16
	err := r.db.QueryRow(ctx, `SELECT status, max_level FROM works WHERE id = $1`, workID).Scan(&status, &maxLevel)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("checking work %d before featuring: %w", workID, err)
	}

	if featured {
		if status != "approved" {
			return fmt.Errorf("%w: status is %q", ErrFeaturedNotAllowed, status)
		}
		if maxLevel > 1 {
			return fmt.Errorf("%w: max_level is %d", ErrFeaturedLevelTooHigh, maxLevel)
		}
	}

	tag, err := r.db.Exec(ctx, `
		UPDATE works
		SET is_featured = $2, featured_order = $3, kurdolphin_url = $4, updated_at = NOW()
		WHERE id = $1 AND ($2 = FALSE OR (status = 'approved' AND max_level <= 1))
	`, workID, featured, order, strings.TrimSpace(kurdolphinURL))
	if err != nil {
		return fmt.Errorf("updating featured state for work %d: %w", workID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrFeaturedLevelTooHigh
	}
	return nil
}

// ListGuideFlags returns classification flags and positive exceptions ordered by sort_order.
func (r *Repo) ListGuideFlags(ctx context.Context, includeInactive bool) ([]GuideFlag, error) {
	if err := r.ensureDB(); err != nil {
		return nil, err
	}
	sql, args := buildListGuideFlagsQuery(includeInactive)
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("listing guide flags: %w", err)
	}
	defer rows.Close()

	flags := make([]GuideFlag, 0)
	for rows.Next() {
		var gf GuideFlag
		var labelsRaw, descRaw []byte
		if err := rows.Scan(&gf.Key, &gf.Category, &gf.SortOrder, &labelsRaw, &descRaw, &gf.Active); err != nil {
			return nil, fmt.Errorf("scanning guide flag: %w", err)
		}
		if err := unmarshalJSONMap(labelsRaw, &gf.Labels); err != nil {
			return nil, fmt.Errorf("decoding labels for flag %q: %w", gf.Key, err)
		}
		if err := unmarshalJSONMap(descRaw, &gf.Descriptions); err != nil {
			return nil, fmt.Errorf("decoding descriptions for flag %q: %w", gf.Key, err)
		}
		flags = append(flags, gf)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating guide flags: %w", err)
	}
	return flags, nil
}

// UpsertGuideFlag inserts or updates a guide_flags definition after validating key and category.
func (r *Repo) UpsertGuideFlag(ctx context.Context, gf GuideFlag) error {
	key := strings.ToLower(strings.TrimSpace(gf.Key))
	if !isValidGuideKey(key) {
		return fmt.Errorf("%w: invalid guide flag key %q", ErrInvalidFlag, gf.Key)
	}
	category := strings.ToLower(strings.TrimSpace(gf.Category))
	switch category {
	case "creedal", "moral", "games", "exception":
	default:
		return fmt.Errorf("%w: invalid guide flag category %q", ErrInvalidFlag, gf.Category)
	}
	if err := r.ensureDB(); err != nil {
		return err
	}

	labelsJSON, err := marshalStringMap(gf.Labels)
	if err != nil {
		return fmt.Errorf("encoding labels for %q: %w", key, err)
	}
	descJSON, err := marshalStringMap(gf.Descriptions)
	if err != nil {
		return fmt.Errorf("encoding descriptions for %q: %w", key, err)
	}

	if _, err := r.db.Exec(ctx, `
		INSERT INTO guide_flags (key, category, sort_order, labels, descriptions, active)
		VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6)
		ON CONFLICT (key) DO UPDATE
		SET category = EXCLUDED.category,
			sort_order = EXCLUDED.sort_order,
			labels = EXCLUDED.labels,
			descriptions = EXCLUDED.descriptions,
			active = EXCLUDED.active
	`, key, category, gf.SortOrder, labelsJSON, descJSON, gf.Active); err != nil {
		return fmt.Errorf("upserting guide flag %q: %w", key, err)
	}
	return nil
}

func (r *Repo) queryWorks(ctx context.Context, sql string, args ...any) ([]Work, error) {
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("querying works: %w", err)
	}
	defer rows.Close()

	works := make([]Work, 0)
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		works = append(works, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating works: %w", err)
	}
	return works, nil
}

func scanWork(s rowScanner) (Work, error) {
	var w Work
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
		return Work{}, err
	}
	if err := unmarshalJSONMap(flagsRaw, &w.Flags); err != nil {
		return Work{}, fmt.Errorf("decoding flags for work %d: %w", w.ID, err)
	}
	if err := unmarshalJSONMap(exRaw, &w.Exceptions); err != nil {
		return Work{}, fmt.Errorf("decoding exceptions for work %d: %w", w.ID, err)
	}
	return w, nil
}

func buildBrowseQuery(f BrowseFilter) (string, []any) {
	conds := []string{"status = 'approved'"}
	if f.StrictClean {
		conds = append(conds, "max_level = 0")
	} else {
		conds = append(conds, "max_level <= 1")
	}

	var args []any
	if mt := strings.ToLower(strings.TrimSpace(f.MediaType)); mt != "" {
		args = append(args, mt)
		conds = append(conds, fmt.Sprintf("media_type = $%d", len(args)))
	}
	if ex := strings.TrimSpace(f.Exception); ex != "" {
		args = append(args, ex)
		conds = append(conds, fmt.Sprintf("exceptions -> $%d::text = 'true'::jsonb", len(args)))
	}

	limit, offset := clampPagination(f.Limit, f.Offset, defaultPageLimit)
	args = append(args, limit, offset)
	limitIdx := len(args) - 1
	offsetIdx := len(args)

	sql := fmt.Sprintf(
		`SELECT %s FROM works WHERE %s ORDER BY %s LIMIT $%d OFFSET $%d`,
		workSelectColumns,
		strings.Join(conds, " AND "),
		browseOrderBy(f.Sort),
		limitIdx,
		offsetIdx,
	)
	return sql, args
}

func browseOrderBy(sort string) string {
	switch strings.ToLower(strings.TrimSpace(sort)) {
	case "cleanest":
		return "max_level ASC, is_featured DESC, updated_at DESC, id DESC"
	case "year":
		return "release_year DESC NULLS LAST, updated_at DESC, id DESC"
	default:
		return "is_featured DESC, updated_at DESC, id DESC"
	}
}

func searchSecondaryOrderBy(sort string) string {
	switch strings.ToLower(strings.TrimSpace(sort)) {
	case "cleanest":
		return "max_level ASC, id DESC"
	case "year":
		return "release_year DESC NULLS LAST, max_level ASC, id DESC"
	case "newest":
		return "updated_at DESC, id DESC"
	default:
		return "max_level ASC, id DESC"
	}
}

func buildFeaturedQuery(limit int) (string, []any) {
	lim, _ := clampPagination(limit, 0, defaultFeaturedLimit)
	sql := fmt.Sprintf(
		`SELECT %s FROM works WHERE status = 'approved' AND is_featured = TRUE AND max_level <= 1 ORDER BY featured_order ASC, updated_at DESC, id DESC LIMIT $1`,
		workSelectColumns,
	)
	return sql, []any{lim}
}

func buildSearchQuery(rawQuery, normQuery string, f SearchFilter) (string, []any) {
	if normQuery == "" {
		return buildBrowseQuery(BrowseFilter{
			MediaType:   f.MediaType,
			Exception:   f.Exception,
			StrictClean: f.StrictClean,
			Sort:        f.Sort,
			Limit:       f.Limit,
			Offset:      f.Offset,
		})
	}

	rawLower := strings.ToLower(strings.TrimSpace(rawQuery))
	escapedNorm := likeEscaper.Replace(normQuery)
	escapedRaw := likeEscaper.Replace(rawLower)

	args := []any{
		normQuery,               // $1: normalized query
		escapedNorm + "%",       // $2: normalized prefix LIKE
		"%" + escapedNorm + "%", // $3: normalized contains LIKE
		escapedRaw + "%",        // $4: raw lower prefix LIKE
		rawLower,                // $5: raw lower exact match
	}

	conds := []string{"status = 'approved'"}
	if f.StrictClean {
		conds = append(conds, "max_level = 0")
	}
	if mt := strings.ToLower(strings.TrimSpace(f.MediaType)); mt != "" {
		args = append(args, mt)
		conds = append(conds, fmt.Sprintf("media_type = $%d", len(args)))
	}
	if ex := strings.TrimSpace(f.Exception); ex != "" {
		args = append(args, ex)
		conds = append(conds, fmt.Sprintf("exceptions -> $%d::text = 'true'::jsonb", len(args)))
	}

	conds = append(conds, `(search_blob LIKE $3 ESCAPE '\' OR similarity(search_blob, $1) > 0.15 OR word_similarity($1, search_blob) > 0.4)`)

	limit, offset := clampPagination(f.Limit, f.Offset, defaultPageLimit)
	args = append(args, limit, offset)
	limitIdx := len(args) - 1
	offsetIdx := len(args)

	sql := fmt.Sprintf(`SELECT %s FROM works WHERE %s ORDER BY
		CASE
			WHEN search_blob = $1
				OR LOWER(title_ckb) = $5
				OR LOWER(title_kmr) = $5
				OR LOWER(title_en) = $5
				OR LOWER(title_ar) = $5
				OR LOWER(title_ja) = $5
				OR LOWER(title_romaji) = $5
				OR EXISTS (SELECT 1 FROM unnest(aliases) AS a WHERE LOWER(a) = $5)
			THEN 0
			WHEN search_blob LIKE $2 ESCAPE '\'
				OR LOWER(title_ckb) LIKE $4 ESCAPE '\'
				OR LOWER(title_kmr) LIKE $4 ESCAPE '\'
				OR LOWER(title_en) LIKE $4 ESCAPE '\'
				OR LOWER(title_ar) LIKE $4 ESCAPE '\'
				OR LOWER(title_ja) LIKE $4 ESCAPE '\'
				OR LOWER(title_romaji) LIKE $4 ESCAPE '\'
			THEN 1
			WHEN search_blob LIKE $3 ESCAPE '\'
			THEN 2
			ELSE 3
		END ASC,
		GREATEST(similarity(search_blob, $1), word_similarity($1, search_blob)) DESC,
		%s
		LIMIT $%d OFFSET $%d`,
		workSelectColumns,
		strings.Join(conds, " AND "),
		searchSecondaryOrderBy(f.Sort),
		limitIdx,
		offsetIdx,
	)
	return sql, args
}

func buildListGuideFlagsQuery(includeInactive bool) (string, []any) {
	if includeInactive {
		return `SELECT key, category, sort_order, labels, descriptions, active FROM guide_flags ORDER BY sort_order ASC, key ASC`, nil
	}
	return `SELECT key, category, sort_order, labels, descriptions, active FROM guide_flags WHERE active = TRUE ORDER BY sort_order ASC, key ASC`, nil
}

func clampPagination(limit, offset, defLimit int) (int, int) {
	if limit <= 0 {
		limit = defLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func isValidGuideKey(key string) bool {
	if len(key) == 0 || len(key) > 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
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

func marshalStringMap(m map[string]string) ([]byte, error) {
	if m == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(m)
}
