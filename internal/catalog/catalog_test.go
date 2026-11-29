package catalog_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"parezraw/internal/catalog"
	"parezraw/internal/db"
	"parezraw/internal/search"
)

func TestValidateFlags(t *testing.T) {
	validKeys := map[string]bool{
		"blasphemy": true,
		"magic":     true,
		"sex":       true,
		"inactive":  false,
	}

	t.Run("accepts_valid_levels_and_240_rune_kurdish_note", func(t *testing.T) {
		note240 := strings.Repeat("ک", 240) // 480 UTF-8 bytes, exactly 240 runes.
		err := catalog.ValidateFlags(map[string]catalog.FlagEntry{
			"blasphemy": {Level: 0, Note: ""},
			"magic":     {Level: 3, Note: note240},
			"sex":       {Level: 1, Note: "brief scene"},
		}, validKeys)
		if err != nil {
			t.Fatalf("ValidateFlags returned unexpected error: %v", err)
		}
	})

	t.Run("accepts_empty_or_nil_flags", func(t *testing.T) {
		if err := catalog.ValidateFlags(nil, validKeys); err != nil {
			t.Fatalf("ValidateFlags(nil) unexpected error: %v", err)
		}
		if err := catalog.ValidateFlags(map[string]catalog.FlagEntry{}, validKeys); err != nil {
			t.Fatalf("ValidateFlags(empty) unexpected error: %v", err)
		}
	})

	t.Run("rejects_out_of_range_levels", func(t *testing.T) {
		for _, lvl := range []int{-1, -100, 4, 5, 99} {
			err := catalog.ValidateFlags(map[string]catalog.FlagEntry{
				"magic": {Level: lvl},
			}, validKeys)
			if err == nil {
				t.Fatalf("expected error for out-of-range level %d", lvl)
			}
		}
	})

	t.Run("rejects_unknown_and_inactive_flag_keys", func(t *testing.T) {
		for _, key := range []string{"unknown_flag", "inactive", ""} {
			err := catalog.ValidateFlags(map[string]catalog.FlagEntry{
				key: {Level: 0},
			}, validKeys)
			if err == nil {
				t.Fatalf("expected error for unknown/inactive flag key %q", key)
			}
		}
	})

	t.Run("rejects_notes_over_240_runes", func(t *testing.T) {
		for _, note := range []string{
			strings.Repeat("a", 241),
			strings.Repeat("ک", 241),
		} {
			err := catalog.ValidateFlags(map[string]catalog.FlagEntry{
				"magic": {Level: 1, Note: note},
			}, validKeys)
			if err == nil {
				t.Fatalf("expected error for note of %d runes", len([]rune(note)))
			}
		}
	})
}

func TestValidateExceptions(t *testing.T) {
	validEx := map[string]bool{
		"no_music":     true,
		"no_profanity": true,
		"no_romance":   true,
		"disabled_ex":  false,
	}

	if err := catalog.ValidateExceptions(nil, validEx); err != nil {
		t.Fatalf("ValidateExceptions(nil) unexpected error: %v", err)
	}
	if err := catalog.ValidateExceptions(map[string]bool{
		"no_music":     true,
		"no_profanity": false,
	}, validEx); err != nil {
		t.Fatalf("ValidateExceptions(valid) unexpected error: %v", err)
	}

	for _, bad := range []map[string]bool{
		{"unknown_exception": true},
		{"unknown_exception": false},
		{"disabled_ex": true},
		{"": true},
	} {
		if err := catalog.ValidateExceptions(bad, validEx); err == nil {
			t.Fatalf("expected error for invalid exception map %+v", bad)
		}
	}
}

func TestComputeMaxLevel(t *testing.T) {
	cases := []struct {
		name  string
		flags map[string]catalog.FlagEntry
		want  int16
	}{
		{name: "nil", flags: nil, want: 0},
		{name: "empty", flags: map[string]catalog.FlagEntry{}, want: 0},
		{name: "all_zero", flags: map[string]catalog.FlagEntry{"a": {Level: 0}, "b": {Level: 0}}, want: 0},
		{name: "mild", flags: map[string]catalog.FlagEntry{"a": {Level: 1}, "b": {Level: 0}}, want: 1},
		{name: "recurring", flags: map[string]catalog.FlagEntry{"magic": {Level: 2}, "blasphemy": {Level: 0}}, want: 2},
		{name: "primary", flags: map[string]catalog.FlagEntry{"magic": {Level: 1}, "sex": {Level: 3}, "nudity": {Level: 2}}, want: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := catalog.ComputeMaxLevel(tc.flags); got != tc.want {
				t.Fatalf("ComputeMaxLevel = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestGenerateSlug(t *testing.T) {
	cases := []struct {
		name  string
		title string
		id    int64
		want  string
	}{
		{name: "ascii_with_id", title: "Attack on Titan", id: 42, want: "attack-on-titan-42"},
		{name: "ascii_without_id", title: "Attack on Titan", id: 0, want: "attack-on-titan"},
		{name: "latin_diacritics", title: "Şivan Perwer: Çîrok & Ğazî (Tōkyō)", id: 7, want: "sivan-perwer-cirok-gazi-tokyo-7"},
		{name: "kurdish_sorani_fallback", title: "کوردستان", id: 42, want: "work-42"},
		{name: "arabic_fallback", title: "الرسالة", id: 15, want: "work-15"},
		{name: "japanese_fallback", title: "進撃の巨人", id: 99, want: "work-99"},
		{name: "punctuation_only_with_id", title: "  ??? !!!  ", id: 5, want: "work-5"},
		{name: "empty_without_id", title: "", id: 0, want: "work"},
		{name: "separators_collapsed", title: "  --Hello___World--  ", id: 3, want: "hello-world-3"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := catalog.GenerateSlug(tc.title, tc.id)
			if got != tc.want {
				t.Fatalf("GenerateSlug(%q, %d) = %q, want %q", tc.title, tc.id, got, tc.want)
			}
		})
	}

	longSlug := catalog.GenerateSlug(strings.Repeat("word-", 40), 12)
	if len(longSlug) > 100 || strings.HasSuffix(longSlug, "--12") || !strings.HasSuffix(longSlug, "-12") {
		t.Fatalf("unexpected long slug format (len=%d): %q", len(longSlug), longSlug)
	}
	for _, r := range longSlug {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			t.Fatalf("slug %q contains non-URL-safe rune %q", longSlug, r)
		}
	}
}

func TestCatalogRepoPostgresLifecycle(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping catalog Postgres integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	repo := catalog.NewRepo(pool)
	suffix := fmt.Sprintf("cat_%d", time.Now().UnixNano())

	var helper1ID, helper2ID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, display_name, email, password_hash, role)
		VALUES ($1, 'Helper Alpha', $2, 'hash', 'helper')
		RETURNING id
	`, suffix+"_u1", suffix+"_u1@example.com").Scan(&helper1ID); err != nil {
		t.Fatalf("inserting helper1: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, display_name, email, password_hash, role)
		VALUES ($1, 'Helper Beta', $2, 'hash', 'helper')
		RETURNING id
	`, suffix+"_u2", suffix+"_u2@example.com").Scan(&helper2ID); err != nil {
		t.Fatalf("inserting helper2: %v", err)
	}

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM works WHERE slug LIKE $1`, suffix+"%")
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id IN ($1, $2)`, helper1ID, helper2ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM guide_flags WHERE key LIKE $1`, suffix+"%")
	})

	insertWork := func(slug, mediaType, titleCKB, titleEN, titleJA, titleRomaji string, aliases []string, flagsJSON, exJSON string, maxLevel int16, isFeatured bool, featuredOrder int, kurdolphinURL, status string) int64 {
		blob := search.BuildBlob(append([]string{titleCKB, titleEN, titleJA, titleRomaji}, aliases...)...)
		var id int64
		err := pool.QueryRow(ctx, `
			INSERT INTO works (
				slug, media_type, external_source, external_id,
				title_ckb, title_en, title_ja, title_romaji, aliases, search_blob,
				genres, release_year, length_label, flags, exceptions, max_level,
				is_featured, featured_order, kurdolphin_url, status
			)
			VALUES ($1, $2, 'manual', '', $3, $4, $5, $6, $7, $8, $9, 2024, '12 eps', $10::jsonb, $11::jsonb, $12, $13, $14, $15, $16)
			RETURNING id
		`, slug, mediaType, titleCKB, titleEN, titleJA, titleRomaji, aliases, blob, []string{"Drama"}, flagsJSON, exJSON, maxLevel, isFeatured, featuredOrder, kurdolphinURL, status).Scan(&id)
		if err != nil {
			t.Fatalf("inserting work %s: %v", slug, err)
		}
		return id
	}

	w0ID := insertWork(suffix+"-clean", "anime", "", "Clean Dawn", "", "", []string{"Dawn"}, `{}`, `{"no_music": true}`, 0, true, 1, "https://kurdolphin.example/clean", "approved")
	w1ID := insertWork(suffix+"-mild", "movie", "", "Mild Journey", "", "", nil, `{"temptation":{"level":1,"note":"brief"}}`, `{}`, 1, true, 2, "", "approved")
	w2ID := insertWork(suffix+"-lvl2", "series", "کوردستان", "Kurdistan Tale", "", "", nil, `{"magic":{"level":2}}`, `{}`, 2, false, 0, "", "approved")
	w3ID := insertWork(suffix+"-lvl3", "anime", "", "Attack on Titan", "進撃の巨人", "Shingeki no Kyojin", []string{"AoT"}, `{"shocking":{"level":3,"note":"gore"}}`, `{}`, 3, false, 0, "", "approved")
	_ = insertWork(suffix+"-arch", "anime", "", "Archived Clean", "", "", nil, `{}`, `{"no_music": true}`, 0, true, 0, "", "archived")

	if _, err := pool.Exec(ctx, `
		INSERT INTO work_helpers (work_id, user_id, contribution_type)
		VALUES ($1, $2, 'initial'), ($1, $3, 'edit')
	`, w3ID, helper1ID, helper2ID); err != nil {
		t.Fatalf("inserting work_helpers: %v", err)
	}

	// 1. ListBrowse default: max_level <= 1 and status = 'approved'.
	browseAll, err := repo.ListBrowse(ctx, catalog.BrowseFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListBrowse failed: %v", err)
	}
	seen := make(map[int64]bool)
	for _, w := range browseAll {
		if w.Status != "approved" {
			t.Fatalf("ListBrowse returned non-approved work %s (%s)", w.Slug, w.Status)
		}
		if w.MaxLevel > 1 {
			t.Fatalf("ListBrowse leaked max_level=%d work %s", w.MaxLevel, w.Slug)
		}
		seen[w.ID] = true
	}
	if !seen[w0ID] || !seen[w1ID] {
		t.Fatalf("ListBrowse missing expected level 0/1 works: seen=%v", seen)
	}
	if seen[w2ID] || seen[w3ID] {
		t.Fatalf("ListBrowse must exclude level 2/3 works: seen=%v", seen)
	}

	// 2. ListBrowse StrictClean: max_level == 0 only.
	browseStrict, err := repo.ListBrowse(ctx, catalog.BrowseFilter{StrictClean: true, Limit: 100})
	if err != nil {
		t.Fatalf("ListBrowse(StrictClean) failed: %v", err)
	}
	for _, w := range browseStrict {
		if w.MaxLevel != 0 {
			t.Fatalf("ListBrowse(StrictClean) returned max_level=%d work %s", w.MaxLevel, w.Slug)
		}
	}

	// 3. ListBrowse Exception filter.
	browseNoMusic, err := repo.ListBrowse(ctx, catalog.BrowseFilter{Exception: "no_music", MediaType: "anime", Limit: 100})
	if err != nil {
		t.Fatalf("ListBrowse(Exception) failed: %v", err)
	}
	var foundW0 bool
	for _, w := range browseNoMusic {
		if !w.Exceptions["no_music"] || w.MaxLevel > 1 || w.MediaType != "anime" {
			t.Fatalf("unexpected work in exception/media filter: %+v", w)
		}
		if w.ID == w0ID {
			foundW0 = true
		}
	}
	if !foundW0 {
		t.Fatal("expected clean no_music anime work in filtered browse results")
	}

	// 4. ListFeatured: approved, is_featured=true, max_level <= 1, ordered by featured_order.
	featured, err := repo.ListFeatured(ctx, 50)
	if err != nil {
		t.Fatalf("ListFeatured failed: %v", err)
	}
	for _, w := range featured {
		if !w.IsFeatured || w.Status != "approved" || w.MaxLevel > 1 {
			t.Fatalf("ListFeatured invariant violated by %+v", w)
		}
	}

	// 5. SearchWorks punctuation-only MUST NOT leak Level 2-3 works.
	punctResults, err := repo.SearchWorks(ctx, catalog.SearchFilter{Query: "   ???  ", Limit: 100})
	if err != nil {
		t.Fatalf("SearchWorks(punctuation) failed: %v", err)
	}
	for _, w := range punctResults {
		if w.MaxLevel > 1 || w.Status != "approved" {
			t.Fatalf("punctuation SearchWorks leaked unsafe work: %+v", w)
		}
	}

	// 6. SearchWorks non-empty Kanji query finds Level 3 work.
	kanjiResults, err := repo.SearchWorks(ctx, catalog.SearchFilter{Query: "進撃"})
	if err != nil {
		t.Fatalf("SearchWorks(進撃) failed: %v", err)
	}
	var foundAttack bool
	for _, w := range kanjiResults {
		if w.ID == w3ID {
			foundAttack = true
		}
	}
	if !foundAttack {
		t.Fatal("expected SearchWorks(\"進撃\") to find Level 3 Attack on Titan")
	}

	// 7. SearchWorks Arabic-script query matches Sorani Kurdish Level 2 work.
	kurdishResults, err := repo.SearchWorks(ctx, catalog.SearchFilter{Query: "كوردستان"})
	if err != nil {
		t.Fatalf("SearchWorks(كوردستان) failed: %v", err)
	}
	var foundKurdish bool
	for _, w := range kurdishResults {
		if w.ID == w2ID {
			foundKurdish = true
		}
	}
	if !foundKurdish {
		t.Fatal("expected SearchWorks(\"كوردستان\") to match Sorani \"کوردستان\" Level 2 work")
	}

	// 8. SearchWorks with StrictClean=true excludes Level 3 work even on direct search.
	strictSearch, err := repo.SearchWorks(ctx, catalog.SearchFilter{Query: "進撃", StrictClean: true})
	if err != nil {
		t.Fatalf("SearchWorks(StrictClean) failed: %v", err)
	}
	for _, w := range strictSearch {
		if w.MaxLevel != 0 {
			t.Fatalf("SearchWorks(StrictClean) leaked max_level=%d work", w.MaxLevel)
		}
	}

	// 9. GetBySlug returns Helpers and maps missing/archived to ErrNotFound.
	detail, err := repo.GetBySlug(ctx, suffix+"-lvl3")
	if err != nil {
		t.Fatalf("GetBySlug failed: %v", err)
	}
	if len(detail.Helpers) != 2 || detail.Helpers[0].ContributionType != "initial" || detail.Helpers[1].ContributionType != "edit" {
		t.Fatalf("unexpected helpers on GetBySlug: %+v", detail.Helpers)
	}
	if _, err := repo.GetBySlug(ctx, suffix+"-arch"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for archived work, got %v", err)
	}
	if _, err := repo.GetBySlug(ctx, suffix+"-missing"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing slug, got %v", err)
	}

	// 10. SetPosterPath and SetFeatured guards.
	if err := repo.SetPosterPath(ctx, w0ID, fmt.Sprintf("/posters/%d.jpg", w0ID)); err != nil {
		t.Fatalf("SetPosterPath failed: %v", err)
	}
	if err := repo.SetFeatured(ctx, w3ID, true, 1, "https://kurdolphin.example/nope"); err == nil {
		t.Fatal("expected SetFeatured to refuse featuring Level 3 work")
	}
	if err := repo.SetFeatured(ctx, w1ID, true, 5, "https://kurdolphin.example/mild"); err != nil {
		t.Fatalf("SetFeatured on Level 1 work failed: %v", err)
	}

	// 11. ListGuideFlags & UpsertGuideFlag.
	activeFlags, err := repo.ListGuideFlags(ctx, false)
	if err != nil {
		t.Fatalf("ListGuideFlags(false) failed: %v", err)
	}
	if len(activeFlags) < 14 {
		t.Fatalf("expected at least 14 seeded active guide_flags, got %d", len(activeFlags))
	}
	customKey := suffix + "_flag"
	if err := repo.UpsertGuideFlag(ctx, catalog.GuideFlag{
		Key:          customKey,
		Category:     "moral",
		SortOrder:    999,
		Labels:       map[string]string{"en": "Custom"},
		Descriptions: map[string]string{"en": "Custom desc"},
		Active:       false,
	}); err != nil {
		t.Fatalf("UpsertGuideFlag failed: %v", err)
	}
	allFlags, err := repo.ListGuideFlags(ctx, true)
	if err != nil {
		t.Fatalf("ListGuideFlags(true) failed: %v", err)
	}
	var foundInactive bool
	for _, gf := range allFlags {
		if gf.Key == customKey {
			foundInactive = true
		}
	}
	if !foundInactive {
		t.Fatal("expected inactive upserted guide flag in ListGuideFlags(true)")
	}
}
