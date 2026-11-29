package catalog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type recordedCall struct {
	sql  string
	args []any
}

type fakeRow struct {
	values []any
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return assignRowValues(r.values, dest...)
}

type fakeRows struct {
	rows [][]any
	idx  int
	err  error
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeRows) TypeMap() *pgtype.Map                         { return nil }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	return assignRowValues(r.rows[r.idx-1], dest...)
}

func assignRowValues(vals []any, dest ...any) error {
	for i := range dest {
		switch d := dest[i].(type) {
		case *int64:
			*d = vals[i].(int64)
		case *int16:
			*d = vals[i].(int16)
		case *int:
			*d = vals[i].(int)
		case *string:
			*d = vals[i].(string)
		case *bool:
			*d = vals[i].(bool)
		case *[]string:
			*d = vals[i].([]string)
		case *[]byte:
			*d = vals[i].([]byte)
		case *time.Time:
			*d = vals[i].(time.Time)
		default:
			panic("unsupported fake scan type")
		}
	}
	return nil
}

type fakeQuerier struct {
	queries    []recordedCall
	queryRows  []pgx.Rows
	rowResults []pgx.Row
	execTags   []pgconn.CommandTag
}

func (f *fakeQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.queries = append(f.queries, recordedCall{sql: sql, args: args})
	if len(f.queryRows) > 0 {
		res := f.queryRows[0]
		f.queryRows = f.queryRows[1:]
		return res, nil
	}
	return &fakeRows{}, nil
}

func (f *fakeQuerier) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.queries = append(f.queries, recordedCall{sql: sql, args: args})
	if len(f.rowResults) > 0 {
		res := f.rowResults[0]
		f.rowResults = f.rowResults[1:]
		return res
	}
	return fakeRow{err: pgx.ErrNoRows}
}

func (f *fakeQuerier) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.queries = append(f.queries, recordedCall{sql: sql, args: args})
	if len(f.execTags) > 0 {
		tag := f.execTags[0]
		f.execTags = f.execTags[1:]
		return tag, nil
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestBuildBrowseQueryVisibilityAndFilters(t *testing.T) {
	t.Run("default_enforces_approved_and_max_level_le_1", func(t *testing.T) {
		sql, args := buildBrowseQuery(BrowseFilter{})
		if !strings.Contains(sql, "status = 'approved'") {
			t.Fatalf("expected status = 'approved' in SQL: %s", sql)
		}
		if !strings.Contains(sql, "max_level <= 1") {
			t.Fatalf("expected max_level <= 1 in SQL: %s", sql)
		}
		if strings.Contains(sql, "max_level = 0") {
			t.Fatalf("did not expect max_level = 0 in default browse SQL: %s", sql)
		}
		if len(args) != 2 || args[0] != defaultPageLimit || args[1] != 0 {
			t.Fatalf("unexpected default pagination args: %v", args)
		}
	})

	t.Run("strict_clean_enforces_max_level_0", func(t *testing.T) {
		sql, _ := buildBrowseQuery(BrowseFilter{StrictClean: true})
		if !strings.Contains(sql, "status = 'approved'") || !strings.Contains(sql, "max_level = 0") {
			t.Fatalf("expected strict clean predicates in SQL: %s", sql)
		}
		if strings.Contains(sql, "max_level <= 1") {
			t.Fatalf("did not expect max_level <= 1 when StrictClean=true: %s", sql)
		}
	})

	t.Run("filters_media_type_exception_and_bounds_limit_offset", func(t *testing.T) {
		sql, args := buildBrowseQuery(BrowseFilter{
			MediaType: " Anime ",
			Exception: "no_music",
			Limit:     500,
			Offset:    -10,
		})
		if !strings.Contains(sql, "media_type = $1") {
			t.Fatalf("expected parameterized media_type filter in SQL: %s", sql)
		}
		if !strings.Contains(sql, "exceptions -> $2::text = 'true'::jsonb") {
			t.Fatalf("expected parameterized exception JSONB filter in SQL: %s", sql)
		}
		if len(args) != 4 || args[0] != "anime" || args[1] != "no_music" || args[2] != maxPageLimit || args[3] != 0 {
			t.Fatalf("unexpected bound args: %#v", args)
		}
	})
}

func TestBuildFeaturedQuery(t *testing.T) {
	sql, args := buildFeaturedQuery(0)
	for _, required := range []string{
		"status = 'approved'",
		"is_featured = TRUE",
		"max_level <= 1",
		"ORDER BY featured_order ASC",
		"LIMIT $1",
	} {
		if !strings.Contains(sql, required) {
			t.Fatalf("featured SQL missing %q: %s", required, sql)
		}
	}
	if len(args) != 1 || args[0] != defaultFeaturedLimit {
		t.Fatalf("unexpected featured limit args: %v", args)
	}
}

func TestBuildSearchQuery(t *testing.T) {
	t.Run("empty_normalized_query_falls_back_to_safe_browse", func(t *testing.T) {
		sql, _ := buildSearchQuery("   ???  ", "", SearchFilter{MediaType: "anime"})
		if !strings.Contains(sql, "status = 'approved'") || !strings.Contains(sql, "max_level <= 1") {
			t.Fatalf("expected empty normQuery to emit safe browse SQL, got: %s", sql)
		}
		if strings.Contains(sql, "search_blob") {
			t.Fatalf("empty normQuery must not run trigram/search query: %s", sql)
		}
	})

	t.Run("non_empty_search_allows_all_approved_levels_unless_strict", func(t *testing.T) {
		sql, args := buildSearchQuery("Attack", "attack", SearchFilter{Limit: 15, Offset: 5})
		if !strings.Contains(sql, "status = 'approved'") {
			t.Fatalf("expected status = 'approved' in search SQL: %s", sql)
		}
		if strings.Contains(sql, "max_level <= 1") || strings.Contains(sql, "max_level = 0") {
			t.Fatalf("non-strict search must allow Level 2-3 works: %s", sql)
		}
		if !strings.Contains(sql, "similarity(search_blob, $1)") || !strings.Contains(sql, "search_blob LIKE") {
			t.Fatalf("expected trigram and LIKE predicates in search SQL: %s", sql)
		}
		if args[0] != "attack" {
			t.Fatalf("expected first bind arg to be normalized query, got %#v", args[0])
		}
	})

	t.Run("non_empty_search_strict_clean_enforces_max_level_0", func(t *testing.T) {
		sql, _ := buildSearchQuery("Attack", "attack", SearchFilter{StrictClean: true})
		if !strings.Contains(sql, "max_level = 0") {
			t.Fatalf("expected max_level = 0 for StrictClean search: %s", sql)
		}
	})

	t.Run("escapes_like_wildcards", func(t *testing.T) {
		_, args := buildSearchQuery("100%_test", "100 test", SearchFilter{})
		rawPrefix := args[3].(string)
		if rawPrefix != `100\%\_test%` {
			t.Fatalf("expected escaped LIKE prefix pattern, got %q", rawPrefix)
		}
	})
}

func TestRepoSearchWorksDelegationAndGuardsOffline(t *testing.T) {
	ctx := context.Background()

	t.Run("punctuation_and_empty_queries_delegate_to_safe_browse", func(t *testing.T) {
		fq := &fakeQuerier{}
		repo := &Repo{db: fq}

		for _, q := range []string{"", "   ", "   ???  ", "...---!!!"} {
			if _, err := repo.SearchWorks(ctx, SearchFilter{Query: q, MediaType: "anime"}); err != nil {
				t.Fatalf("SearchWorks(%q) failed: %v", q, err)
			}
		}
		if len(fq.queries) != 4 {
			t.Fatalf("expected 4 queries, got %d", len(fq.queries))
		}
		for i, call := range fq.queries {
			if !strings.Contains(call.sql, "max_level <= 1") || strings.Contains(call.sql, "similarity(") {
				t.Fatalf("query #%d did not delegate to safe browse: %s", i, call.sql)
			}
		}

		// StrictClean with punctuation still enforces max_level = 0.
		if _, err := repo.SearchWorks(ctx, SearchFilter{Query: "???", StrictClean: true}); err != nil {
			t.Fatalf("SearchWorks(StrictClean) failed: %v", err)
		}
		last := fq.queries[len(fq.queries)-1]
		if !strings.Contains(last.sql, "max_level = 0") {
			t.Fatalf("expected StrictClean browse fallback to enforce max_level = 0, got: %s", last.sql)
		}
	})

	t.Run("non_empty_query_normalizes_and_runs_search_query", func(t *testing.T) {
		fq := &fakeQuerier{}
		repo := &Repo{db: fq}

		if _, err := repo.SearchWorks(ctx, SearchFilter{Query: "کوردستان"}); err != nil {
			t.Fatalf("SearchWorks failed: %v", err)
		}
		if len(fq.queries) != 1 {
			t.Fatalf("expected 1 query, got %d", len(fq.queries))
		}
		if fq.queries[0].args[0] != "كوردستان" {
			t.Fatalf("expected normalized Kurdish query 'كوردستان', got %#v", fq.queries[0].args[0])
		}
		if strings.Contains(fq.queries[0].sql, "max_level <= 1") {
			t.Fatalf("non-empty non-strict search must not block Level 2-3: %s", fq.queries[0].sql)
		}
	})

	t.Run("set_featured_rejects_high_level_and_archived", func(t *testing.T) {
		fq := &fakeQuerier{
			rowResults: []pgx.Row{
				fakeRow{values: []any{"approved", int16(2)}},
				fakeRow{values: []any{"archived", int16(0)}},
				fakeRow{values: []any{"approved", int16(1)}},
			},
			execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")},
		}
		repo := &Repo{db: fq}

		if err := repo.SetFeatured(ctx, 10, true, 1, "https://kurdolphin.example/10"); !errors.Is(err, ErrFeaturedLevelTooHigh) {
			t.Fatalf("expected ErrFeaturedLevelTooHigh for max_level=2, got %v", err)
		}
		if err := repo.SetFeatured(ctx, 11, true, 1, ""); !errors.Is(err, ErrFeaturedNotAllowed) {
			t.Fatalf("expected ErrFeaturedNotAllowed for archived work, got %v", err)
		}
		if err := repo.SetFeatured(ctx, 12, true, 2, "https://kurdolphin.example/12"); err != nil {
			t.Fatalf("expected SetFeatured on level 1 approved work to pass, got %v", err)
		}
	})

	t.Run("get_by_slug_scans_work_and_helpers", func(t *testing.T) {
		now := time.Now().UTC()
		fq := &fakeQuerier{
			rowResults: []pgx.Row{
				fakeRow{values: []any{
					int64(42), "attack-on-titan-42", "anime", "anilist", "16498",
					"هێرش بۆ سەر زەبەلاحەکان", "", "Attack on Titan", "", "進撃の巨人", "Shingeki no Kyojin",
					[]string{"AoT"}, "syn ckb", "syn en", "syn ar",
					[]string{"Action"}, 2013, "25 eps", "/posters/42.jpg",
					[]byte(`{"shocking":{"level":3,"note":"graphic gore"}}`),
					[]byte(`{"no_music":false}`),
					int16(3), false, 0, "", 1, "approved", now, now,
				}},
			},
			queryRows: []pgx.Rows{
				&fakeRows{rows: [][]any{
					{"sara", "Sara K.", "initial"},
				}},
			},
		}
		repo := &Repo{db: fq}
		w, err := repo.GetBySlug(ctx, "attack-on-titan-42")
		if err != nil {
			t.Fatalf("GetBySlug failed: %v", err)
		}
		if w.ID != 42 || w.MaxLevel != 3 || w.Flags["shocking"].Level != 3 || len(w.Helpers) != 1 || w.Helpers[0].Username != "sara" {
			t.Fatalf("unexpected scanned Work: %+v", w)
		}
	})

	t.Run("nil_repo_and_invalid_inputs_fail_cleanly", func(t *testing.T) {
		nilRepo := NewRepo(nil)
		if _, err := nilRepo.ListBrowse(ctx, BrowseFilter{}); err == nil {
			t.Fatal("expected error for nil pool on ListBrowse")
		}
		if _, err := nilRepo.ListFeatured(ctx, 5); err == nil {
			t.Fatal("expected error for nil pool on ListFeatured")
		}
		if _, err := nilRepo.GetBySlug(ctx, "x"); err == nil {
			t.Fatal("expected error for nil pool on GetBySlug")
		}
		if err := nilRepo.SetPosterPath(ctx, 1, "/posters/1.jpg"); err == nil {
			t.Fatal("expected error for nil pool on SetPosterPath")
		}
		if err := nilRepo.SetFeatured(ctx, 1, true, 1, ""); err == nil {
			t.Fatal("expected error for nil pool on SetFeatured")
		}
		if _, err := nilRepo.ListGuideFlags(ctx, false); err == nil {
			t.Fatal("expected error for nil pool on ListGuideFlags")
		}
		if err := nilRepo.UpsertGuideFlag(ctx, GuideFlag{Key: "bad key!", Category: "invalid"}); err == nil {
			t.Fatal("expected error for invalid UpsertGuideFlag input")
		}
	})

	t.Run("set_poster_path_and_guide_flags_offline", func(t *testing.T) {
		fq := &fakeQuerier{
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("UPDATE 0"),
				pgconn.NewCommandTag("UPDATE 1"),
				pgconn.NewCommandTag("INSERT 0 1"),
			},
			queryRows: []pgx.Rows{
				&fakeRows{rows: [][]any{
					{"blasphemy", "creedal", 10, []byte(`{"en":"Blasphemy"}`), []byte(`{"en":"Desc"}`), true},
				}},
			},
		}
		repo := &Repo{db: fq}

		if err := repo.SetPosterPath(ctx, 99, "/posters/99.jpg"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound when RowsAffected=0, got %v", err)
		}
		if err := repo.SetPosterPath(ctx, 42, " /posters/42.jpg "); err != nil {
			t.Fatalf("SetPosterPath failed: %v", err)
		}
		if fq.queries[1].args[1] != "/posters/42.jpg" {
			t.Fatalf("expected trimmed poster path, got %#v", fq.queries[1].args[1])
		}

		if err := repo.UpsertGuideFlag(ctx, GuideFlag{
			Key:          "Custom_Flag",
			Category:     "MORAL",
			SortOrder:    50,
			Labels:       map[string]string{"en": "Custom"},
			Descriptions: nil,
			Active:       true,
		}); err != nil {
			t.Fatalf("UpsertGuideFlag failed: %v", err)
		}
		upsertArgs := fq.queries[2].args
		if upsertArgs[0] != "custom_flag" || upsertArgs[1] != "moral" || string(upsertArgs[4].([]byte)) != "{}" {
			t.Fatalf("unexpected UpsertGuideFlag args: %#v", upsertArgs)
		}

		flags, err := repo.ListGuideFlags(ctx, false)
		if err != nil {
			t.Fatalf("ListGuideFlags failed: %v", err)
		}
		if len(flags) != 1 || flags[0].Key != "blasphemy" || flags[0].Labels["en"] != "Blasphemy" {
			t.Fatalf("unexpected guide flags: %+v", flags)
		}
		if !strings.Contains(fq.queries[3].sql, "WHERE active = TRUE") {
			t.Fatalf("expected active = TRUE filter when includeInactive=false: %s", fq.queries[3].sql)
		}
	})
}
