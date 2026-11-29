package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"parezraw/internal/settings"
)

const (
	defaultAniListEndpoint     = "https://graphql.anilist.co"
	defaultTMDBEndpoint        = "https://api.themoviedb.org/3"
	defaultRAWGEndpoint        = "https://api.rawg.io/api"
	defaultOpenLibraryEndpoint = "https://openlibrary.org"
	defaultTranslateEndpoint   = "https://translation.googleapis.com/language/translate/v2"

	defaultCacheTTL    = 24 * time.Hour
	maxUpstreamResults = 10
	maxResponseBytes   = 4 << 20
)

var (
	// ErrTranslationNotConfigured is returned by TranslateDraft when translate_api_key is unset.
	ErrTranslationNotConfigured = errors.New("translation API key is not configured")
	// ErrUnsupportedMediaType is returned when Search receives an unknown media type.
	ErrUnsupportedMediaType = errors.New("unsupported media type")
	// ErrAPIKeyNotConfigured is returned when a provider (TMDB or RAWG) requires an unconfigured API key.
	ErrAPIKeyNotConfigured = errors.New("metadata provider API key is not configured")
)

// LookupResult holds normalized metadata returned by external media providers.
type LookupResult struct {
	ExternalSource string   `json:"external_source"`
	ExternalID     string   `json:"external_id"`
	MediaType      string   `json:"media_type"`
	TitleEN        string   `json:"title_en,omitempty"`
	TitleJA        string   `json:"title_ja,omitempty"`
	TitleRomaji    string   `json:"title_romaji,omitempty"`
	TitleAR        string   `json:"title_ar,omitempty"`
	SynopsisEN     string   `json:"synopsis_en,omitempty"`
	Genres         []string `json:"genres,omitempty"`
	ReleaseYear    int      `json:"release_year,omitempty"`
	LengthLabel    string   `json:"length_label,omitempty"`
	PosterURL      string   `json:"poster_url,omitempty"`
}

// Endpoints configures upstream metadata and translation base URLs.
type Endpoints struct {
	AniList     string
	TMDB        string
	RAWG        string
	OpenLibrary string
	Translate   string
}

type cacheRepo interface {
	getCache(ctx context.Context, key string) ([]byte, bool, error)
	putCache(ctx context.Context, key string, payload []byte, expiresAt time.Time) error
}

type settingsGetter interface {
	Get(ctx context.Context, key string) (string, error)
}

type pgxCacheRepo struct {
	pool *pgxpool.Pool
}

func (r *pgxCacheRepo) getCache(ctx context.Context, key string) ([]byte, bool, error) {
	var raw []byte
	err := r.pool.QueryRow(ctx, `
		SELECT payload
		FROM api_cache
		WHERE cache_key = $1 AND expires_at > NOW()
	`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func (r *pgxCacheRepo) putCache(ctx context.Context, key string, payload []byte, expiresAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO api_cache (cache_key, payload, expires_at)
		VALUES ($1, $2::jsonb, $3)
		ON CONFLICT (cache_key) DO UPDATE
			SET payload = EXCLUDED.payload,
				expires_at = EXCLUDED.expires_at
	`, key, payload, expiresAt)
	return err
}

// Option configures a metadata Client.
type Option func(*Client)

// WithHTTPClient sets a custom HTTP client for upstream provider requests.
func WithHTTPClient(c *http.Client) Option {
	return func(cl *Client) {
		if c != nil {
			cl.httpClient = c
		}
	}
}

// WithEndpoints overrides any non-empty upstream provider endpoint URLs.
func WithEndpoints(ep Endpoints) Option {
	return func(cl *Client) {
		if ep.AniList != "" {
			cl.endpoints.AniList = ep.AniList
		}
		if ep.TMDB != "" {
			cl.endpoints.TMDB = ep.TMDB
		}
		if ep.RAWG != "" {
			cl.endpoints.RAWG = ep.RAWG
		}
		if ep.OpenLibrary != "" {
			cl.endpoints.OpenLibrary = ep.OpenLibrary
		}
		if ep.Translate != "" {
			cl.endpoints.Translate = ep.Translate
		}
	}
}

func withCacheRepo(repo cacheRepo) Option {
	return func(cl *Client) {
		cl.cache = repo
	}
}

func withSettings(s settingsGetter) Option {
	return func(cl *Client) {
		cl.settings = s
	}
}

func withClock(now func() time.Time) Option {
	return func(cl *Client) {
		if now != nil {
			cl.now = now
		}
	}
}

// Client queries external metadata APIs and optional draft translation, caching search results in api_cache.
type Client struct {
	cache      cacheRepo
	settings   settingsGetter
	httpClient *http.Client
	endpoints  Endpoints
	cacheTTL   time.Duration
	now        func() time.Time
}

// NewClient constructs a metadata Client. Passing pool == nil disables Postgres api_cache persistence.
func NewClient(pool *pgxpool.Pool, settingsStore *settings.Store, opts ...Option) *Client {
	cl := &Client{
		httpClient: &http.Client{Timeout: 12 * time.Second},
		endpoints: Endpoints{
			AniList:     defaultAniListEndpoint,
			TMDB:        defaultTMDBEndpoint,
			RAWG:        defaultRAWGEndpoint,
			OpenLibrary: defaultOpenLibraryEndpoint,
			Translate:   defaultTranslateEndpoint,
		},
		cacheTTL: defaultCacheTTL,
		now:      time.Now,
	}
	if pool != nil {
		cl.cache = &pgxCacheRepo{pool: pool}
	}
	if settingsStore != nil {
		cl.settings = settingsStore
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cl)
		}
	}
	return cl
}

// Search queries the upstream provider for mediaType (anime, manga, movie, series, game, book)
// and caches normalized results in api_cache for 24 hours when caching is enabled.
func (c *Client) Search(ctx context.Context, mediaType, query string) ([]LookupResult, error) {
	if c == nil {
		return nil, errors.New("metadata client is nil")
	}

	kind := strings.ToLower(strings.TrimSpace(mediaType))
	switch kind {
	case "anime", "manga", "movie", "series", "game", "book":
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedMediaType, mediaType)
	}

	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, nil
	}

	cacheKey := fmt.Sprintf("search:v1:%s:%s", kind, strings.Join(strings.Fields(strings.ToLower(trimmed)), " "))
	if c.cache != nil {
		if raw, hit, err := c.cache.getCache(ctx, cacheKey); err == nil && hit {
			var cached []LookupResult
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}

	var (
		results []LookupResult
		err     error
	)
	switch kind {
	case "anime", "manga":
		results, err = c.searchAniList(ctx, kind, trimmed)
	case "movie", "series":
		results, err = c.searchTMDB(ctx, kind, trimmed)
	case "game":
		results, err = c.searchRAWG(ctx, trimmed)
	case "book":
		results, err = c.searchOpenLibrary(ctx, trimmed)
	}
	if err != nil {
		return nil, err
	}

	if c.cache != nil {
		toStore := results
		if toStore == nil {
			toStore = []LookupResult{}
		}
		if payload, err := json.Marshal(toStore); err == nil {
			_ = c.cache.putCache(ctx, cacheKey, payload, c.now().Add(c.cacheTTL))
		}
	}

	return results, nil
}

// TranslateDraft translates text into targetLang using translate_api_key from settings.Store,
// returning ErrTranslationNotConfigured when the key is unset.
func (c *Client) TranslateDraft(ctx context.Context, text, targetLang string) (string, error) {
	if c == nil {
		return "", errors.New("metadata client is nil")
	}
	apiKey, err := c.getSetting(ctx, "translate_api_key")
	if err != nil {
		return "", err
	}
	if apiKey == "" {
		return "", ErrTranslationNotConfigured
	}
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	target := strings.TrimSpace(targetLang)
	if target == "" {
		target = "ckb"
	}

	bodyBytes, err := json.Marshal(struct {
		Q      string `json:"q"`
		Target string `json:"target"`
		Format string `json:"format"`
	}{
		Q:      text,
		Target: target,
		Format: "text",
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoints.Translate, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", apiKey)

	var resp struct {
		Data struct {
			Translations []struct {
				TranslatedText string `json:"translatedText"`
			} `json:"translations"`
		} `json:"data"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return "", err
	}
	if len(resp.Data.Translations) == 0 {
		return "", errors.New("translation API returned empty translations")
	}
	return strings.TrimSpace(html.UnescapeString(resp.Data.Translations[0].TranslatedText)), nil
}

func (c *Client) getSetting(ctx context.Context, key string) (string, error) {
	if c.settings == nil {
		return "", nil
	}
	val, err := c.settings.Get(ctx, key)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(val), nil
}

func (c *Client) doJSON(req *http.Request, out any) error {
	req.Header.Set("User-Agent", "Parezraw/1.0")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return redactURLError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("upstream metadata error (status %d): %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("decoding upstream metadata JSON: %w", err)
	}
	return nil
}

func redactURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) || ue == nil {
		return err
	}
	redacted := *ue
	redacted.URL = redactURLString(ue.URL)
	if ue.Err != nil && ue.Err != err {
		redacted.Err = redactURLError(ue.Err)
	}
	return &redacted
}

func redactURLString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			return raw[:idx] + "?REDACTED"
		}
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		if strings.EqualFold(k, "api_key") || strings.EqualFold(k, "key") {
			q.Set(k, "REDACTED")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *Client) searchAniList(ctx context.Context, mediaType, query string) ([]LookupResult, error) {
	aniType := "ANIME"
	if mediaType == "manga" {
		aniType = "MANGA"
	}

	const gqlQuery = `query ($search: String, $type: MediaType) {
		Page(page: 1, perPage: 10) {
			media(search: $search, type: $type, sort: SEARCH_MATCH) {
				id
				title { english romaji native }
				description(asHtml: false)
				genres
				seasonYear
				startDate { year }
				episodes
				chapters
				volumes
				coverImage { extraLarge large }
			}
		}
	}`

	payload, err := json.Marshal(map[string]any{
		"query": gqlQuery,
		"variables": map[string]string{
			"search": query,
			"type":   aniType,
		},
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoints.AniList, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	var resp struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data struct {
			Page struct {
				Media []struct {
					ID    int64 `json:"id"`
					Title struct {
						English string `json:"english"`
						Romaji  string `json:"romaji"`
						Native  string `json:"native"`
					} `json:"title"`
					Description string   `json:"description"`
					Genres      []string `json:"genres"`
					SeasonYear  int      `json:"seasonYear"`
					StartDate   struct {
						Year int `json:"year"`
					} `json:"startDate"`
					Episodes   int `json:"episodes"`
					Chapters   int `json:"chapters"`
					Volumes    int `json:"volumes"`
					CoverImage struct {
						ExtraLarge string `json:"extraLarge"`
						Large      string `json:"large"`
					} `json:"coverImage"`
				} `json:"media"`
			} `json:"Page"`
		} `json:"data"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, err
	}
	if len(resp.Errors) > 0 && len(resp.Data.Page.Media) == 0 {
		return nil, fmt.Errorf("anilist error: %s", resp.Errors[0].Message)
	}

	out := make([]LookupResult, 0, len(resp.Data.Page.Media))
	for _, m := range resp.Data.Page.Media {
		if m.ID <= 0 {
			continue
		}
		year := m.SeasonYear
		if year == 0 {
			year = m.StartDate.Year
		}
		var lengthLabel string
		if mediaType == "anime" && m.Episodes > 0 {
			lengthLabel = fmt.Sprintf("%d eps", m.Episodes)
		} else if mediaType == "manga" {
			if m.Chapters > 0 {
				lengthLabel = fmt.Sprintf("%d ch", m.Chapters)
			} else if m.Volumes > 0 {
				lengthLabel = fmt.Sprintf("%d vol", m.Volumes)
			}
		}
		poster := strings.TrimSpace(m.CoverImage.ExtraLarge)
		if poster == "" {
			poster = strings.TrimSpace(m.CoverImage.Large)
		}
		out = append(out, LookupResult{
			ExternalSource: "anilist",
			ExternalID:     strconv.FormatInt(m.ID, 10),
			MediaType:      mediaType,
			TitleEN:        strings.TrimSpace(m.Title.English),
			TitleJA:        strings.TrimSpace(m.Title.Native),
			TitleRomaji:    strings.TrimSpace(m.Title.Romaji),
			SynopsisEN:     cleanSynopsis(m.Description),
			Genres:         cleanGenres(m.Genres, 0),
			ReleaseYear:    year,
			LengthLabel:    lengthLabel,
			PosterURL:      poster,
		})
	}
	return out, nil
}

func (c *Client) searchTMDB(ctx context.Context, mediaType, query string) ([]LookupResult, error) {
	apiKey, err := c.getSetting(ctx, "tmdb_api_key")
	if err != nil {
		return nil, err
	}
	if apiKey == "" {
		return nil, fmt.Errorf("%w: tmdb_api_key", ErrAPIKeyNotConfigured)
	}

	path := "/search/movie"
	if mediaType == "series" {
		path = "/search/tv"
	}

	u, err := url.Parse(strings.TrimRight(c.endpoints.TMDB, "/") + path)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("query", query)
	q.Set("include_adult", "false")
	q.Set("language", "en-US")
	useBearer := strings.HasPrefix(apiKey, "eyJ")
	if !useBearer {
		q.Set("api_key", apiKey)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if useBearer {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	var resp struct {
		Results []struct {
			ID               int64  `json:"id"`
			Title            string `json:"title"`
			Name             string `json:"name"`
			OriginalTitle    string `json:"original_title"`
			OriginalName     string `json:"original_name"`
			OriginalLanguage string `json:"original_language"`
			Overview         string `json:"overview"`
			ReleaseDate      string `json:"release_date"`
			FirstAirDate     string `json:"first_air_date"`
			PosterPath       string `json:"poster_path"`
			GenreIDs         []int  `json:"genre_ids"`
		} `json:"results"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, err
	}

	limit := min(len(resp.Results), maxUpstreamResults)
	out := make([]LookupResult, 0, limit)
	for _, item := range resp.Results[:limit] {
		if item.ID <= 0 {
			continue
		}
		titleEN := strings.TrimSpace(item.Title)
		if titleEN == "" {
			titleEN = strings.TrimSpace(item.Name)
		}
		origTitle := strings.TrimSpace(item.OriginalTitle)
		if origTitle == "" {
			origTitle = strings.TrimSpace(item.OriginalName)
		}
		var titleJA, titleAR string
		switch strings.ToLower(item.OriginalLanguage) {
		case "ja":
			titleJA = origTitle
		case "ar":
			titleAR = origTitle
		}
		dateStr := item.ReleaseDate
		if dateStr == "" {
			dateStr = item.FirstAirDate
		}
		var poster string
		if p := strings.TrimSpace(item.PosterPath); p != "" {
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			poster = "https://image.tmdb.org/t/p/w500" + p
		}
		out = append(out, LookupResult{
			ExternalSource: "tmdb",
			ExternalID:     strconv.FormatInt(item.ID, 10),
			MediaType:      mediaType,
			TitleEN:        titleEN,
			TitleJA:        titleJA,
			TitleAR:        titleAR,
			SynopsisEN:     strings.TrimSpace(item.Overview),
			Genres:         mapTMDBGenres(item.GenreIDs),
			ReleaseYear:    parseYearPrefix(dateStr),
			PosterURL:      poster,
		})
	}
	return out, nil
}

func (c *Client) searchRAWG(ctx context.Context, query string) ([]LookupResult, error) {
	apiKey, err := c.getSetting(ctx, "rawg_api_key")
	if err != nil {
		return nil, err
	}
	if apiKey == "" {
		return nil, fmt.Errorf("%w: rawg_api_key", ErrAPIKeyNotConfigured)
	}

	u, err := url.Parse(strings.TrimRight(c.endpoints.RAWG, "/") + "/games")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("key", apiKey)
	q.Set("search", query)
	q.Set("page_size", strconv.Itoa(maxUpstreamResults))
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Results []struct {
			ID              int64  `json:"id"`
			Name            string `json:"name"`
			Released        string `json:"released"`
			BackgroundImage string `json:"background_image"`
			Playtime        int    `json:"playtime"`
			DescriptionRaw  string `json:"description_raw"`
			Genres          []struct {
				Name string `json:"name"`
			} `json:"genres"`
		} `json:"results"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, err
	}

	limit := min(len(resp.Results), maxUpstreamResults)
	out := make([]LookupResult, 0, limit)
	for _, item := range resp.Results[:limit] {
		if item.ID <= 0 {
			continue
		}
		var genres []string
		for _, g := range item.Genres {
			if name := strings.TrimSpace(g.Name); name != "" {
				genres = append(genres, name)
			}
		}
		var lengthLabel string
		if item.Playtime > 0 {
			lengthLabel = fmt.Sprintf("~%dh", item.Playtime)
		}
		out = append(out, LookupResult{
			ExternalSource: "rawg",
			ExternalID:     strconv.FormatInt(item.ID, 10),
			MediaType:      "game",
			TitleEN:        strings.TrimSpace(item.Name),
			SynopsisEN:     strings.TrimSpace(item.DescriptionRaw),
			Genres:         genres,
			ReleaseYear:    parseYearPrefix(item.Released),
			LengthLabel:    lengthLabel,
			PosterURL:      strings.TrimSpace(item.BackgroundImage),
		})
	}
	return out, nil
}

func (c *Client) searchOpenLibrary(ctx context.Context, query string) ([]LookupResult, error) {
	u, err := url.Parse(strings.TrimRight(c.endpoints.OpenLibrary, "/") + "/search.json")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("limit", strconv.Itoa(maxUpstreamResults))
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Docs []struct {
			Key                string          `json:"key"`
			Title              string          `json:"title"`
			FirstPublishYear   int             `json:"first_publish_year"`
			NumberOfPagesMedia int             `json:"number_of_pages_median"`
			CoverI             int64           `json:"cover_i"`
			Subject            []string        `json:"subject"`
			FirstSentence      json.RawMessage `json:"first_sentence"`
		} `json:"docs"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, err
	}

	limit := min(len(resp.Docs), maxUpstreamResults)
	out := make([]LookupResult, 0, limit)
	for _, doc := range resp.Docs[:limit] {
		extID := strings.TrimPrefix(strings.TrimSpace(doc.Key), "/works/")
		if extID == "" {
			continue
		}
		var lengthLabel string
		if doc.NumberOfPagesMedia > 0 {
			lengthLabel = fmt.Sprintf("%d pages", doc.NumberOfPagesMedia)
		}
		var poster string
		if doc.CoverI > 0 {
			poster = fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg", doc.CoverI)
		}
		out = append(out, LookupResult{
			ExternalSource: "openlibrary",
			ExternalID:     extID,
			MediaType:      "book",
			TitleEN:        strings.TrimSpace(doc.Title),
			SynopsisEN:     extractFirstSentence(doc.FirstSentence),
			Genres:         cleanGenres(doc.Subject, 5),
			ReleaseYear:    doc.FirstPublishYear,
			LengthLabel:    lengthLabel,
			PosterURL:      poster,
		})
	}
	return out, nil
}

func cleanSynopsis(raw string) string {
	if raw == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		"<br />", "\n",
		"<br/>", "\n",
		"<br>", "\n",
		"<BR />", "\n",
		"<BR/>", "\n",
		"<BR>", "\n",
	)
	s := replacer.Replace(raw)
	var b strings.Builder
	b.Grow(len(s))
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(html.UnescapeString(b.String()))
}

func cleanGenres(in []string, limit int) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	for _, g := range in {
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func parseYearPrefix(dateStr string) int {
	dateStr = strings.TrimSpace(dateStr)
	if len(dateStr) < 4 {
		return 0
	}
	y, err := strconv.Atoi(dateStr[:4])
	if err != nil || y < 1000 || y > 3000 {
		return 0
	}
	return y
}

func extractFirstSentence(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return strings.TrimSpace(single)
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return strings.TrimSpace(list[0])
	}
	return ""
}

var tmdbGenreNames = map[int]string{
	12: "Adventure", 14: "Fantasy", 16: "Animation", 18: "Drama", 27: "Horror",
	28: "Action", 35: "Comedy", 36: "History", 37: "Western", 53: "Thriller",
	80: "Crime", 99: "Documentary", 878: "Science Fiction", 9648: "Mystery",
	10402: "Music", 10749: "Romance", 10751: "Family", 10752: "War",
	10759: "Action & Adventure", 10762: "Kids", 10763: "News", 10764: "Reality",
	10765: "Sci-Fi & Fantasy", 10766: "Soap", 10767: "Talk", 10768: "War & Politics",
	10770: "TV Movie",
}

func mapTMDBGenres(ids []int) []string {
	if len(ids) == 0 {
		return nil
	}
	var out []string
	for _, id := range ids {
		if name, ok := tmdbGenreNames[id]; ok {
			out = append(out, name)
		}
	}
	return out
}
