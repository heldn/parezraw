package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"parezraw/internal/db"
)

type memoryCacheEntry struct {
	payload   []byte
	expiresAt time.Time
}

type fakeCacheRepo struct {
	entries map[string]memoryCacheEntry
	now     func() time.Time
	gets    int
	puts    int
}

func newFakeCacheRepo(nowFn func() time.Time) *fakeCacheRepo {
	return &fakeCacheRepo{
		entries: make(map[string]memoryCacheEntry),
		now:     nowFn,
	}
}

func (f *fakeCacheRepo) getCache(_ context.Context, key string) ([]byte, bool, error) {
	f.gets++
	entry, ok := f.entries[key]
	if !ok {
		return nil, false, nil
	}
	if !entry.expiresAt.After(f.now()) {
		return nil, false, nil
	}
	cp := make([]byte, len(entry.payload))
	copy(cp, entry.payload)
	return cp, true, nil
}

func (f *fakeCacheRepo) putCache(_ context.Context, key string, payload []byte, expiresAt time.Time) error {
	f.puts++
	cp := make([]byte, len(payload))
	copy(cp, payload)
	f.entries[key] = memoryCacheEntry{payload: cp, expiresAt: expiresAt}
	return nil
}

type fakeSettings struct {
	vals map[string]string
}

func (f *fakeSettings) Get(_ context.Context, key string) (string, error) {
	if f == nil || f.vals == nil {
		return "", nil
	}
	return f.vals[key], nil
}

func TestSearchAniListAnimeAndManga(t *testing.T) {
	ctx := context.Background()
	var gotType string
	var gotSearch string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		var req struct {
			Query     string `json:"query"`
			Variables struct {
				Search string `json:"search"`
				Type   string `json:"type"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode GraphQL request: %v", err)
		}
		gotType = req.Variables.Type
		gotSearch = req.Variables.Search

		w.Header().Set("Content-Type", "application/json")
		if gotType == "MANGA" {
			_, _ = w.Write([]byte(`{
				"data": {
					"Page": {
						"media": [{
							"id": 53390,
							"title": {"english": "Attack on Titan", "romaji": "Shingeki no Kyojin", "native": "進撃の巨人"},
							"description": "Humanity fights giants.",
							"genres": ["Action", "Drama"],
							"startDate": {"year": 2009},
							"chapters": 141,
							"volumes": 34,
							"coverImage": {"large": "https://s4.anilist.co/manga-large.jpg"}
						}]
					}
				}
			}`))
			return
		}

		_, _ = w.Write([]byte(`{
			"data": {
				"Page": {
					"media": [{
						"id": 16498,
						"title": {"english": "Attack on Titan", "romaji": "Shingeki no Kyojin", "native": "進撃の巨人"},
						"description": "Centuries ago, mankind was slaughtered.<br><i>Surviving</i> inside walls.",
						"genres": ["Action", "Drama", "Fantasy"],
						"seasonYear": 2013,
						"episodes": 25,
						"coverImage": {"extraLarge": "https://s4.anilist.co/aot-xl.jpg", "large": "https://s4.anilist.co/aot-l.jpg"}
					}]
				}
			}
		}`))
	}))
	defer srv.Close()

	client := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{AniList: srv.URL}),
	)

	animeRes, err := client.Search(ctx, "anime", "Attack on Titan")
	if err != nil {
		t.Fatalf("Search anime failed: %v", err)
	}
	if gotType != "ANIME" || gotSearch != "Attack on Titan" {
		t.Fatalf("unexpected AniList variables: type=%q search=%q", gotType, gotSearch)
	}
	wantAnime := []LookupResult{{
		ExternalSource: "anilist",
		ExternalID:     "16498",
		MediaType:      "anime",
		TitleEN:        "Attack on Titan",
		TitleJA:        "進撃の巨人",
		TitleRomaji:    "Shingeki no Kyojin",
		SynopsisEN:     "Centuries ago, mankind was slaughtered.\nSurviving inside walls.",
		Genres:         []string{"Action", "Drama", "Fantasy"},
		ReleaseYear:    2013,
		LengthLabel:    "25 eps",
		PosterURL:      "https://s4.anilist.co/aot-xl.jpg",
	}}
	if !reflect.DeepEqual(animeRes, wantAnime) {
		t.Fatalf("anime result mismatch:\ngot:  %+v\nwant: %+v", animeRes, wantAnime)
	}

	mangaRes, err := client.Search(ctx, "manga", "Shingeki")
	if err != nil {
		t.Fatalf("Search manga failed: %v", err)
	}
	if gotType != "MANGA" {
		t.Fatalf("expected MANGA variable, got %q", gotType)
	}
	if len(mangaRes) != 1 || mangaRes[0].LengthLabel != "141 ch" || mangaRes[0].ReleaseYear != 2009 || mangaRes[0].PosterURL != "https://s4.anilist.co/manga-large.jpg" {
		t.Fatalf("unexpected manga result: %+v", mangaRes)
	}
}

func TestSearchTMDBMovieAndSeries(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != "tmdb-secret-123" {
			t.Fatalf("expected api_key query param, got %q", r.URL.Query().Get("api_key"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/movie":
			if r.URL.Query().Get("query") != "Spirited Away" {
				t.Fatalf("unexpected movie query %q", r.URL.Query().Get("query"))
			}
			_, _ = w.Write([]byte(`{
				"results": [{
					"id": 129,
					"title": "Spirited Away",
					"original_title": "千と千尋の神隠し",
					"original_language": "ja",
					"overview": "A young girl enters a spirit world.",
					"release_date": "2001-07-20",
					"poster_path": "/spirited.jpg",
					"genre_ids": [16, 14]
				}]
			}`))
		case "/search/tv":
			_, _ = w.Write([]byte(`{
				"results": [{
					"id": 1396,
					"name": "Breaking Bad",
					"original_name": "Breaking Bad",
					"original_language": "en",
					"overview": "Chemistry teacher turns to crime.",
					"first_air_date": "2008-01-20",
					"poster_path": "/bb.jpg",
					"genre_ids": [18, 80]
				}]
			}`))
		default:
			t.Fatalf("unexpected TMDB path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{TMDB: srv.URL}),
		withSettings(&fakeSettings{vals: map[string]string{"tmdb_api_key": "tmdb-secret-123"}}),
	)

	movieRes, err := client.Search(ctx, "movie", "Spirited Away")
	if err != nil {
		t.Fatalf("Search movie failed: %v", err)
	}
	wantMovie := []LookupResult{{
		ExternalSource: "tmdb",
		ExternalID:     "129",
		MediaType:      "movie",
		TitleEN:        "Spirited Away",
		TitleJA:        "千と千尋の神隠し",
		SynopsisEN:     "A young girl enters a spirit world.",
		Genres:         []string{"Animation", "Fantasy"},
		ReleaseYear:    2001,
		PosterURL:      "https://image.tmdb.org/t/p/w500/spirited.jpg",
	}}
	if !reflect.DeepEqual(movieRes, wantMovie) {
		t.Fatalf("movie result mismatch:\ngot:  %+v\nwant: %+v", movieRes, wantMovie)
	}

	tvRes, err := client.Search(ctx, "series", "Breaking Bad")
	if err != nil {
		t.Fatalf("Search series failed: %v", err)
	}
	if len(tvRes) != 1 || tvRes[0].TitleEN != "Breaking Bad" || tvRes[0].ReleaseYear != 2008 || tvRes[0].ExternalSource != "tmdb" {
		t.Fatalf("unexpected series result: %+v", tvRes)
	}

	noKeyClient := NewClient(nil, nil, WithHTTPClient(srv.Client()), WithEndpoints(Endpoints{TMDB: srv.URL}))
	if _, err := noKeyClient.Search(ctx, "movie", "Spirited Away"); !errors.Is(err, ErrAPIKeyNotConfigured) {
		t.Fatalf("expected ErrAPIKeyNotConfigured, got %v", err)
	}

	bearerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer eyJ.bearer.token" {
			t.Fatalf("expected Authorization Bearer header, got %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("api_key") != "" {
			t.Fatalf("did not expect api_key query param when Bearer token is used")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":1,"title":"Test"}]}`))
	}))
	defer bearerSrv.Close()
	bearerClient := NewClient(nil, nil,
		WithHTTPClient(bearerSrv.Client()),
		WithEndpoints(Endpoints{TMDB: bearerSrv.URL}),
		withSettings(&fakeSettings{vals: map[string]string{"tmdb_api_key": "eyJ.bearer.token"}}),
	)
	if res, err := bearerClient.Search(ctx, "movie", "Test"); err != nil || len(res) != 1 {
		t.Fatalf("Bearer TMDB lookup failed: res=%+v err=%v", res, err)
	}
}

func TestSearchRAWGGame(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/games" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		if r.URL.Query().Get("key") != "rawg-key-789" {
			t.Fatalf("unexpected RAWG key %q", r.URL.Query().Get("key"))
		}
		if r.URL.Query().Get("search") != "Celeste" {
			t.Fatalf("unexpected search %q", r.URL.Query().Get("search"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results": [{
				"id": 58751,
				"name": "Celeste",
				"released": "2018-01-25",
				"background_image": "https://media.rawg.io/media/games/587/celeste.jpg",
				"playtime": 12,
				"genres": [{"name": "Platformer"}, {"name": "Indie"}]
			}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{RAWG: srv.URL}),
		withSettings(&fakeSettings{vals: map[string]string{"rawg_api_key": "rawg-key-789"}}),
	)

	res, err := client.Search(ctx, "game", "Celeste")
	if err != nil {
		t.Fatalf("Search game failed: %v", err)
	}
	want := []LookupResult{{
		ExternalSource: "rawg",
		ExternalID:     "58751",
		MediaType:      "game",
		TitleEN:        "Celeste",
		Genres:         []string{"Platformer", "Indie"},
		ReleaseYear:    2018,
		LengthLabel:    "~12h",
		PosterURL:      "https://media.rawg.io/media/games/587/celeste.jpg",
	}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("game result mismatch:\ngot:  %+v\nwant: %+v", res, want)
	}

	noKeyClient := NewClient(nil, nil, WithHTTPClient(srv.Client()), WithEndpoints(Endpoints{RAWG: srv.URL}))
	if _, err := noKeyClient.Search(ctx, "game", "Celeste"); !errors.Is(err, ErrAPIKeyNotConfigured) {
		t.Fatalf("expected ErrAPIKeyNotConfigured, got %v", err)
	}
}

func TestSearchOpenLibraryBook(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search.json" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		if r.URL.Query().Get("q") != "Dune" {
			t.Fatalf("unexpected query %q", r.URL.Query().Get("q"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"docs": [{
				"key": "/works/OL893415W",
				"title": "Dune",
				"first_publish_year": 1965,
				"number_of_pages_median": 412,
				"cover_i": 8225261,
				"subject": ["Science fiction", "Desert"],
				"first_sentence": ["A beginning is the time for taking the most delicate care."]
			}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{OpenLibrary: srv.URL}),
	)

	res, err := client.Search(ctx, "book", "Dune")
	if err != nil {
		t.Fatalf("Search book failed: %v", err)
	}
	want := []LookupResult{{
		ExternalSource: "openlibrary",
		ExternalID:     "OL893415W",
		MediaType:      "book",
		TitleEN:        "Dune",
		SynopsisEN:     "A beginning is the time for taking the most delicate care.",
		Genres:         []string{"Science fiction", "Desert"},
		ReleaseYear:    1965,
		LengthLabel:    "412 pages",
		PosterURL:      "https://covers.openlibrary.org/b/id/8225261-L.jpg",
	}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("book result mismatch:\ngot:  %+v\nwant: %+v", res, want)
	}
}

func TestSearchCacheHitSkipsSecondUpstreamCall(t *testing.T) {
	ctx := context.Background()
	var upstreamCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": {
				"Page": {
					"media": [{
						"id": 21,
						"title": {"english": "One Piece", "romaji": "ONE PIECE", "native": "ワンピース"},
						"genres": ["Adventure"],
						"seasonYear": 1999,
						"episodes": 1100,
						"coverImage": {"large": "https://s4.anilist.co/op.jpg"}
					}]
				}
			}
		}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	cache := newFakeCacheRepo(func() time.Time { return now })

	client := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{AniList: srv.URL}),
		withCacheRepo(cache),
		withClock(func() time.Time { return now }),
	)

	first, err := client.Search(ctx, "anime", "One Piece")
	if err != nil {
		t.Fatalf("first Search failed: %v", err)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call after miss, got %d", upstreamCalls.Load())
	}
	if cache.puts != 1 {
		t.Fatalf("expected 1 cache put, got %d", cache.puts)
	}

	// Second lookup with normalized whitespace/casing must hit api_cache and skip upstream HTTP.
	now = now.Add(23 * time.Hour)
	second, err := client.Search(ctx, "anime", "  one   piece ")
	if err != nil {
		t.Fatalf("second Search failed: %v", err)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected cache hit to skip upstream HTTP call, calls=%d", upstreamCalls.Load())
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("cached result mismatch: got %+v, want %+v", second, first)
	}

	// After 24h TTL expires, upstream is called again.
	now = now.Add(2 * time.Hour)
	if _, err := client.Search(ctx, "anime", "One Piece"); err != nil {
		t.Fatalf("third Search after expiry failed: %v", err)
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("expected expired cache entry to trigger upstream call, calls=%d", upstreamCalls.Load())
	}
}

func TestSearchValidation(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := NewClient(nil, nil, WithHTTPClient(srv.Client()))

	res, err := client.Search(ctx, "anime", "   ")
	if err != nil {
		t.Fatalf("empty query should not error, got %v", err)
	}
	if len(res) != 0 {
		t.Fatalf("expected empty results for blank query, got %+v", res)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for blank query, got %d", calls.Load())
	}

	if _, err := client.Search(ctx, "podcast", "test"); !errors.Is(err, ErrUnsupportedMediaType) {
		t.Fatalf("expected ErrUnsupportedMediaType, got %v", err)
	}
}

func TestTranslateDraft(t *testing.T) {
	ctx := context.Background()

	// Unset translate_api_key must return ErrTranslationNotConfigured without making HTTP calls.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Goog-Api-Key") != "translate-secret-key" {
			t.Fatalf("expected X-Goog-Api-Key header, got %q", r.Header.Get("X-Goog-Api-Key"))
		}
		var body struct {
			Q      string `json:"q"`
			Target string `json:"target"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode translate request: %v", err)
		}
		if body.Q != "Hello world" || body.Target != "ckb" {
			t.Fatalf("unexpected translate payload: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"translations":[{"translatedText":"سڵاو جیهان"}]}}`))
	}))
	defer srv.Close()

	unconfigured := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{Translate: srv.URL}),
	)
	if _, err := unconfigured.TranslateDraft(ctx, "Hello world", "ckb"); !errors.Is(err, ErrTranslationNotConfigured) {
		t.Fatalf("expected ErrTranslationNotConfigured, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls when unconfigured, got %d", calls.Load())
	}

	configured := NewClient(nil, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{Translate: srv.URL}),
		withSettings(&fakeSettings{vals: map[string]string{"translate_api_key": "translate-secret-key"}}),
	)
	translated, err := configured.TranslateDraft(ctx, "Hello world", "ckb")
	if err != nil {
		t.Fatalf("TranslateDraft failed: %v", err)
	}
	if translated != "سڵاو جیهان" {
		t.Fatalf("got translation %q, want %q", translated, "سڵاو جیهان")
	}
}

func TestMetadataCachePostgresIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping PostgreSQL api_cache integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.ConnectAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("ConnectAndMigrate failed: %v", err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `DELETE FROM api_cache`); err != nil {
		t.Fatalf("clear api_cache: %v", err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"docs":[{"key":"/works/OL1W","title":"Al-Ghazali","first_publish_year":1095}]}`))
	}))
	defer srv.Close()

	client := NewClient(pool, nil,
		WithHTTPClient(srv.Client()),
		WithEndpoints(Endpoints{OpenLibrary: srv.URL}),
	)

	first, err := client.Search(ctx, "book", "Al-Ghazali")
	if err != nil {
		t.Fatalf("first Search failed: %v", err)
	}
	second, err := client.Search(ctx, "book", "al-ghazali")
	if err != nil {
		t.Fatalf("second Search failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 upstream call with Postgres api_cache hit, got %d", calls.Load())
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("cached Postgres result mismatch: got %+v, want %+v", second, first)
	}
}

type failingRoundTripper struct {
	err error
}

func (f failingRoundTripper) RoundTrip(_ *http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestSearchRedactsAPIKeyOnTransportError(t *testing.T) {
	ctx := context.Background()
	errClient := &http.Client{
		Transport: failingRoundTripper{err: context.DeadlineExceeded},
	}

	const tmdbSecret = "tmdb-super-secret-v3-key"
	const rawgSecret = "rawg-super-secret-key"

	client := NewClient(nil, nil,
		WithHTTPClient(errClient),
		WithEndpoints(Endpoints{
			TMDB: "https://tmdb.example.invalid/3",
			RAWG: "https://rawg.example.invalid/api",
		}),
		withSettings(&fakeSettings{vals: map[string]string{
			"tmdb_api_key": tmdbSecret,
			"rawg_api_key": rawgSecret,
		}}),
	)

	_, tmdbErr := client.Search(ctx, "movie", "Inception")
	if tmdbErr == nil {
		t.Fatal("expected TMDB transport error")
	}
	if !errors.Is(tmdbErr, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped DeadlineExceeded, got %v", tmdbErr)
	}
	if strings.Contains(tmdbErr.Error(), tmdbSecret) {
		t.Fatalf("TMDB API key leaked in error: %v", tmdbErr)
	}
	if !strings.Contains(tmdbErr.Error(), "REDACTED") {
		t.Fatalf("expected redacted query param in TMDB error, got %v", tmdbErr)
	}

	_, rawgErr := client.Search(ctx, "game", "Hollow Knight")
	if rawgErr == nil {
		t.Fatal("expected RAWG transport error")
	}
	if !errors.Is(rawgErr, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped DeadlineExceeded, got %v", rawgErr)
	}
	if strings.Contains(rawgErr.Error(), rawgSecret) {
		t.Fatalf("RAWG API key leaked in error: %v", rawgErr)
	}
	if !strings.Contains(rawgErr.Error(), "REDACTED") {
		t.Fatalf("expected redacted query param in RAWG error, got %v", rawgErr)
	}
}
