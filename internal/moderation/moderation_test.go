package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"parezraw/internal/catalog"
	"parezraw/internal/db"
	"parezraw/internal/search"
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
		case **int64:
			if vals[i] == nil {
				*d = nil
			} else {
				v := vals[i].(*int64)
				*d = v
			}
		case *int16:
			*d = vals[i].(int16)
		case *int:
			// pgx returns COUNT(*) as int64; mirror its int64->int coercion.
			switch v := vals[i].(type) {
			case int:
				*d = v
			case int64:
				*d = int(v)
			default:
				panic(fmt.Sprintf("unsupported fake scan value %T for *int", vals[i]))
			}
		case *string:
			*d = vals[i].(string)
		case *bool:
			*d = vals[i].(bool)
		case *[]string:
			*d = vals[i].([]string)
		case *[]byte:
			if vals[i] == nil {
				*d = nil
			} else {
				*d = vals[i].([]byte)
			}
		case *time.Time:
			*d = vals[i].(time.Time)
		default:
			panic(fmt.Sprintf("unsupported fake scan type %T", dest[i]))
		}
	}
	return nil
}

type fakeDB struct {
	calls      []recordedCall
	queryRows  []pgx.Rows
	rowResults []pgx.Row
	execTags   []pgconn.CommandTag
	execErrs   []error

	tx       *fakeTx
	beginErr error
}

func (f *fakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.calls = append(f.calls, recordedCall{sql: sql, args: args})
	if len(f.queryRows) > 0 {
		res := f.queryRows[0]
		f.queryRows = f.queryRows[1:]
		return res, nil
	}
	return &fakeRows{}, nil
}

func (f *fakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.calls = append(f.calls, recordedCall{sql: sql, args: args})
	if len(f.rowResults) > 0 {
		res := f.rowResults[0]
		f.rowResults = f.rowResults[1:]
		return res
	}
	return fakeRow{err: pgx.ErrNoRows}
}

func (f *fakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.calls = append(f.calls, recordedCall{sql: sql, args: args})
	var err error
	if len(f.execErrs) > 0 {
		err = f.execErrs[0]
		f.execErrs = f.execErrs[1:]
	}
	if len(f.execTags) > 0 {
		tag := f.execTags[0]
		f.execTags = f.execTags[1:]
		return tag, err
	}
	return pgconn.NewCommandTag("UPDATE 1"), err
}

func (f *fakeDB) BeginTx(_ context.Context) (txer, error) {
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	if f.tx == nil {
		f.tx = &fakeTx{}
	}
	return f.tx, nil
}

type fakeTx struct {
	calls      []recordedCall
	queryRows  []pgx.Rows
	rowResults []pgx.Row
	execTags   []pgconn.CommandTag
	execErrs   []error
	committed  bool
	rolledBack bool
	commitErr  error
}

func (tx *fakeTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.calls = append(tx.calls, recordedCall{sql: sql, args: args})
	if len(tx.queryRows) > 0 {
		res := tx.queryRows[0]
		tx.queryRows = tx.queryRows[1:]
		return res, nil
	}
	return &fakeRows{}, nil
}

func (tx *fakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.calls = append(tx.calls, recordedCall{sql: sql, args: args})
	if len(tx.rowResults) > 0 {
		res := tx.rowResults[0]
		tx.rowResults = tx.rowResults[1:]
		return res
	}
	return fakeRow{err: pgx.ErrNoRows}
}

func (tx *fakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.calls = append(tx.calls, recordedCall{sql: sql, args: args})
	var err error
	if len(tx.execErrs) > 0 {
		err = tx.execErrs[0]
		tx.execErrs = tx.execErrs[1:]
	}
	if len(tx.execTags) > 0 {
		tag := tx.execTags[0]
		tx.execTags = tx.execTags[1:]
		return tag, err
	}
	return pgconn.NewCommandTag("UPDATE 1"), err
}

func (tx *fakeTx) Commit(_ context.Context) error {
	if tx.commitErr != nil {
		return tx.commitErr
	}
	tx.committed = true
	return nil
}

func (tx *fakeTx) Rollback(_ context.Context) error {
	tx.rolledBack = true
	return nil
}

func standardGuideFlagRows() *fakeRows {
	return &fakeRows{rows: [][]any{
		{"blasphemy", "creedal"},
		{"magic", "creedal"},
		{"sex", "moral"},
		{"nudity", "moral"},
		{"shocking", "moral"},
		{"temptation", "moral"},
		{"no_music", "exception"},
		{"no_profanity", "exception"},
		{"no_romance", "exception"},
	}}
}

func int64Ptr(v int64) *int64 { return &v }

func TestValidateAndNormalizePayload(t *testing.T) {
	validFlags := map[string]bool{
		"blasphemy":  true,
		"magic":      true,
		"temptation": true,
		"shocking":   true,
	}
	validEx := map[string]bool{
		"no_music":     true,
		"no_profanity": true,
	}

	t.Run("normalizes_valid_payload_and_defaults_manual_source", func(t *testing.T) {
		in := SubmissionPayload{
			MediaType:   "  ANIME ",
			TitleCKB:    "  کوردستان ",
			TitleEN:     "  ",
			Aliases:     []string{" Kurd ", "", "Kurd", "Kurdistan"},
			Genres:      []string{" Drama ", " ", "Drama"},
			ReleaseYear: 2024,
			LengthLabel: " 12 eps ",
			PosterURL:   " https://cdn.example/p.jpg ",
			Flags:       map[string]catalog.FlagEntry{"magic": {Level: 1, Note: "brief"}},
			Exceptions:  map[string]bool{"no_music": true},
		}
		got, err := normalizeAndValidatePayload(in, validFlags, validEx)
		if err != nil {
			t.Fatalf("unexpected validation error: %v", err)
		}
		if got.MediaType != "anime" {
			t.Fatalf("MediaType = %q, want anime", got.MediaType)
		}
		if got.ExternalSource != "manual" {
			t.Fatalf("ExternalSource = %q, want manual", got.ExternalSource)
		}
		if got.TitleCKB != "کوردستان" || got.LengthLabel != "12 eps" || got.PosterURL != "https://cdn.example/p.jpg" {
			t.Fatalf("trimmed fields mismatch: %+v", got)
		}
		if len(got.Aliases) != 2 || got.Aliases[0] != "Kurd" || got.Aliases[1] != "Kurdistan" {
			t.Fatalf("Aliases = %#v, want deduplicated trimmed list", got.Aliases)
		}
		if len(got.Genres) != 1 || got.Genres[0] != "Drama" {
			t.Fatalf("Genres = %#v, want [Drama]", got.Genres)
		}
	})

	t.Run("accepts_all_media_types_and_single_title_variants", func(t *testing.T) {
		mediaTypes := []string{"anime", "manga", "movie", "series", "game", "book"}
		titles := []SubmissionPayload{
			{TitleCKB: "تایتڵ"},
			{TitleKMR: "Sernav"},
			{TitleEN: "Title"},
			{TitleAR: "عنوان"},
			{TitleJA: "タイトル"},
			{TitleRomaji: "Taitoru"},
		}
		for i, mt := range mediaTypes {
			p := titles[i]
			p.MediaType = mt
			p.ExternalSource = "anilist"
			p.ExternalID = "123"
			if _, err := normalizeAndValidatePayload(p, validFlags, validEx); err != nil {
				t.Fatalf("media_type %q failed validation: %v", mt, err)
			}
		}
	})

	t.Run("rejects_empty_title", func(t *testing.T) {
		_, err := normalizeAndValidatePayload(SubmissionPayload{
			MediaType: "anime",
			TitleEN:   "   \t\n  ",
		}, validFlags, validEx)
		if err == nil {
			t.Fatal("expected error for empty title")
		}
	})

	t.Run("rejects_invalid_media_type", func(t *testing.T) {
		for _, mt := range []string{"", "podcast", "comic", "video"} {
			_, err := normalizeAndValidatePayload(SubmissionPayload{
				MediaType: mt,
				TitleEN:   "Valid",
			}, validFlags, validEx)
			if err == nil {
				t.Fatalf("expected error for media_type %q", mt)
			}
		}
	})

	t.Run("rejects_invalid_external_source_or_missing_external_id", func(t *testing.T) {
		if _, err := normalizeAndValidatePayload(SubmissionPayload{
			MediaType:      "movie",
			ExternalSource: "imdb",
			ExternalID:     "tt123",
			TitleEN:        "Valid",
		}, validFlags, validEx); err == nil {
			t.Fatal("expected error for invalid external_source")
		}

		if _, err := normalizeAndValidatePayload(SubmissionPayload{
			MediaType:      "anime",
			ExternalSource: "anilist",
			ExternalID:     "   ",
			TitleEN:        "Valid",
		}, validFlags, validEx); err == nil {
			t.Fatal("expected error for non-manual external_source with empty external_id")
		}
	})

	t.Run("rejects_invalid_target_id_and_negative_year", func(t *testing.T) {
		if _, err := normalizeAndValidatePayload(SubmissionPayload{
			TargetWorkID: int64Ptr(0),
			MediaType:    "book",
			TitleEN:      "Book",
		}, validFlags, validEx); err == nil {
			t.Fatal("expected error for non-positive target_work_id")
		}
		if _, err := normalizeAndValidatePayload(SubmissionPayload{
			MediaType:   "book",
			TitleEN:     "Book",
			ReleaseYear: -10,
		}, validFlags, validEx); err == nil {
			t.Fatal("expected error for negative release_year")
		}
	})

	t.Run("rejects_invalid_flag_key_level_or_note", func(t *testing.T) {
		cases := []map[string]catalog.FlagEntry{
			{"unknown_key": {Level: 1}},
			{"no_music": {Level: 1}}, // exception key must not be valid in Flags
			{"magic": {Level: -1}},
			{"magic": {Level: 4}},
			{"magic": {Level: 1, Note: strings.Repeat("ک", catalog.MaxNoteRunes+1)}},
		}
		for _, fl := range cases {
			_, err := normalizeAndValidatePayload(SubmissionPayload{
				MediaType: "anime",
				TitleEN:   "Test",
				Flags:     fl,
			}, validFlags, validEx)
			if !errors.Is(err, catalog.ErrInvalidFlag) {
				t.Fatalf("expected catalog.ErrInvalidFlag for %+v, got %v", fl, err)
			}
		}
	})

	t.Run("rejects_invalid_exception_key", func(t *testing.T) {
		for _, ex := range []map[string]bool{
			{"unknown_ex": true},
			{"magic": true}, // content flag key must not be valid in Exceptions
		} {
			_, err := normalizeAndValidatePayload(SubmissionPayload{
				MediaType:  "anime",
				TitleEN:    "Test",
				Exceptions: ex,
			}, validFlags, validEx)
			if !errors.Is(err, catalog.ErrInvalidException) {
				t.Fatalf("expected catalog.ErrInvalidException for %+v, got %v", ex, err)
			}
		}
	})
}

func TestMergeApproveOverrides(t *testing.T) {
	base := SubmissionPayload{
		MediaType:   "anime",
		TitleCKB:    "تایتڵی یەکەم",
		TitleKMR:    "Sernavê Yekem",
		TitleEN:     "Original Title",
		TitleAR:     "العنوان الأصلي",
		SynopsisCKB: "کورتەی یەکەم",
		Flags: map[string]catalog.FlagEntry{
			"magic": {Level: 2, Note: "witchcraft"},
		},
		Exceptions: map[string]bool{
			"no_music": true,
		},
	}

	t.Run("empty_overrides_preserve_submission_values", func(t *testing.T) {
		merged := mergeApproveOverrides(base, ApproveOverrides{})
		if merged.TitleEN != "Original Title" || merged.TitleCKB != "تایتڵی یەکەم" || merged.SynopsisCKB != "کورتەی یەکەم" {
			t.Fatalf("unexpected merged strings: %+v", merged)
		}
		if merged.Flags["magic"].Level != 2 || !merged.Exceptions["no_music"] {
			t.Fatalf("unexpected merged maps: flags=%+v ex=%+v", merged.Flags, merged.Exceptions)
		}
	})

	t.Run("non_empty_strings_and_non_nil_maps_override_submission", func(t *testing.T) {
		ov := ApproveOverrides{
			TitleCKB:    "  تایتڵی نوێ ",
			TitleEN:     " Edited Title ",
			SynopsisCKB: " کورتەی نوێ ",
			Flags:       map[string]catalog.FlagEntry{}, // explicit empty map clears flags
			Exceptions:  map[string]bool{"no_profanity": true},
		}
		merged := mergeApproveOverrides(base, ov)
		if merged.TitleCKB != "تایتڵی نوێ" || merged.TitleEN != "Edited Title" || merged.TitleKMR != "Sernavê Yekem" || merged.SynopsisCKB != "کورتەی نوێ" {
			t.Fatalf("unexpected merged fields: %+v", merged)
		}
		if len(merged.Flags) != 0 {
			t.Fatalf("expected explicit empty Flags override to clear flags, got %+v", merged.Flags)
		}
		if merged.Exceptions["no_music"] || !merged.Exceptions["no_profanity"] {
			t.Fatalf("expected Exceptions override to replace base exceptions, got %+v", merged.Exceptions)
		}
	})
}

func TestResolveReportValidationOffline(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects_invalid_statuses_before_querying_db", func(t *testing.T) {
		fdb := &fakeDB{}
		repo := &Repo{db: fdb}
		for _, st := range []string{"", "pending", "approved", "rejected", "invalid"} {
			if err := repo.ResolveReport(ctx, 1, 2, st); !errors.Is(err, ErrInvalidReport) {
				t.Fatalf("ResolveReport(status=%q) = %v, want ErrInvalidReport", st, err)
			}
		}
		if len(fdb.calls) != 0 {
			t.Fatalf("expected zero DB calls on invalid status, got %d", len(fdb.calls))
		}
	})

	t.Run("accepts_resolved_and_dismissed_and_maps_missing_or_not_pending", func(t *testing.T) {
		fdb := &fakeDB{
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("UPDATE 1"),
				pgconn.NewCommandTag("UPDATE 0"),
				pgconn.NewCommandTag("UPDATE 0"),
			},
			rowResults: []pgx.Row{
				fakeRow{values: []any{true}},  // report exists -> ErrNotPending
				fakeRow{values: []any{false}}, // report missing -> ErrNotFound
			},
		}
		repo := &Repo{db: fdb}

		if err := repo.ResolveReport(ctx, 10, 99, " Resolved "); err != nil {
			t.Fatalf("ResolveReport failed: %v", err)
		}
		if fdb.calls[0].args[1] != "resolved" {
			t.Fatalf("expected normalized status 'resolved', got %#v", fdb.calls[0].args[1])
		}
		if err := repo.ResolveReport(ctx, 10, 99, "dismissed"); !errors.Is(err, ErrNotPending) {
			t.Fatalf("expected ErrNotPending, got %v", err)
		}
		if err := repo.ResolveReport(ctx, 999, 99, "dismissed"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})
}

func TestRepoOfflineWithFakeDB(t *testing.T) {
	ctx := context.Background()

	t.Run("nil_repo_errors_cleanly", func(t *testing.T) {
		r := NewRepo(nil)
		if _, err := r.CreateSubmission(ctx, nil, "", SubmissionPayload{MediaType: "anime", TitleEN: "X"}); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.ListPendingSubmissions(ctx, 10); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.GetSubmission(ctx, 1); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, _, _, err := r.ApproveSubmission(ctx, 1, 1, ApproveOverrides{}); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if err := r.RejectSubmission(ctx, 1, 1, "no"); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.CreateReport(ctx, 1, nil, "", "wrong", nil); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.ListPendingReports(ctx, 10); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if err := r.ResolveReport(ctx, 1, 1, "resolved"); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.ListLeaderboard(ctx, 10); err == nil {
			t.Fatal("expected error for nil pool")
		}
		if _, err := r.GetHelperProfile(ctx, "sara"); err == nil {
			t.Fatal("expected error for nil pool")
		}
	})

	t.Run("create_submission_rejects_duplicate_external_work", func(t *testing.T) {
		fdb := &fakeDB{
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			rowResults: []pgx.Row{
				fakeRow{values: []any{true}}, // duplicate external work exists
			},
		}
		repo := &Repo{db: fdb}

		_, err := repo.CreateSubmission(ctx, nil, "ip1", SubmissionPayload{
			MediaType:      "anime",
			ExternalSource: "anilist",
			ExternalID:     "16498",
			TitleEN:        "Attack on Titan",
		})
		if !errors.Is(err, ErrDuplicateExternalWork) {
			t.Fatalf("expected ErrDuplicateExternalWork, got %v", err)
		}
	})

	t.Run("create_submission_manual_skips_external_duplicate_check", func(t *testing.T) {
		fdb := &fakeDB{
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			rowResults: []pgx.Row{
				fakeRow{values: []any{int64(77)}},
			},
		}
		repo := &Repo{db: fdb}

		id, err := repo.CreateSubmission(ctx, int64Ptr(5), "ip1", SubmissionPayload{
			MediaType: "book",
			TitleCKB:  "پەرتووک",
			Flags:     map[string]catalog.FlagEntry{"temptation": {Level: 1}},
		})
		if err != nil {
			t.Fatalf("CreateSubmission(manual) failed: %v", err)
		}
		if id != 77 {
			t.Fatalf("got submission id %d, want 77", id)
		}
	})

	t.Run("approve_submission_rejects_featured_on_level_2_plus_and_rolls_back", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			MediaType: "anime",
			TitleEN:   "Attack on Titan",
			PosterURL: "https://cdn.example/aot.jpg",
			Flags:     map[string]catalog.FlagEntry{"shocking": {Level: 3}},
		})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{(*int64)(nil), int64Ptr(9), payloadBytes, "pending"}},
			},
			queryRows: []pgx.Rows{standardGuideFlagRows()},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		_, _, _, err := repo.ApproveSubmission(ctx, 12, 1, ApproveOverrides{IsFeatured: true})
		if !errors.Is(err, catalog.ErrFeaturedLevelTooHigh) {
			t.Fatalf("expected catalog.ErrFeaturedLevelTooHigh, got %v", err)
		}
		if ftx.committed || !ftx.rolledBack {
			t.Fatalf("expected rollback without commit: committed=%v rolledBack=%v", ftx.committed, ftx.rolledBack)
		}
	})

	t.Run("approve_submission_new_work_with_helper_credits_and_computes_max_level_and_blob", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			MediaType:      "anime",
			ExternalSource: "anilist",
			ExternalID:     "101",
			TitleCKB:       "کوردستان",
			TitleEN:        "Dawn Tale",
			Aliases:        []string{"DT"},
			PosterURL:      "https://cdn.example/dawn.jpg",
			Flags:          map[string]catalog.FlagEntry{"magic": {Level: 2}},
			Exceptions:     map[string]bool{"no_music": true},
		})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{(*int64)(nil), int64Ptr(7), payloadBytes, "pending"}},
				fakeRow{values: []any{int64(42)}}, // INSERT INTO works RETURNING id
			},
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("UPDATE 1"),   // UPDATE works SET slug
				pgconn.NewCommandTag("INSERT 0 1"), // INSERT work_helpers
				pgconn.NewCommandTag("UPDATE 1"),   // UPDATE users approved_count
				pgconn.NewCommandTag("UPDATE 1"),   // UPDATE submissions status='approved'
			},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		// Admin downgrades flag from level 2 -> level 1 and marks featured!
		workID, slug, posterURL, err := repo.ApproveSubmission(ctx, 55, 1, ApproveOverrides{
			Flags:         map[string]catalog.FlagEntry{"temptation": {Level: 1}},
			IsFeatured:    true,
			FeaturedOrder: 3,
			KurdolphinURL: "https://kurdolphin.example/dawn",
			AdminNote:     "verified mild",
		})
		if err != nil {
			t.Fatalf("ApproveSubmission failed: %v", err)
		}
		if workID != 42 || slug != "dawn-tale-42" || posterURL != "https://cdn.example/dawn.jpg" {
			t.Fatalf("unexpected return: workID=%d slug=%q posterURL=%q", workID, slug, posterURL)
		}
		if !ftx.committed {
			t.Fatal("expected transaction commit")
		}

		// Verify INSERT works args include recomputed search_blob and max_level=1.
		var foundBlob, foundMaxLevel, foundHelperInsert, foundUserInc bool
		expectedBlob := search.BuildBlob("کوردستان", "Dawn Tale", "DT")
		for _, c := range ftx.calls {
			if strings.Contains(c.sql, "INSERT INTO works") {
				for _, a := range c.args {
					if s, ok := a.(string); ok && s == expectedBlob {
						foundBlob = true
					}
					if ml, ok := a.(int16); ok && ml == 1 {
						foundMaxLevel = true
					}
				}
			}
			if strings.Contains(c.sql, "INSERT INTO work_helpers") {
				foundHelperInsert = true
			}
			if strings.Contains(c.sql, "approved_count = approved_count + 1") {
				foundUserInc = true
			}
		}
		if !foundBlob || !foundMaxLevel || !foundHelperInsert || !foundUserInc {
			t.Fatalf("missing expected tx queries: blob=%v maxLevel=%v helper=%v inc=%v", foundBlob, foundMaxLevel, foundHelperInsert, foundUserInc)
		}
	})

	t.Run("approve_submission_anonymous_never_credits_helpers_or_users", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			MediaType: "movie",
			TitleEN:   "Anon Movie",
		})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{(*int64)(nil), (*int64)(nil), payloadBytes, "pending"}},
				fakeRow{values: []any{int64(88)}},
			},
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("UPDATE 1"), // UPDATE slug
				pgconn.NewCommandTag("UPDATE 1"), // UPDATE submission
			},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		workID, slug, _, err := repo.ApproveSubmission(ctx, 10, 1, ApproveOverrides{})
		if err != nil {
			t.Fatalf("ApproveSubmission(anonymous) failed: %v", err)
		}
		if workID != 88 || slug != "anon-movie-88" {
			t.Fatalf("unexpected workID/slug: %d %q", workID, slug)
		}
		for _, c := range ftx.calls {
			if strings.Contains(c.sql, "work_helpers") || strings.Contains(c.sql, "approved_count") {
				t.Fatalf("anonymous approval must not touch work_helpers or approved_count: %s", c.sql)
			}
		}
	})

	t.Run("approve_submission_non_pending_returns_ErrNotPending", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{MediaType: "movie", TitleEN: "Done"})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{(*int64)(nil), int64Ptr(1), payloadBytes, "approved"}},
			},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		_, _, _, err := repo.ApproveSubmission(ctx, 10, 1, ApproveOverrides{})
		if !errors.Is(err, ErrNotPending) {
			t.Fatalf("expected ErrNotPending, got %v", err)
		}
		if ftx.committed || !ftx.rolledBack {
			t.Fatal("expected rollback on non-pending submission")
		}
	})

	t.Run("approve_submission_maps_23505_external_unique_to_ErrDuplicateExternalWork", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			MediaType:      "movie",
			ExternalSource: "tmdb",
			ExternalID:     "550",
			TitleEN:        "Fight Club",
		})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{(*int64)(nil), (*int64)(nil), payloadBytes, "pending"}},
				fakeRow{err: &pgconn.PgError{Code: "23505", ConstraintName: "idx_works_external_unique"}},
			},
			queryRows: []pgx.Rows{standardGuideFlagRows()},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		_, _, _, err := repo.ApproveSubmission(ctx, 10, 1, ApproveOverrides{})
		if !errors.Is(err, ErrDuplicateExternalWork) {
			t.Fatalf("expected ErrDuplicateExternalWork on 23505, got %v", err)
		}
	})

	t.Run("create_report_validates_reason_and_suggested_flags", func(t *testing.T) {
		fdb := &fakeDB{
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			rowResults: []pgx.Row{
				fakeRow{values: []any{true}},     // work exists
				fakeRow{values: []any{int64(9)}}, // report id
			},
		}
		repo := &Repo{db: fdb}

		if _, err := repo.CreateReport(ctx, 1, nil, "ip", "   ", nil); !errors.Is(err, ErrInvalidReport) {
			t.Fatalf("expected ErrInvalidReport for empty reason, got %v", err)
		}
		if _, err := repo.CreateReport(ctx, 1, nil, "ip", "wrong rating", map[string]catalog.FlagEntry{"bad": {Level: 1}}); !errors.Is(err, catalog.ErrInvalidFlag) {
			// Need flag rows for CreateReport validation
			t.Fatalf("expected catalog.ErrInvalidFlag, got %v", err)
		}

		// Reset queryRows/rowResults for successful create report
		fdb.queryRows = []pgx.Rows{standardGuideFlagRows()}
		fdb.rowResults = []pgx.Row{
			fakeRow{values: []any{true}},
			fakeRow{values: []any{int64(9)}},
		}
		rid, err := repo.CreateReport(ctx, 1, int64Ptr(3), "ip", "Missed scene in ep 4", map[string]catalog.FlagEntry{
			"nudity": {Level: 2, Note: "ep 4"},
		})
		if err != nil {
			t.Fatalf("CreateReport failed: %v", err)
		}
		if rid != 9 {
			t.Fatalf("got report id %d, want 9", rid)
		}
	})

	t.Run("list_pending_reports_handles_null_suggested_flags", func(t *testing.T) {
		now := time.Now().UTC()
		fdb := &fakeDB{
			queryRows: []pgx.Rows{
				&fakeRows{rows: [][]any{
					{int64(4), int64(42), "dawn-42", "Dawn", (*int64)(nil), "", "Needs review", nil, "pending", now},
				}},
			},
		}
		repo := &Repo{db: fdb}

		reports, err := repo.ListPendingReports(ctx, 20)
		if err != nil {
			t.Fatalf("ListPendingReports failed: %v", err)
		}
		if len(reports) != 1 || reports[0].WorkSlug != "dawn-42" || reports[0].SuggestedFlags == nil || len(reports[0].SuggestedFlags) != 0 {
			t.Fatalf("unexpected reports: %+v", reports)
		}
	})

	t.Run("approve_submission_edit_work_preserves_slug_and_credits_edit", func(t *testing.T) {
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			TargetWorkID: int64Ptr(42),
			MediaType:    "anime",
			TitleEN:      "Attack on Titan Updated",
			PosterURL:    "https://cdn.example/aot2.jpg",
			Flags:        map[string]catalog.FlagEntry{"shocking": {Level: 3, Note: "updated"}},
		})
		ftx := &fakeTx{
			rowResults: []pgx.Row{
				fakeRow{values: []any{int64Ptr(42), int64Ptr(7), payloadBytes, "pending"}},
				fakeRow{values: []any{"attack-on-titan-42"}}, // UPDATE works ... RETURNING slug
			},
			queryRows: []pgx.Rows{standardGuideFlagRows()},
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("INSERT 0 1"), // work_helpers edit
				pgconn.NewCommandTag("UPDATE 1"),   // users.approved_count
				pgconn.NewCommandTag("UPDATE 1"),   // submissions approved
			},
		}
		fdb := &fakeDB{tx: ftx}
		repo := &Repo{db: fdb}

		workID, slug, posterURL, err := repo.ApproveSubmission(ctx, 15, 1, ApproveOverrides{})
		if err != nil {
			t.Fatalf("ApproveSubmission(edit) failed: %v", err)
		}
		if workID != 42 || slug != "attack-on-titan-42" || posterURL != "https://cdn.example/aot2.jpg" {
			t.Fatalf("unexpected edit return: workID=%d slug=%q posterURL=%q", workID, slug, posterURL)
		}

		var sawUpdateWorks, sawEditCredit bool
		for _, c := range ftx.calls {
			if strings.Contains(c.sql, "UPDATE works") && strings.Contains(c.sql, "guide_version = guide_version + 1") {
				sawUpdateWorks = true
			}
			if strings.Contains(c.sql, "INSERT INTO work_helpers") {
				for _, a := range c.args {
					if a == "edit" {
						sawEditCredit = true
					}
				}
			}
		}
		if !sawUpdateWorks || !sawEditCredit {
			t.Fatalf("expected UPDATE works and edit credit: update=%v editCredit=%v", sawUpdateWorks, sawEditCredit)
		}
	})

	t.Run("create_submission_target_work_checks_existence", func(t *testing.T) {
		fdb := &fakeDB{
			queryRows: []pgx.Rows{standardGuideFlagRows(), standardGuideFlagRows()},
			rowResults: []pgx.Row{
				fakeRow{values: []any{false}}, // missing target work
				fakeRow{values: []any{true}},  // existing target work
				fakeRow{values: []any{int64(99)}},
			},
		}
		repo := &Repo{db: fdb}

		_, err := repo.CreateSubmission(ctx, nil, "ip", SubmissionPayload{
			TargetWorkID:   int64Ptr(404),
			MediaType:      "movie",
			ExternalSource: "tmdb",
			ExternalID:     "550",
			TitleEN:        "Edit Missing",
		})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for missing target work, got %v", err)
		}

		id, err := repo.CreateSubmission(ctx, int64Ptr(5), "ip", SubmissionPayload{
			TargetWorkID:   int64Ptr(42),
			MediaType:      "movie",
			ExternalSource: "tmdb",
			ExternalID:     "550",
			TitleEN:        "Edit Existing",
		})
		if err != nil || id != 99 {
			t.Fatalf("expected edit submission id=99, got id=%d err=%v", id, err)
		}
	})

	t.Run("reject_submission_transitions_and_maps_missing_or_not_pending", func(t *testing.T) {
		fdb := &fakeDB{
			execTags: []pgconn.CommandTag{
				pgconn.NewCommandTag("UPDATE 1"),
				pgconn.NewCommandTag("UPDATE 0"),
				pgconn.NewCommandTag("UPDATE 0"),
			},
			rowResults: []pgx.Row{
				fakeRow{values: []any{true}},  // exists -> ErrNotPending
				fakeRow{values: []any{false}}, // missing -> ErrNotFound
			},
		}
		repo := &Repo{db: fdb}

		if err := repo.RejectSubmission(ctx, 10, 1, "  bad data "); err != nil {
			t.Fatalf("RejectSubmission failed: %v", err)
		}
		if fdb.calls[0].args[1] != "bad data" {
			t.Fatalf("expected trimmed note, got %#v", fdb.calls[0].args[1])
		}
		if err := repo.RejectSubmission(ctx, 10, 1, "dup"); !errors.Is(err, ErrNotPending) {
			t.Fatalf("expected ErrNotPending, got %v", err)
		}
		if err := repo.RejectSubmission(ctx, 999, 1, "missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("list_pending_submissions_and_get_submission_offline", func(t *testing.T) {
		now := time.Now().UTC()
		payloadBytes, _ := json.Marshal(SubmissionPayload{
			MediaType: "anime",
			TitleEN:   "Queued Anime",
		})
		fdb := &fakeDB{
			queryRows: []pgx.Rows{
				&fakeRows{rows: [][]any{
					{int64(7), int64Ptr(42), int64Ptr(3), "Sara K.", payloadBytes, "pending", "", now},
				}},
			},
			rowResults: []pgx.Row{
				fakeRow{values: []any{int64(7), (*int64)(nil), (*int64)(nil), "", payloadBytes, "pending", "", now}},
				fakeRow{err: pgx.ErrNoRows},
			},
		}
		repo := &Repo{db: fdb}

		subs, err := repo.ListPendingSubmissions(ctx, 0)
		if err != nil {
			t.Fatalf("ListPendingSubmissions failed: %v", err)
		}
		if len(subs) != 1 || subs[0].SubmitterName != "Sara K." || subs[0].Payload.TargetWorkID == nil || *subs[0].Payload.TargetWorkID != 42 || subs[0].Payload.Flags == nil || subs[0].Payload.Exceptions == nil {
			t.Fatalf("unexpected pending submission: %+v", subs)
		}

		sub, err := repo.GetSubmission(ctx, 7)
		if err != nil || sub.ID != 7 || sub.Payload.TitleEN != "Queued Anime" {
			t.Fatalf("unexpected GetSubmission result: sub=%+v err=%v", sub, err)
		}
		if _, err := repo.GetSubmission(ctx, 999); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for missing submission, got %v", err)
		}
	})

	t.Run("create_report_missing_work_returns_ErrNotFound", func(t *testing.T) {
		fdb := &fakeDB{
			rowResults: []pgx.Row{fakeRow{values: []any{false}}},
		}
		repo := &Repo{db: fdb}

		if _, err := repo.CreateReport(ctx, 999, nil, "ip", "wrong rating", nil); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("list_leaderboard_and_get_helper_profile_offline", func(t *testing.T) {
		now := time.Now().UTC()
		fdb := &fakeDB{
			queryRows: []pgx.Rows{
				&fakeRows{rows: [][]any{
					{int64(2), "sara", "Sara K.", "Reviewer", 15},
					{int64(5), "aram", "Aram", "", 4},
				}},
				&fakeRows{rows: [][]any{
					{
						int64(42), "clean-42", "anime", "manual", "",
						"پاک", "", "Clean Dawn", "", "", "",
						[]string{}, "", "", "",
						[]string{"Drama"}, 2024, "12 eps", "/posters/42.jpg",
						[]byte(`{}`), []byte(`{"no_music":true}`),
						int16(0), true, 1, "https://kurdolphin.example/42", 1, "approved", now, now,
					},
				}},
			},
			rowResults: []pgx.Row{
				fakeRow{values: []any{int64(2), "sara", "Sara K.", "Reviewer", 15}},
				fakeRow{err: pgx.ErrNoRows},
			},
		}
		repo := &Repo{db: fdb}

		board, err := repo.ListLeaderboard(ctx, 0)
		if err != nil || len(board) != 2 || board[0].Username != "sara" || board[0].ApprovedCount != 15 {
			t.Fatalf("unexpected leaderboard: board=%+v err=%v", board, err)
		}
		if !strings.Contains(fdb.calls[0].sql, "approved_count > 0") {
			t.Fatalf("leaderboard SQL should filter approved_count > 0: %s", fdb.calls[0].sql)
		}

		profile, err := repo.GetHelperProfile(ctx, " Sara ")
		if err != nil {
			t.Fatalf("GetHelperProfile failed: %v", err)
		}
		if profile.UserID != 2 || len(profile.Works) != 1 || !profile.Works[0].Exceptions["no_music"] {
			t.Fatalf("unexpected profile: %+v", profile)
		}

		if _, err := repo.GetHelperProfile(ctx, "unknown"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for missing helper, got %v", err)
		}
		if _, err := repo.GetHelperProfile(ctx, "   "); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for empty username, got %v", err)
		}
	})

	t.Run("pick_slug_title_prefers_latin_before_non_latin_fallback", func(t *testing.T) {
		p := SubmissionPayload{
			TitleCKB:    "کوردستان",
			TitleRomaji: "Shingeki no Kyojin",
		}
		if got := catalog.GenerateSlug(pickSlugTitle(p), 42); got != "shingeki-no-kyojin-42" {
			t.Fatalf("got slug %q, want shingeki-no-kyojin-42", got)
		}
		pSoraniOnly := SubmissionPayload{TitleCKB: "کوردستان"}
		if got := catalog.GenerateSlug(pickSlugTitle(pSoraniOnly), 42); got != "work-42" {
			t.Fatalf("got slug %q, want work-42", got)
		}
	})
}

func TestModerationRepoPostgresLifecycle(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping moderation Postgres integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	repo := NewRepo(pool)
	suffix := fmt.Sprintf("mod_%d", time.Now().UnixNano())

	var adminID, helper1ID, helper2ID, zeroHelperID int64
	insertUser := func(name, role string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (username, display_name, email, bio, password_hash, role)
			VALUES ($1, $2, $3, $4, 'hash', $5)
			RETURNING id
		`, name, "Display "+name, name+"@example.com", "Bio "+name, role).Scan(&id); err != nil {
			t.Fatalf("inserting user %s: %v", name, err)
		}
		return id
	}

	adminID = insertUser(suffix+"_admin", "admin")
	helper1ID = insertUser(suffix+"_h1", "helper")
	helper2ID = insertUser(suffix+"_h2", "helper")
	zeroHelperID = insertUser(suffix+"_h0", "helper")

	var createdWorkIDs []int64
	var createdSubmissionIDs []int64
	var createdReportIDs []int64

	t.Cleanup(func() {
		bg := context.Background()
		if len(createdReportIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM reports WHERE id = ANY($1)`, createdReportIDs)
		}
		if len(createdSubmissionIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM submissions WHERE id = ANY($1)`, createdSubmissionIDs)
		}
		if len(createdWorkIDs) > 0 {
			_, _ = pool.Exec(bg, `DELETE FROM works WHERE id = ANY($1)`, createdWorkIDs)
		}
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id IN ($1, $2, $3, $4)`, adminID, helper1ID, helper2ID, zeroHelperID)
	})

	// 1. Validation checks against live seeded guide_flags.
	if _, err := repo.CreateSubmission(ctx, nil, "ip", SubmissionPayload{
		MediaType: "anime",
		TitleEN:   "   ",
	}); err == nil {
		t.Fatal("expected CreateSubmission to reject empty title")
	}
	if _, err := repo.CreateSubmission(ctx, nil, "ip", SubmissionPayload{
		MediaType: "podcast",
		TitleEN:   "Bad Media",
	}); err == nil {
		t.Fatal("expected CreateSubmission to reject invalid media_type")
	}
	if _, err := repo.CreateSubmission(ctx, nil, "ip", SubmissionPayload{
		MediaType: "anime",
		TitleEN:   "Bad Flag",
		Flags:     map[string]catalog.FlagEntry{"nonexistent_flag": {Level: 1}},
	}); !errors.Is(err, catalog.ErrInvalidFlag) {
		t.Fatalf("expected catalog.ErrInvalidFlag, got %v", err)
	}
	if _, err := repo.CreateSubmission(ctx, nil, "ip", SubmissionPayload{
		MediaType:  "anime",
		TitleEN:    "Bad Exception",
		Exceptions: map[string]bool{"nonexistent_ex": true},
	}); !errors.Is(err, catalog.ErrInvalidException) {
		t.Fatalf("expected catalog.ErrInvalidException, got %v", err)
	}

	// 2. Anonymous submission -> ApproveSubmission with featured override -> zero helper credits!
	anonSubID, err := repo.CreateSubmission(ctx, nil, "anon_hash", SubmissionPayload{
		MediaType:      "movie",
		ExternalSource: "tmdb",
		ExternalID:     suffix + "_550",
		TitleEN:        "Clean Light",
		TitleCKB:       "ڕووناکی پاک",
		Aliases:        []string{"Pure Light"},
		Genres:         []string{"Family"},
		ReleaseYear:    2022,
		LengthLabel:    "95 min",
		PosterURL:      "https://example.com/clean.jpg",
		Flags:          map[string]catalog.FlagEntry{"temptation": {Level: 1, Note: "mild"}},
		Exceptions:     map[string]bool{"no_music": true},
	})
	if err != nil {
		t.Fatalf("CreateSubmission(anon) failed: %v", err)
	}
	createdSubmissionIDs = append(createdSubmissionIDs, anonSubID)

	pendingSubs, err := repo.ListPendingSubmissions(ctx, 50)
	if err != nil {
		t.Fatalf("ListPendingSubmissions failed: %v", err)
	}
	var foundAnon bool
	for _, s := range pendingSubs {
		if s.ID == anonSubID {
			foundAnon = true
			if s.SubmitterName != "" {
				t.Fatalf("expected empty SubmitterName for anonymous submission, got %q", s.SubmitterName)
			}
		}
	}
	if !foundAnon {
		t.Fatal("expected anonymous submission in ListPendingSubmissions")
	}

	anonWorkID, anonSlug, anonPosterURL, err := repo.ApproveSubmission(ctx, anonSubID, adminID, ApproveOverrides{
		TitleEN:       "Clean Light Edited",
		IsFeatured:    true,
		FeaturedOrder: 1,
		KurdolphinURL: "https://kurdolphin.example/clean-light",
		AdminNote:     "looks good",
	})
	if err != nil {
		t.Fatalf("ApproveSubmission(anon) failed: %v", err)
	}
	createdWorkIDs = append(createdWorkIDs, anonWorkID)
	if anonPosterURL != "https://example.com/clean.jpg" {
		t.Fatalf("unexpected posterURL %q", anonPosterURL)
	}
	if !strings.HasPrefix(anonSlug, "clean-light-edited-") {
		t.Fatalf("unexpected slug %q", anonSlug)
	}

	var helperRows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM work_helpers WHERE work_id = $1`, anonWorkID).Scan(&helperRows); err != nil {
		t.Fatalf("counting work_helpers: %v", err)
	}
	if helperRows != 0 {
		t.Fatalf("anonymous approval must create 0 work_helpers rows, got %d", helperRows)
	}

	// 3. Double-approval returns ErrNotPending.
	if _, _, _, err := repo.ApproveSubmission(ctx, anonSubID, adminID, ApproveOverrides{}); !errors.Is(err, ErrNotPending) {
		t.Fatalf("expected ErrNotPending on double approval, got %v", err)
	}

	// 4. Duplicate (external_source, external_id) rejected with ErrDuplicateExternalWork.
	if _, err := repo.CreateSubmission(ctx, &helper1ID, "h1_hash", SubmissionPayload{
		MediaType:      "movie",
		ExternalSource: "tmdb",
		ExternalID:     suffix + "_550",
		TitleEN:        "Duplicate Work",
	}); !errors.Is(err, ErrDuplicateExternalWork) {
		t.Fatalf("expected ErrDuplicateExternalWork, got %v", err)
	}

	// 5. Helper submission Level 3 -> featured refused -> non-featured succeeds and credits helper1!
	h1SubID, err := repo.CreateSubmission(ctx, &helper1ID, "h1_hash", SubmissionPayload{
		MediaType:   "anime",
		TitleCKB:    "شەڕی گەورە",
		TitleJA:     "進撃の巨人",
		TitleRomaji: "Shingeki no Kyojin",
		Flags:       map[string]catalog.FlagEntry{"shocking": {Level: 3, Note: "graphic gore"}},
	})
	if err != nil {
		t.Fatalf("CreateSubmission(h1) failed: %v", err)
	}
	createdSubmissionIDs = append(createdSubmissionIDs, h1SubID)

	if _, _, _, err := repo.ApproveSubmission(ctx, h1SubID, adminID, ApproveOverrides{IsFeatured: true}); !errors.Is(err, catalog.ErrFeaturedLevelTooHigh) {
		t.Fatalf("expected ErrFeaturedLevelTooHigh when featuring Level 3 work, got %v", err)
	}

	// Submission must remain pending after rollback!
	subStillPending, err := repo.GetSubmission(ctx, h1SubID)
	if err != nil {
		t.Fatalf("GetSubmission failed: %v", err)
	}
	if subStillPending.Status != "pending" {
		t.Fatalf("expected submission to remain pending after rollback, got %q", subStillPending.Status)
	}

	h1WorkID, h1Slug, _, err := repo.ApproveSubmission(ctx, h1SubID, adminID, ApproveOverrides{AdminNote: "approved L3"})
	if err != nil {
		t.Fatalf("ApproveSubmission(h1) failed: %v", err)
	}
	createdWorkIDs = append(createdWorkIDs, h1WorkID)

	var maxLvl int16
	if err := pool.QueryRow(ctx, `SELECT max_level FROM works WHERE id = $1`, h1WorkID).Scan(&maxLvl); err != nil {
		t.Fatalf("reading max_level: %v", err)
	}
	if maxLvl != 3 {
		t.Fatalf("want max_level=3, got %d", maxLvl)
	}

	// 6. Two edit submissions by helper2 on same work -> guide_version increments, work_helpers deduplicated, approved_count=2.
	for i := 1; i <= 2; i++ {
		editID, err := repo.CreateSubmission(ctx, &helper2ID, "h2_hash", SubmissionPayload{
			TargetWorkID: &h1WorkID,
			MediaType:    "anime",
			TitleCKB:     "شەڕی گەورە",
			TitleEN:      fmt.Sprintf("Attack on Titan Edit %d", i),
			Flags:        map[string]catalog.FlagEntry{"shocking": {Level: 3, Note: "updated note"}},
		})
		if err != nil {
			t.Fatalf("CreateSubmission(edit %d) failed: %v", i, err)
		}
		createdSubmissionIDs = append(createdSubmissionIDs, editID)

		updatedID, updatedSlug, _, err := repo.ApproveSubmission(ctx, editID, adminID, ApproveOverrides{})
		if err != nil {
			t.Fatalf("ApproveSubmission(edit %d) failed: %v", i, err)
		}
		if updatedID != h1WorkID || updatedSlug != h1Slug {
			t.Fatalf("edit approval changed id/slug: got (%d, %q), want (%d, %q)", updatedID, updatedSlug, h1WorkID, h1Slug)
		}
	}

	// 7. RejectSubmission flow.
	rejSubID, err := repo.CreateSubmission(ctx, &helper1ID, "h1_hash", SubmissionPayload{
		MediaType: "book",
		TitleEN:   "Spam Book",
	})
	if err != nil {
		t.Fatalf("CreateSubmission(reject) failed: %v", err)
	}
	createdSubmissionIDs = append(createdSubmissionIDs, rejSubID)

	if err := repo.RejectSubmission(ctx, rejSubID, adminID, "insufficient sources"); err != nil {
		t.Fatalf("RejectSubmission failed: %v", err)
	}
	if err := repo.RejectSubmission(ctx, rejSubID, adminID, "again"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("expected ErrNotPending on second reject, got %v", err)
	}

	// 8. Wrong-rating reports lifecycle.
	repID, err := repo.CreateReport(ctx, h1WorkID, &helper2ID, "h2_hash", "Missing magic flag", map[string]catalog.FlagEntry{
		"magic": {Level: 1, Note: "minor"},
	})
	if err != nil {
		t.Fatalf("CreateReport failed: %v", err)
	}
	createdReportIDs = append(createdReportIDs, repID)

	pendingReps, err := repo.ListPendingReports(ctx, 50)
	if err != nil {
		t.Fatalf("ListPendingReports failed: %v", err)
	}
	var foundRep bool
	for _, r := range pendingReps {
		if r.ID == repID {
			foundRep = true
			if r.WorkSlug != h1Slug || r.SuggestedFlags["magic"].Level != 1 {
				t.Fatalf("unexpected pending report payload: %+v", r)
			}
		}
	}
	if !foundRep {
		t.Fatal("expected created report in ListPendingReports")
	}

	if err := repo.ResolveReport(ctx, repID, adminID, "resolved"); err != nil {
		t.Fatalf("ResolveReport failed: %v", err)
	}
	if err := repo.ResolveReport(ctx, repID, adminID, "dismissed"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("expected ErrNotPending on double resolve, got %v", err)
	}

	// 9. Leaderboard & Helper Profile.
	board, err := repo.ListLeaderboard(ctx, 50)
	if err != nil {
		t.Fatalf("ListLeaderboard failed: %v", err)
	}
	var seenH1, seenH2, seenZero bool
	for _, h := range board {
		if h.UserID == helper1ID {
			seenH1 = true
			if h.ApprovedCount != 1 {
				t.Fatalf("helper1 ApprovedCount = %d, want 1", h.ApprovedCount)
			}
		}
		if h.UserID == helper2ID {
			seenH2 = true
			if h.ApprovedCount != 2 {
				t.Fatalf("helper2 ApprovedCount = %d, want 2", h.ApprovedCount)
			}
		}
		if h.UserID == zeroHelperID {
			seenZero = true
		}
	}
	if !seenH1 || !seenH2 || seenZero {
		t.Fatalf("leaderboard membership mismatch: h1=%v h2=%v zero=%v", seenH1, seenH2, seenZero)
	}

	profile, err := repo.GetHelperProfile(ctx, strings.ToUpper(suffix+"_h2"))
	if err != nil {
		t.Fatalf("GetHelperProfile failed: %v", err)
	}
	if profile.ApprovedCount != 2 || len(profile.Works) != 1 || profile.Works[0].ID != h1WorkID {
		t.Fatalf("unexpected helper2 profile (expected 1 deduplicated work): %+v", profile)
	}
	if _, err := repo.GetHelperProfile(ctx, suffix+"_missing_user"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing helper, got %v", err)
	}
}

func TestListRecentActivity(t *testing.T) {
	ctx := context.Background()

	t.Run("scans_merged_rows_in_order", func(t *testing.T) {
		fdb := &fakeDB{
			queryRows: []pgx.Rows{&fakeRows{rows: [][]any{
				{int64(11), "submission", "approved", "test-slug", "Test Work", "Admin", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)},
				{int64(7), "report", "dismissed", "", "", "", time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)},
			}}},
		}
		repo := &Repo{db: fdb}
		acts, err := repo.ListRecentActivity(ctx, 15)
		if err != nil {
			t.Fatalf("ListRecentActivity: %v", err)
		}
		if len(acts) != 2 {
			t.Fatalf("len = %d, want 2", len(acts))
		}
		a0 := acts[0]
		if a0.ID != 11 || a0.Kind != "submission" || a0.Action != "approved" ||
			a0.WorkSlug != "test-slug" || a0.WorkTitle != "Test Work" || a0.AdminName != "Admin" {
			t.Fatalf("row0 = %+v", a0)
		}
		a1 := acts[1]
		if a1.Kind != "report" || a1.Action != "dismissed" || a1.WorkSlug != "" || a1.AdminName != "" {
			t.Fatalf("row1 = %+v", a1)
		}
		if !a1.ReviewedAt.Equal(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)) {
			t.Fatalf("row1 time = %v", a1.ReviewedAt)
		}
	})

	t.Run("sql_shape_union_all_ordered_limited", func(t *testing.T) {
		fdb := &fakeDB{}
		repo := &Repo{db: fdb}
		if _, err := repo.ListRecentActivity(ctx, 15); err != nil {
			t.Fatalf("ListRecentActivity: %v", err)
		}
		if len(fdb.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(fdb.calls))
		}
		sql := strings.ToLower(fdb.calls[0].sql)
		for _, want := range []string{"union all", "order by reviewed_at desc", "limit $1", "reviewed_at is not null"} {
			if !strings.Contains(sql, want) {
				t.Fatalf("SQL missing %q:\n%s", want, fdb.calls[0].sql)
			}
		}
	})

	t.Run("clamps_limit", func(t *testing.T) {
		fdb := &fakeDB{}
		repo := &Repo{db: fdb}
		if _, err := repo.ListRecentActivity(ctx, 0); err != nil {
			t.Fatalf("ListRecentActivity: %v", err)
		}
		if got := fdb.calls[0].args[0].(int); got != defaultListLimit {
			t.Fatalf("limit arg = %d, want %d", got, defaultListLimit)
		}
	})
}

func TestCountApprovedRecent(t *testing.T) {
	ctx := context.Background()
	fdb := &fakeDB{rowResults: []pgx.Row{fakeRow{values: []any{int64(4)}}}}
	repo := &Repo{db: fdb}
	n, err := repo.CountApprovedRecent(ctx, 7)
	if err != nil {
		t.Fatalf("CountApprovedRecent: %v", err)
	}
	if n != 4 {
		t.Fatalf("n = %d, want 4", n)
	}
	sql := strings.ToLower(fdb.calls[0].sql)
	if !strings.Contains(sql, "status = 'approved'") || !strings.Contains(sql, "interval '1 day'") {
		t.Fatalf("SQL shape wrong:\n%s", fdb.calls[0].sql)
	}
	if got := fdb.calls[0].args[0].(int); got != 7 {
		t.Fatalf("days arg = %d, want 7", got)
	}
}

func TestCountPendingSubmissionsBefore(t *testing.T) {
	ctx := context.Background()
	fdb := &fakeDB{rowResults: []pgx.Row{fakeRow{values: []any{int64(2)}}}}
	repo := &Repo{db: fdb}
	at := time.Date(2026, 11, 29, 8, 30, 0, 0, time.UTC)
	n, err := repo.CountPendingSubmissionsBefore(ctx, at, 33)
	if err != nil {
		t.Fatalf("CountPendingSubmissionsBefore: %v", err)
	}
	if n != 2 {
		t.Fatalf("n = %d, want 2", n)
	}
	sql := strings.ToLower(fdb.calls[0].sql)
	if !strings.Contains(sql, "(created_at, id) < ($1, $2)") {
		t.Fatalf("SQL shape wrong:\n%s", fdb.calls[0].sql)
	}
	if len(fdb.calls[0].args) != 2 {
		t.Fatalf("args = %v, want 2", fdb.calls[0].args)
	}
}
