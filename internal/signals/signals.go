// Package signals gathers third-party content information for a work so
// moderators (and the Gemini pre-review) can rate it from evidence instead of
// memory: AniList community tags, Kitsu age ratings, TMDB certifications and
// keywords, DoesTheDogDie community warnings, and Kurdish titles from Wikidata.
// Every source is optional and best-effort; a failing source is skipped.
package signals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxBody         = 4 << 20
	cacheTTL        = 7 * 24 * time.Hour
	failedCacheTTL  = time.Hour
	cacheVersion    = "v1"
	minTagRank      = 50
	maxTags         = 25
	maxKeywords     = 30
	maxWarnings     = 30
	userAgent       = "Parezraw/1.0 (Kurdish media classification catalog)"
	defaultTimeout  = 15 * time.Second
	dddAttribution  = "Powered by DoesTheDogDie.com"
	dddHomepage     = "https://www.doesthedogdie.com"
	wikidataSPARQL  = "https://query.wikidata.org/sparql"
	wikidataAPI     = "https://www.wikidata.org/w/api.php"
	anilistGraphQL  = "https://graphql.anilist.co"
	kitsuAPI        = "https://kitsu.io/api/edge"
	tmdbAPI         = "https://api.themoviedb.org/3"
	dddAPI          = "https://www.doesthedogdie.com/api/v3"
	preferredCountr = "US,GB,DE,FR,TR,IQ,IR,SA,AE"
)

// Tag is an AniList community tag; Rank is how strongly voters say it applies (0-100).
type Tag struct {
	Name     string `json:"name"`
	Rank     int    `json:"rank"`
	Category string `json:"category"`
	Adult    bool   `json:"adult,omitempty"`
	Spoiler  bool   `json:"spoiler,omitempty"`
}

// Certification is an official age rating in one country (TMDB).
type Certification struct {
	Country string `json:"country"`
	Rating  string `json:"rating"`
}

// Warning is a DoesTheDogDie community topic with yes/no votes.
type Warning struct {
	Topic    string `json:"topic"`
	Yes      int    `json:"yes"`
	No       int    `json:"no"`
	Severity string `json:"severity,omitempty"`
}

// KurdishTitles are labels from Wikidata (empty when Wikidata has none).
type KurdishTitles struct {
	CKB string `json:"ckb,omitempty"`
	KMR string `json:"kmr,omitempty"`
}

// Signals is everything found for one work.
type Signals struct {
	IsAdult        bool            `json:"is_adult,omitempty"`
	Tags           []Tag           `json:"tags,omitempty"`
	AgeRating      string          `json:"age_rating,omitempty"`
	AgeRatingGuide string          `json:"age_rating_guide,omitempty"`
	Certifications []Certification `json:"certifications,omitempty"`
	Keywords       []string        `json:"keywords,omitempty"`
	Warnings       []Warning       `json:"warnings,omitempty"`
	WarningsURL    string          `json:"warnings_url,omitempty"`
	Attribution    string          `json:"attribution,omitempty"`
	AttributionURL string          `json:"attribution_url,omitempty"`
	Titles         KurdishTitles   `json:"kurdish_titles"`
	Sources        []string        `json:"sources,omitempty"`
	FetchedAt      time.Time       `json:"fetched_at"`
}

// Empty reports whether nothing useful was found.
func (s *Signals) Empty() bool {
	return s == nil || (!s.IsAdult && len(s.Tags) == 0 && s.AgeRating == "" && len(s.Certifications) == 0 &&
		len(s.Keywords) == 0 && len(s.Warnings) == 0 && s.Titles.CKB == "" && s.Titles.KMR == "")
}

// Work identifies what to look up.
type Work struct {
	MediaType   string // anime, manga, movie, series, game, book
	Source      string // anilist, tmdb, ...
	ExternalID  string
	Title       string // best English/romaji title, used for DoesTheDogDie search
	ReleaseYear int
}

type settingsGetter interface {
	Get(ctx context.Context, key string) (string, error)
}

// Cache matches ai.Cache (api_cache table).
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, payload []byte, expiresAt time.Time) error
}

// Endpoints lets tests point each source at a fake server.
type Endpoints struct {
	AniList, Kitsu, TMDB, DDD, WikidataSPARQL, WikidataAPI string
}

// Client fetches signals.
type Client struct {
	settings settingsGetter
	cache    Cache
	http     *http.Client
	ep       Endpoints
	now      func() time.Time
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithEndpoints overrides upstream URLs (tests).
func WithEndpoints(ep Endpoints) Option {
	return func(c *Client) {
		set := func(dst *string, v string) {
			if v != "" {
				*dst = strings.TrimRight(v, "/")
			}
		}
		set(&c.ep.AniList, ep.AniList)
		set(&c.ep.Kitsu, ep.Kitsu)
		set(&c.ep.TMDB, ep.TMDB)
		set(&c.ep.DDD, ep.DDD)
		set(&c.ep.WikidataSPARQL, ep.WikidataSPARQL)
		set(&c.ep.WikidataAPI, ep.WikidataAPI)
	}
}

// NewClient builds a Client; cache may be nil.
func NewClient(settings settingsGetter, cache Cache, opts ...Option) *Client {
	c := &Client{
		settings: settings,
		cache:    cache,
		http:     &http.Client{Timeout: defaultTimeout},
		ep: Endpoints{
			AniList: anilistGraphQL, Kitsu: kitsuAPI, TMDB: tmdbAPI, DDD: dddAPI,
			WikidataSPARQL: wikidataSPARQL, WikidataAPI: wikidataAPI,
		},
		now: time.Now,
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

func (c *Client) setting(ctx context.Context, key string) string {
	if c.settings == nil {
		return ""
	}
	v, err := c.settings.Get(ctx, key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

// Supported reports whether any source can say something about this work.
func Supported(w Work) bool {
	if strings.TrimSpace(w.ExternalID) == "" {
		return false
	}
	switch w.Source {
	case "anilist":
		return w.MediaType == "anime" || w.MediaType == "manga"
	case "tmdb":
		return w.MediaType == "movie" || w.MediaType == "series"
	}
	return false
}

// Fetch gathers all signals for w (cached for a week; refresh bypasses the cache).
func (c *Client) Fetch(ctx context.Context, w Work, refresh bool) (*Signals, error) {
	if !Supported(w) {
		return &Signals{}, nil
	}
	key := fmt.Sprintf("signals:%s:%s:%s:%s", cacheVersion, w.Source, w.MediaType, w.ExternalID)
	if c.cache != nil && !refresh {
		if raw, ok, err := c.cache.Get(ctx, key); err == nil && ok {
			var s Signals
			if json.Unmarshal(raw, &s) == nil {
				return &s, nil
			}
		}
	}

	s := &Signals{FetchedAt: c.now().UTC()}
	var mu sync.Mutex
	var wg sync.WaitGroup
	failed := false
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := fn()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if !errors.Is(err, errSkip) {
					failed = true
					log.Printf("signals %s %s/%s: %v", name, w.Source, w.ExternalID, err)
				}
				return
			}
			s.Sources = append(s.Sources, name)
		}()
	}

	switch w.Source {
	case "anilist":
		// AniList first: it yields the MAL id used by Wikidata as a fallback.
		var malID int
		var tags []Tag
		var adult bool
		if err := c.anilist(ctx, w, &tags, &adult, &malID); err != nil {
			failed = true
			log.Printf("signals anilist %s: %v", w.ExternalID, err)
		} else {
			s.Tags, s.IsAdult = tags, adult
			s.Sources = append(s.Sources, "anilist")
		}
		run("kitsu", func() error {
			r, g, err := c.kitsu(ctx, w)
			mu.Lock()
			s.AgeRating, s.AgeRatingGuide = r, g
			mu.Unlock()
			return err
		})
		run("wikidata", func() error {
			t, err := c.wikidataByIDs(ctx, w, malID)
			mu.Lock()
			s.Titles = t
			mu.Unlock()
			return err
		})
		run("doesthedogdie", func() error { return c.ddd(ctx, w, s, &mu) })
	case "tmdb":
		run("tmdb", func() error {
			certs, kws, wikidataID, err := c.tmdb(ctx, w)
			if err != nil {
				return err
			}
			mu.Lock()
			s.Certifications, s.Keywords = certs, kws
			mu.Unlock()
			if wikidataID != "" {
				if t, err := c.wikidataLabels(ctx, wikidataID, w.Title); err == nil {
					mu.Lock()
					s.Titles = t
					mu.Unlock()
				}
			}
			return nil
		})
		run("doesthedogdie", func() error { return c.ddd(ctx, w, s, &mu) })
	}
	wg.Wait()
	sort.Strings(s.Sources)

	if c.cache != nil {
		ttl := cacheTTL
		if failed {
			ttl = failedCacheTTL // retry sooner when a source was down
		}
		if raw, err := json.Marshal(s); err == nil {
			_ = c.cache.Put(ctx, key, raw, c.now().Add(ttl))
		}
	}
	return s, nil
}

// errSkip marks a source that has nothing to do (no key, no match); not a failure.
var errSkip = errors.New("skipped")

func (c *Client) do(req *http.Request, out any) error {
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("%s %s: %w", ue.Op, redact(ue.URL), ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errSkip
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out)
}

func redact(raw string) string {
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		return raw[:i] + "?…"
	}
	return raw
}

// ---- AniList ----

func (c *Client) anilist(ctx context.Context, w Work, tags *[]Tag, adult *bool, malID *int) error {
	id, err := strconv.Atoi(w.ExternalID)
	if err != nil {
		return errSkip
	}
	typ := "ANIME"
	if w.MediaType == "manga" {
		typ = "MANGA"
	}
	body, _ := json.Marshal(map[string]any{
		"query":     `query($id:Int,$type:MediaType){Media(id:$id,type:$type){idMal isAdult tags{name rank category isAdult isMediaSpoiler}}}`,
		"variables": map[string]any{"id": id, "type": typ},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ep.AniList, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	var out struct {
		Data struct {
			Media *struct {
				IDMal   int  `json:"idMal"`
				IsAdult bool `json:"isAdult"`
				Tags    []struct {
					Name     string `json:"name"`
					Rank     int    `json:"rank"`
					Category string `json:"category"`
					IsAdult  bool   `json:"isAdult"`
					Spoiler  bool   `json:"isMediaSpoiler"`
				} `json:"tags"`
			} `json:"Media"`
		} `json:"data"`
	}
	if err := c.do(req, &out); err != nil {
		return err
	}
	m := out.Data.Media
	if m == nil {
		return errSkip
	}
	*adult, *malID = m.IsAdult, m.IDMal
	for _, t := range m.Tags {
		if t.Rank < minTagRank {
			continue
		}
		*tags = append(*tags, Tag{Name: t.Name, Rank: t.Rank, Category: t.Category, Adult: t.IsAdult, Spoiler: t.Spoiler})
	}
	sort.SliceStable(*tags, func(i, j int) bool { return (*tags)[i].Rank > (*tags)[j].Rank })
	if len(*tags) > maxTags {
		*tags = (*tags)[:maxTags]
	}
	return nil
}

// ---- Kitsu (age rating) ----

func (c *Client) kitsu(ctx context.Context, w Work) (rating, guide string, err error) {
	site := "anilist/anime"
	if w.MediaType == "manga" {
		site = "anilist/manga"
	}
	q := url.Values{}
	q.Set("filter[externalSite]", site)
	q.Set("filter[externalId]", w.ExternalID)
	q.Set("include", "item")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.Kitsu+"/mappings?"+q.Encode(), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/vnd.api+json")
	var out struct {
		Included []struct {
			Attributes struct {
				AgeRating      string `json:"ageRating"`
				AgeRatingGuide string `json:"ageRatingGuide"`
				NSFW           bool   `json:"nsfw"`
			} `json:"attributes"`
		} `json:"included"`
	}
	if err := c.do(req, &out); err != nil {
		return "", "", err
	}
	if len(out.Included) == 0 {
		return "", "", errSkip
	}
	a := out.Included[0].Attributes
	rating = a.AgeRating
	if a.NSFW && rating == "" {
		rating = "R18"
	}
	return rating, a.AgeRatingGuide, nil
}

// ---- TMDB ----

func (c *Client) tmdb(ctx context.Context, w Work) (certs []Certification, keywords []string, wikidataID string, err error) {
	key := c.setting(ctx, "tmdb_api_key")
	if key == "" {
		return nil, nil, "", errSkip
	}
	if _, err := strconv.Atoi(w.ExternalID); err != nil {
		return nil, nil, "", errSkip
	}
	kind, appendTo := "movie", "release_dates,keywords,external_ids"
	if w.MediaType == "series" {
		kind, appendTo = "tv", "content_ratings,keywords,external_ids"
	}
	q := url.Values{}
	q.Set("api_key", key)
	q.Set("append_to_response", appendTo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.TMDB+"/"+kind+"/"+w.ExternalID+"?"+q.Encode(), nil)
	if err != nil {
		return nil, nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	var out struct {
		ReleaseDates struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Dates   []struct {
					Certification string `json:"certification"`
				} `json:"release_dates"`
			} `json:"results"`
		} `json:"release_dates"`
		ContentRatings struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Rating  string `json:"rating"`
			} `json:"results"`
		} `json:"content_ratings"`
		Keywords struct {
			Keywords []struct {
				Name string `json:"name"`
			} `json:"keywords"` // movies
			Results []struct {
				Name string `json:"name"`
			} `json:"results"` // tv
		} `json:"keywords"`
		ExternalIDs struct {
			WikidataID string `json:"wikidata_id"`
		} `json:"external_ids"`
	}
	if err := c.do(req, &out); err != nil {
		return nil, nil, "", err
	}
	byCountry := map[string]string{}
	for _, r := range out.ReleaseDates.Results {
		for _, d := range r.Dates {
			if cert := strings.TrimSpace(d.Certification); cert != "" {
				byCountry[r.Country] = cert
				break
			}
		}
	}
	for _, r := range out.ContentRatings.Results {
		if v := strings.TrimSpace(r.Rating); v != "" {
			byCountry[r.Country] = v
		}
	}
	certs = pickCertifications(byCountry)
	for _, k := range out.Keywords.Keywords {
		keywords = append(keywords, k.Name)
	}
	for _, k := range out.Keywords.Results {
		keywords = append(keywords, k.Name)
	}
	if len(keywords) > maxKeywords {
		keywords = keywords[:maxKeywords]
	}
	return certs, keywords, out.ExternalIDs.WikidataID, nil
}

// pickCertifications keeps preferred countries first, then up to 8 in total.
func pickCertifications(byCountry map[string]string) []Certification {
	var out []Certification
	seen := map[string]bool{}
	for _, cc := range strings.Split(preferredCountr, ",") {
		if r, ok := byCountry[cc]; ok {
			out = append(out, Certification{Country: cc, Rating: r})
			seen[cc] = true
		}
	}
	rest := make([]string, 0, len(byCountry))
	for cc := range byCountry {
		if !seen[cc] {
			rest = append(rest, cc)
		}
	}
	sort.Strings(rest)
	for _, cc := range rest {
		if len(out) >= 8 {
			break
		}
		out = append(out, Certification{Country: cc, Rating: byCountry[cc]})
	}
	return out
}

// ---- DoesTheDogDie ----

func (c *Client) ddd(ctx context.Context, w Work, s *Signals, mu *sync.Mutex) error {
	key := c.setting(ctx, "dtdd_api_key")
	if key == "" {
		return errSkip
	}
	q := url.Values{}
	if w.Source == "tmdb" {
		q.Set("tmdb", w.ExternalID)
	} else {
		title := strings.TrimSpace(w.Title)
		if title == "" {
			return errSkip
		}
		if w.ReleaseYear > 0 {
			title += " " + strconv.Itoa(w.ReleaseYear)
		}
		q.Set("q", title)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.DDD+"/items?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-KEY", key)
	var items []struct {
		ID           int    `json:"id"`
		Name         string `json:"name"`
		ReleaseYear  int    `json:"releaseYear"`
		ItemTypeName string `json:"itemTypeName"`
		TMDBID       int    `json:"tmdbId"`
	}
	if err := c.do(req, &items); err != nil {
		return err
	}
	itemID := 0
	wantType := map[string]string{"movie": "Movie", "series": "TV", "anime": "", "manga": "Book"}[w.MediaType]
	for _, it := range items {
		if w.Source == "tmdb" {
			if strconv.Itoa(it.TMDBID) == w.ExternalID && (wantType == "" || it.ItemTypeName == wantType) {
				itemID = it.ID
				break
			}
			continue
		}
		// Title search: only trust a result from the same year (±1) and a plausible type.
		if w.ReleaseYear > 0 && (it.ReleaseYear < w.ReleaseYear-1 || it.ReleaseYear > w.ReleaseYear+1) {
			continue
		}
		if w.MediaType == "anime" && it.ItemTypeName != "TV" && it.ItemTypeName != "Movie" {
			continue
		}
		if w.MediaType == "manga" && it.ItemTypeName != "Book" && it.ItemTypeName != "Comic Book" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(it.Name), strings.TrimSpace(w.Title)) {
			continue
		}
		itemID = it.ID
		break
	}
	if itemID == 0 {
		return errSkip
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.ep.DDD+"/items/"+strconv.Itoa(itemID), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-KEY", key)
	var detail struct {
		Stats []struct {
			Topic    string `json:"topicName"`
			Yes      int    `json:"yesSum"`
			No       int    `json:"noSum"`
			Severity *struct {
				Levels   []string `json:"levels"`
				Counts   []int    `json:"counts"`
				Verified *int     `json:"verified"`
			} `json:"severity"`
		} `json:"topicItemStats"`
	}
	if err := c.do(req, &detail); err != nil {
		return err
	}
	var warnings []Warning
	for _, st := range detail.Stats {
		// Keep topics the community mostly confirms, with a few votes behind them.
		if st.Yes < 2 || st.Yes <= st.No {
			continue
		}
		warnings = append(warnings, Warning{Topic: st.Topic, Yes: st.Yes, No: st.No, Severity: severityLabel(st.Severity)})
	}
	sort.SliceStable(warnings, func(i, j int) bool { return warnings[i].Yes > warnings[j].Yes })
	if len(warnings) > maxWarnings {
		warnings = warnings[:maxWarnings]
	}
	mu.Lock()
	s.Warnings = warnings
	s.WarningsURL = dddHomepage + "/media/" + strconv.Itoa(itemID)
	s.Attribution, s.AttributionURL = dddAttribution, dddHomepage
	mu.Unlock()
	return nil
}

func severityLabel(sev *struct {
	Levels   []string `json:"levels"`
	Counts   []int    `json:"counts"`
	Verified *int     `json:"verified"`
}) string {
	if sev == nil || len(sev.Levels) == 0 {
		return ""
	}
	if sev.Verified != nil && *sev.Verified >= 1 && *sev.Verified <= len(sev.Levels) {
		return sev.Levels[*sev.Verified-1]
	}
	best, bestN := -1, 0
	for i, n := range sev.Counts {
		if n > bestN && i < len(sev.Levels) {
			best, bestN = i, n
		}
	}
	if best < 0 {
		return ""
	}
	return sev.Levels[best]
}

// ---- Wikidata (Kurdish titles) ----

// KurdishTitlesFor returns Wikidata Kurdish labels for a lookup result (used by the submit form).
func (c *Client) KurdishTitlesFor(ctx context.Context, w Work) (KurdishTitles, error) {
	if !Supported(w) {
		return KurdishTitles{}, nil
	}
	key := fmt.Sprintf("kutitles:%s:%s:%s:%s", cacheVersion, w.Source, w.MediaType, w.ExternalID)
	if c.cache != nil {
		if raw, ok, err := c.cache.Get(ctx, key); err == nil && ok {
			var t KurdishTitles
			if json.Unmarshal(raw, &t) == nil {
				return t, nil
			}
		}
	}
	var t KurdishTitles
	var err error
	switch w.Source {
	case "anilist":
		t, err = c.wikidataByIDs(ctx, w, 0)
	case "tmdb":
		prop := "P4947"
		if w.MediaType == "series" {
			prop = "P4983"
		}
		t, err = c.wikidataSPARQL(ctx, fmt.Sprintf(`{ ?item wdt:%s %q. }`, prop, w.ExternalID), w.Title)
	}
	if err != nil && !errors.Is(err, errSkip) {
		return KurdishTitles{}, err
	}
	if c.cache != nil {
		if raw, err := json.Marshal(t); err == nil {
			_ = c.cache.Put(ctx, key, raw, c.now().Add(cacheTTL))
		}
	}
	return t, nil
}

func (c *Client) wikidataByIDs(ctx context.Context, w Work, malID int) (KurdishTitles, error) {
	if _, err := strconv.Atoi(w.ExternalID); err != nil {
		return KurdishTitles{}, errSkip
	}
	aniProp, malProp := "P8729", "P4086"
	if w.MediaType == "manga" {
		aniProp, malProp = "P8731", "P4087"
	}
	where := fmt.Sprintf(`{ ?item wdt:%s %q. }`, aniProp, w.ExternalID)
	if malID > 0 {
		where += fmt.Sprintf(` UNION { ?item wdt:%s %q. }`, malProp, strconv.Itoa(malID))
	}
	return c.wikidataSPARQL(ctx, where, w.Title)
}

// wikidataSPARQL finds items matching where and returns the best Kurdish labels,
// preferring items that actually carry a Sorani label (franchise vs. season items).
func (c *Client) wikidataSPARQL(ctx context.Context, where, englishTitle string) (KurdishTitles, error) {
	query := `SELECT ?item ?ckb ?kmr WHERE { ` + where + `
  OPTIONAL { ?item rdfs:label ?ckb FILTER(LANG(?ckb) = "ckb") }
  OPTIONAL { ?item rdfs:label ?kmr FILTER(LANG(?kmr) IN ("kmr", "ku-latn", "ku")) }
} LIMIT 10`
	q := url.Values{}
	q.Set("query", query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.WikidataSPARQL+"?"+q.Encode(), nil)
	if err != nil {
		return KurdishTitles{}, err
	}
	req.Header.Set("Accept", "application/sparql-results+json")
	var out struct {
		Results struct {
			Bindings []map[string]struct {
				Value string `json:"value"`
			} `json:"bindings"`
		} `json:"results"`
	}
	if err := c.do(req, &out); err != nil {
		return KurdishTitles{}, err
	}
	var t KurdishTitles
	for _, b := range out.Results.Bindings {
		if t.CKB == "" {
			t.CKB = strings.TrimSpace(b["ckb"].Value)
		}
		if t.KMR == "" {
			t.KMR = usefulKurmanji(b["kmr"].Value, englishTitle)
		}
	}
	return t, nil
}

// wikidataLabels reads labels of a known item id (from TMDB external_ids).
func (c *Client) wikidataLabels(ctx context.Context, qid, englishTitle string) (KurdishTitles, error) {
	if !strings.HasPrefix(qid, "Q") {
		return KurdishTitles{}, errSkip
	}
	q := url.Values{}
	q.Set("action", "wbgetentities")
	q.Set("ids", qid)
	q.Set("props", "labels")
	q.Set("languages", "ckb|kmr|ku-latn|ku")
	q.Set("format", "json")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ep.WikidataAPI+"?"+q.Encode(), nil)
	if err != nil {
		return KurdishTitles{}, err
	}
	req.Header.Set("Accept", "application/json")
	var out struct {
		Entities map[string]struct {
			Labels map[string]struct {
				Value string `json:"value"`
			} `json:"labels"`
		} `json:"entities"`
	}
	if err := c.do(req, &out); err != nil {
		return KurdishTitles{}, err
	}
	e := out.Entities[qid]
	t := KurdishTitles{CKB: strings.TrimSpace(e.Labels["ckb"].Value)}
	for _, lang := range []string{"kmr", "ku-latn", "ku"} {
		if v := usefulKurmanji(e.Labels[lang].Value, englishTitle); v != "" {
			t.KMR = v
			break
		}
	}
	return t, nil
}

// usefulKurmanji drops "ku" labels that are just the English title copied over.
func usefulKurmanji(label, englishTitle string) string {
	label = strings.TrimSpace(label)
	if label == "" || strings.EqualFold(label, strings.TrimSpace(englishTitle)) {
		return ""
	}
	return label
}
