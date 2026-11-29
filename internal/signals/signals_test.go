package signals

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSettings map[string]string

func (f fakeSettings) Get(_ context.Context, k string) (string, error) { return f[k], nil }

type memCache struct{ m map[string][]byte }

func (c *memCache) Get(_ context.Context, k string) ([]byte, bool, error) {
	v, ok := c.m[k]
	return v, ok, nil
}
func (c *memCache) Put(_ context.Context, k string, v []byte, _ time.Time) error {
	c.m[k] = v
	return nil
}

func fakeUpstream(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		switch {
		case r.URL.Path == "/anilist":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"id":16498`) {
				t.Errorf("anilist query missing id: %s", body)
			}
			_, _ = io.WriteString(w, `{"data":{"Media":{"idMal":16498,"isAdult":false,"tags":[
				{"name":"Gore","rank":90,"category":"Theme-Other","isAdult":false,"isMediaSpoiler":false},
				{"name":"Minor","rank":20,"category":"x","isAdult":false,"isMediaSpoiler":false},
				{"name":"Nudity","rank":60,"category":"Sexual Content","isAdult":true,"isMediaSpoiler":false}]}}}`)
		case r.URL.Path == "/kitsu/mappings":
			if r.URL.Query().Get("filter[externalSite]") != "anilist/anime" {
				t.Errorf("kitsu site %q", r.URL.Query().Get("filter[externalSite]"))
			}
			_, _ = io.WriteString(w, `{"included":[{"attributes":{"ageRating":"R","ageRatingGuide":"Violence, Profanity","nsfw":false}}]}`)
		case r.URL.Path == "/sparql":
			q := r.URL.Query().Get("query")
			if !strings.Contains(q, `wdt:P8729 "16498"`) || !strings.Contains(q, `wdt:P4086 "16498"`) {
				t.Errorf("sparql should use AniList and MAL ids: %s", q)
			}
			_, _ = io.WriteString(w, `{"results":{"bindings":[{"item":{"value":"Q1"}},{"item":{"value":"Q2"},"ckb":{"value":"هێرشی تایتانەکان"},"kmr":{"value":"Attack on Titan"}}]}}`)
		case r.URL.Path == "/ddd/items" && r.URL.Query().Get("q") != "":
			if r.Header.Get("X-API-KEY") != "dk" {
				t.Errorf("ddd key header missing")
			}
			_, _ = io.WriteString(w, `[{"id":5,"name":"Attack on Titan","releaseYear":2009,"itemTypeName":"TV"},{"id":7,"name":"Attack on Titan","releaseYear":2013,"itemTypeName":"TV"}]`)
		case r.URL.Path == "/ddd/items/7":
			_, _ = io.WriteString(w, `{"id":7,"topicItemStats":[
				{"topicName":"there's blood/gore","yesSum":40,"noSum":2,"severity":{"levels":["Mild","Depicted","Severe"],"counts":[1,3,9],"verified":null}},
				{"topicName":"a dog dies","yesSum":1,"noSum":9,"severity":null},
				{"topicName":"someone is burned alive","yesSum":12,"noSum":1,"severity":{"levels":["Implied","Depicted"],"counts":[0,0],"verified":1}}]}`)
		case strings.HasPrefix(r.URL.Path, "/tmdb/movie/603"):
			if r.URL.Query().Get("api_key") != "tk" || !strings.Contains(r.URL.Query().Get("append_to_response"), "release_dates") {
				t.Errorf("tmdb query %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"release_dates":{"results":[{"iso_3166_1":"BR","release_dates":[{"certification":""},{"certification":"14"}]},{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]},
				"keywords":{"keywords":[{"name":"artificial intelligence"},{"name":"dystopia"}]},"external_ids":{"wikidata_id":"Q83495"}}`)
		case r.URL.Path == "/wapi":
			if r.URL.Query().Get("ids") != "Q83495" {
				t.Errorf("wbgetentities ids %q", r.URL.Query().Get("ids"))
			}
			_, _ = io.WriteString(w, `{"entities":{"Q83495":{"labels":{"ckb":{"value":"ماتریکس"},"ku":{"value":"The Matrix"}}}}}`)
		case r.URL.Path == "/ddd/items" && r.URL.Query().Get("tmdb") == "603":
			_, _ = io.WriteString(w, `[{"id":9,"name":"The Matrix","releaseYear":1999,"itemTypeName":"Movie","tmdbId":603}]`)
		case r.URL.Path == "/ddd/items/9":
			_, _ = io.WriteString(w, `{"id":9,"topicItemStats":[{"topicName":"there are guns","yesSum":30,"noSum":0,"severity":null}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.String())
			w.WriteHeader(http.StatusTeapot)
		}
	}))
}

func newTestClient(srv *httptest.Server, settings fakeSettings, cache Cache) *Client {
	return NewClient(settings, cache, WithEndpoints(Endpoints{
		AniList: srv.URL + "/anilist", Kitsu: srv.URL + "/kitsu", TMDB: srv.URL + "/tmdb",
		DDD: srv.URL + "/ddd", WikidataSPARQL: srv.URL + "/sparql", WikidataAPI: srv.URL + "/wapi",
	}))
}

func TestFetchAniListGathersAllSourcesAndCaches(t *testing.T) {
	var hits int32
	srv := fakeUpstream(t, &hits)
	defer srv.Close()
	cache := &memCache{m: map[string][]byte{}}
	c := newTestClient(srv, fakeSettings{"dtdd_api_key": "dk"}, cache)

	w := Work{MediaType: "anime", Source: "anilist", ExternalID: "16498", Title: "Attack on Titan", ReleaseYear: 2013}
	s, err := c.Fetch(context.Background(), w, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Tags) != 2 || s.Tags[0].Name != "Gore" || !s.Tags[1].Adult {
		t.Fatalf("tags (rank>=50, sorted): %+v", s.Tags)
	}
	if s.AgeRating != "R" || s.AgeRatingGuide != "Violence, Profanity" {
		t.Fatalf("kitsu: %q %q", s.AgeRating, s.AgeRatingGuide)
	}
	if s.Titles.CKB != "هێرشی تایتانەکان" || s.Titles.KMR != "" {
		t.Fatalf("titles (English-copy ku label dropped): %+v", s.Titles)
	}
	if len(s.Warnings) != 2 || s.Warnings[0].Topic != "there's blood/gore" || s.Warnings[0].Severity != "Severe" || s.Warnings[1].Severity != "Implied" {
		t.Fatalf("warnings (yes>no, year-matched item 7, severity): %+v", s.Warnings)
	}
	if s.Attribution != "Powered by DoesTheDogDie.com" || !strings.HasSuffix(s.WarningsURL, "/media/7") {
		t.Fatalf("DDD attribution/link required: %q %q", s.Attribution, s.WarningsURL)
	}
	if strings.Join(s.Sources, ",") != "anilist,doesthedogdie,kitsu,wikidata" {
		t.Fatalf("sources %v", s.Sources)
	}

	before := atomic.LoadInt32(&hits)
	if _, err := c.Fetch(context.Background(), w, false); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&hits) != before {
		t.Fatal("second fetch must come from cache")
	}
	if _, err := c.Fetch(context.Background(), w, true); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&hits) == before {
		t.Fatal("refresh must bypass the cache")
	}
}

func TestFetchTMDBMovie(t *testing.T) {
	var hits int32
	srv := fakeUpstream(t, &hits)
	defer srv.Close()
	c := newTestClient(srv, fakeSettings{"tmdb_api_key": "tk", "dtdd_api_key": "dk"}, nil)
	s, err := c.Fetch(context.Background(), Work{MediaType: "movie", Source: "tmdb", ExternalID: "603", Title: "The Matrix"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Certifications) != 2 || s.Certifications[0] != (Certification{"US", "R"}) || s.Certifications[1] != (Certification{"BR", "14"}) {
		t.Fatalf("certs (US preferred first, empty skipped): %+v", s.Certifications)
	}
	if len(s.Keywords) != 2 || s.Titles.CKB != "ماتریکس" || s.Titles.KMR != "" {
		t.Fatalf("keywords/titles: %+v %+v", s.Keywords, s.Titles)
	}
	if len(s.Warnings) != 1 || s.Warnings[0].Topic != "there are guns" {
		t.Fatalf("ddd by tmdb id: %+v", s.Warnings)
	}
}

func TestNoKeysSkipsQuietlyAndUnsupported(t *testing.T) {
	var hits int32
	srv := fakeUpstream(t, &hits)
	defer srv.Close()
	c := newTestClient(srv, fakeSettings{}, nil)
	s, err := c.Fetch(context.Background(), Work{MediaType: "movie", Source: "tmdb", ExternalID: "603"}, false)
	if err != nil || !s.Empty() || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("no keys -> no calls, empty signals (hits=%d, %+v, %v)", hits, s, err)
	}
	for _, w := range []Work{{MediaType: "game", Source: "rawg", ExternalID: "1"}, {MediaType: "anime", Source: "anilist"}} {
		if Supported(w) {
			t.Fatalf("%+v should be unsupported", w)
		}
	}
}

// TestLive hits the real public APIs (no keys needed). Run with PAREZRAW_LIVE=1.
func TestLive(t *testing.T) {
	if os.Getenv("PAREZRAW_LIVE") != "1" {
		t.Skip("set PAREZRAW_LIVE=1 to call real APIs")
	}
	c := NewClient(fakeSettings{}, nil)
	s, err := c.Fetch(context.Background(), Work{MediaType: "anime", Source: "anilist", ExternalID: "20", Title: "Naruto", ReleaseYear: 2002}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	t.Logf("%s", b)
	if len(s.Tags) == 0 || s.AgeRating == "" || s.Titles.CKB == "" {
		t.Fatalf("expected tags, Kitsu rating and Sorani title for Naruto")
	}
	kt, err := c.KurdishTitlesFor(context.Background(), Work{MediaType: "movie", Source: "tmdb", ExternalID: "129", Title: "Spirited Away"})
	if err != nil || kt.CKB == "" {
		t.Fatalf("Spirited Away Sorani title: %+v %v", kt, err)
	}
	t.Logf("Spirited Away ckb: %s", kt.CKB)
}
