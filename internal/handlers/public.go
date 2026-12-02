package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
	"parezraw/internal/search"
	"parezraw/internal/templates"
)

const browsePageSize = 24

var (
	allMediaTypes   = []string{"anime", "manga", "movie", "series", "game", "book"}
	posterFileRegex = regexp.MustCompile(`^[0-9]+\.jpg$`)

	localeDisplayNames = map[string]string{
		"ckb": "کوردی (سۆرانی)",
		"kmr": "Kurdî (Kurmancî)",
		"ar":  "العربية",
		"fa":  "فارسی",
		"en":  "English",
		"tr":  "Türkçe",
	}
)

type mediaOption struct {
	Value string
	Label string
	Count int
	Icon  template.HTML
}

type sortOption struct {
	Value string
	Label string
}

type homeView struct {
	templates.BaseData
	BannerText  string
	BannerURL   string
	Featured    []templates.WorkCard
	Works       []templates.WorkCard
	MediaTypes  []mediaOption
	Exceptions  []templates.ExceptionBadge
	SortOptions []sortOption
	MediaType   string
	Exception   string
	StrictClean bool
	Sort        string
	TotalWorks  int
	Page        int
	HasPrev     bool
	HasNext     bool
	PrevPage    int
	NextPage    int
}

type searchView struct {
	templates.BaseData
	Query       string
	HasQuery    bool
	MediaType   string
	Exception   string
	StrictClean bool
	Sort        string
	MediaTypes  []mediaOption
	Exceptions  []templates.ExceptionBadge
	SortOptions []sortOption
	Works       []templates.WorkCard
	Page        int
	HasPrev     bool
	HasNext     bool
	PrevPage    int
	NextPage    int
}

type workFlagItem struct {
	Key         string
	Label       string
	Description string
	Level       int16
	LevelShort  string
	LevelName   string
	Note        string
}

type workDetailView struct {
	templates.BaseData
	Work              catalog.Work
	PrimaryTitle      string
	AltTitles         []string
	MediaLabel        string
	LevelShort        string
	LevelName         string
	LevelDesc         string
	Synopsis          string
	CardJSON          template.JS
	KurdolphinSafeURL string
	Exceptions        []templates.ExceptionBadge
	FlagItems         []workFlagItem
	ReportFlags       []workFlagItem
	Reported          bool
	ReportError       string

	Reviews        []moderation.Review
	MyReview       *moderation.Review
	ReviewFlags    []reviewFlagField
	ReviewSignedIn bool
	ReviewPending  bool
	ReviewError    string
	Exists         bool
}

type guideLevelView struct {
	Level int16
	Short string
	Name  string
	Desc  string
}

type guideCategoryView struct {
	Title string
	Items []workFlagItem
}

type guideView struct {
	templates.BaseData
	Levels     []guideLevelView
	Categories []guideCategoryView
	Exceptions []workFlagItem
}

type errorView struct {
	templates.BaseData
	StatusCode int
	Message    string
}

func (s *server) handleHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mediaType := normalizeMediaTypeFilter(r.URL.Query().Get("type"))
	exception := strings.TrimSpace(r.URL.Query().Get("exception"))
	strict := isTruthyParam(r.URL.Query().Get("strict"))
	sortBy := normalizeSortFilter(r.URL.Query().Get("sort"))
	page := parsePage(r.URL.Query().Get("page"))
	offset := (page - 1) * browsePageSize

	var bannerText, bannerURL string
	if s.deps.Settings != nil {
		if t, err := s.deps.Settings.Get(ctx, "kurdolphin_banner_text"); err == nil {
			bannerText = strings.TrimSpace(t)
		}
		if u, err := s.deps.Settings.Get(ctx, "kurdolphin_banner_url"); err == nil {
			bannerURL = safeHTTPURL(u)
		}
	}

	var featuredWorks []catalog.Work
	var browseWorks []catalog.Work
	var guideFlags []catalog.GuideFlag
	var err error

	if s.deps.Catalog != nil {
		featuredWorks, err = s.deps.Catalog.ListFeatured(ctx, 12)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		browseWorks, err = s.deps.Catalog.ListBrowse(ctx, catalog.BrowseFilter{
			MediaType:   mediaType,
			Exception:   exception,
			StrictClean: strict,
			Sort:        sortBy,
			Limit:       browsePageSize + 1,
			Offset:      offset,
		})
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		guideFlags, err = s.deps.Catalog.ListGuideFlags(ctx, false)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	hasNext := false
	if len(browseWorks) > browsePageSize {
		hasNext = true
		browseWorks = browseWorks[:browsePageSize]
	}

	var typeCounts map[string]int
	if counter, ok := s.deps.Catalog.(browseCounter); ok {
		if c, err := counter.CountBrowseByMediaType(ctx, strict, exception); err == nil {
			typeCounts = c
		}
	}

	loc := i18n.LocaleFromContext(ctx)
	featuredCards := make([]templates.WorkCard, 0, len(featuredWorks))
	for _, fw := range featuredWorks {
		if fw.MaxLevel > 1 || (strict && fw.MaxLevel > 0) {
			continue
		}
		featuredCards = append(featuredCards, s.buildWorkCard(r, fw, guideFlags, false))
	}

	browseCards := make([]templates.WorkCard, 0, len(browseWorks))
	for _, bw := range browseWorks {
		if bw.MaxLevel > 1 || (strict && bw.MaxLevel > 0) {
			continue
		}
		browseCards = append(browseCards, s.buildWorkCard(r, bw, guideFlags, false))
	}

	mediaOpts, totalWorks := s.mediaOptionsWithCounts(loc, typeCounts)
	view := homeView{
		BaseData:    s.baseData(r, "home", ""),
		BannerText:  bannerText,
		BannerURL:   bannerURL,
		Featured:    featuredCards,
		Works:       browseCards,
		MediaTypes:  mediaOpts,
		Exceptions:  s.exceptionOptions(loc, guideFlags),
		SortOptions: s.sortOptions(loc),
		MediaType:   mediaType,
		Exception:   exception,
		StrictClean: strict,
		Sort:        sortBy,
		TotalWorks:  totalWorks,
		Page:        page,
		HasPrev:     page > 1,
		HasNext:     hasNext,
		PrevPage:    page - 1,
		NextPage:    page + 1,
	}
	s.renderer.Render(w, http.StatusOK, "home.html", view)
}

func (s *server) handleRandom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mediaType := normalizeMediaTypeFilter(r.URL.Query().Get("type"))
	exception := strings.TrimSpace(r.URL.Query().Get("exception"))
	strict := isTruthyParam(r.URL.Query().Get("strict"))

	if picker, ok := s.deps.Catalog.(randomWorkPicker); ok {
		wk, err := picker.RandomSafeWork(ctx, mediaType, exception, strict)
		if err == nil && wk != nil && wk.Slug != "" {
			http.Redirect(w, r, s.pagePrefix(ctx)+"/work/"+url.PathEscape(wk.Slug), http.StatusSeeOther)
			return
		}
	}

	dest := s.homeRedirectPath(r)
	q := url.Values{}
	if mediaType != "" {
		q.Set("type", mediaType)
	}
	if exception != "" {
		q.Set("exception", exception)
	}
	if strict {
		q.Set("strict", "1")
	}
	if encoded := q.Encode(); encoded != "" {
		dest += "?" + encoded
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawQuery := strings.TrimSpace(r.URL.Query().Get("q"))
	normQuery := search.Normalize(rawQuery)
	hasQuery := normQuery != ""
	mediaType := normalizeMediaTypeFilter(r.URL.Query().Get("type"))
	exception := strings.TrimSpace(r.URL.Query().Get("exception"))
	strict := isTruthyParam(r.URL.Query().Get("strict"))
	sortBy := normalizeSortFilter(r.URL.Query().Get("sort"))
	page := parsePage(r.URL.Query().Get("page"))
	offset := (page - 1) * browsePageSize

	var works []catalog.Work
	var guideFlags []catalog.GuideFlag
	var err error
	if s.deps.Catalog != nil {
		if hasQuery {
			works, err = s.deps.Catalog.SearchWorks(ctx, catalog.SearchFilter{
				Query:       rawQuery,
				MediaType:   mediaType,
				Exception:   exception,
				StrictClean: strict,
				Sort:        sortBy,
				Limit:       browsePageSize + 1,
				Offset:      offset,
			})
		} else {
			works, err = s.deps.Catalog.ListBrowse(ctx, catalog.BrowseFilter{
				MediaType:   mediaType,
				Exception:   exception,
				StrictClean: strict,
				Sort:        sortBy,
				Limit:       browsePageSize + 1,
				Offset:      offset,
			})
		}
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		guideFlags, err = s.deps.Catalog.ListGuideFlags(ctx, false)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	hasNext := false
	if len(works) > browsePageSize {
		hasNext = true
		works = works[:browsePageSize]
	}

	cards := make([]templates.WorkCard, 0, len(works))
	for _, wk := range works {
		if !hasQuery && wk.MaxLevel > 1 {
			continue
		}
		if strict && wk.MaxLevel > 0 {
			continue
		}
		cards = append(cards, s.buildWorkCard(r, wk, guideFlags, hasQuery && wk.MaxLevel >= 2))
	}

	loc := i18n.LocaleFromContext(ctx)
	view := searchView{
		BaseData:    s.baseData(r, "search", s.t(r, "search.title")),
		Query:       rawQuery,
		HasQuery:    hasQuery,
		MediaType:   mediaType,
		Exception:   exception,
		StrictClean: strict,
		Sort:        sortBy,
		MediaTypes:  s.mediaOptions(loc),
		Exceptions:  s.exceptionOptions(loc, guideFlags),
		SortOptions: s.sortOptions(loc),
		Works:       cards,
		Page:        page,
		HasPrev:     page > 1,
		HasNext:     hasNext,
		PrevPage:    page - 1,
		NextPage:    page + 1,
	}
	s.renderer.Render(w, http.StatusOK, "search.html", view)
}

func (s *server) handleAPISearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawQuery := strings.TrimSpace(r.URL.Query().Get("q"))
	normQuery := search.Normalize(rawQuery)
	mediaType := normalizeMediaTypeFilter(r.URL.Query().Get("type"))
	strict := isTruthyParam(r.URL.Query().Get("strict"))

	limit := 8
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 20 {
		limit = v
	}

	loc := resolveOptionalLocaleParam(r.URL.Query().Get("lang"), i18n.LocaleFromContext(ctx))
	prefix := s.deps.BasePath + localeURLPrefix(loc)

	var works []catalog.Work
	var err error
	if s.deps.Catalog != nil {
		if normQuery != "" {
			works, err = s.deps.Catalog.SearchWorks(ctx, catalog.SearchFilter{
				Query:       rawQuery,
				MediaType:   mediaType,
				StrictClean: strict,
				Limit:       limit,
			})
		} else {
			works, err = s.deps.Catalog.ListBrowse(ctx, catalog.BrowseFilter{
				MediaType:   mediaType,
				StrictClean: strict,
				Limit:       limit,
			})
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "search failed"})
			return
		}
	}

	type searchAPIItem struct {
		ID          int64  `json:"id"`
		Slug        string `json:"slug"`
		Title       string `json:"title"`
		AltTitle    string `json:"alt_title,omitempty"`
		MediaType   string `json:"media_type"`
		MediaLabel  string `json:"media_type_label"`
		ReleaseYear int    `json:"release_year,omitempty"`
		PosterPath  string `json:"poster_path,omitempty"`
		MaxLevel    int16  `json:"max_level"`
		LevelLabel  string `json:"level_label"`
		URL         string `json:"url"`
	}

	items := make([]searchAPIItem, 0, len(works))
	for _, wk := range works {
		if normQuery == "" && wk.MaxLevel > 1 {
			continue
		}
		if strict && wk.MaxLevel > 0 {
			continue
		}
		title, alt := pickLocalizedTitle(loc, wk)
		items = append(items, searchAPIItem{
			ID:          wk.ID,
			Slug:        wk.Slug,
			Title:       title,
			AltTitle:    alt,
			MediaType:   wk.MediaType,
			MediaLabel:  s.tLoc(loc, "media."+wk.MediaType),
			ReleaseYear: wk.ReleaseYear,
			PosterPath:  wk.PosterPath,
			MaxLevel:    wk.MaxLevel,
			LevelLabel:  s.tLoc(loc, fmt.Sprintf("level.%d.short", wk.MaxLevel)),
			URL:         prefix + "/work/" + url.PathEscape(wk.Slug),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"results": items})
}

func (s *server) handleWorkDetail(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}
	slug := chi.URLParam(r, "slug")
	work, err := s.deps.Catalog.GetBySlug(r.Context(), slug)
	if errors.Is(err, catalog.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	guideFlags, err := s.deps.Catalog.ListGuideFlags(r.Context(), false)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	reported := r.URL.Query().Get("reported") == "1"
	view := s.buildWorkDetailView(r, *work, guideFlags, reported, "")
	s.attachReviews(r, &view, *work, guideFlags)
	view.ReviewPending = r.URL.Query().Get("review") == "1"
	view.Exists = r.URL.Query().Get("exists") == "1"
	s.renderer.Render(w, http.StatusOK, "work.html", view)
}

func (s *server) handleCreateReport(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubmitLimiter != nil && !s.deps.SubmitLimiter.Allow(clientIP(r)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}
	if s.deps.Catalog == nil || s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	slug := chi.URLParam(r, "slug")
	work, err := s.deps.Catalog.GetBySlug(r.Context(), slug)
	if errors.Is(err, catalog.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	guideFlags, err := s.deps.Catalog.ListGuideFlags(r.Context(), false)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	reason := strings.TrimSpace(r.PostForm.Get("reason"))
	if reason == "" {
		view := s.buildWorkDetailView(r, *work, guideFlags, false, s.t(r, "error.bad_request"))
		s.renderer.Render(w, http.StatusBadRequest, "work.html", view)
		return
	}

	suggested, err := parseSubmittedFlags(r, guideFlags, false)
	if err != nil {
		view := s.buildWorkDetailView(r, *work, guideFlags, false, s.t(r, "error.bad_request"))
		s.renderer.Render(w, http.StatusBadRequest, "work.html", view)
		return
	}

	var reporterID *int64
	if u := auth.UserFromContext(r.Context()); u != nil {
		reporterID = &u.ID
	}

	if _, err := s.deps.Moderation.CreateReport(r.Context(), work.ID, reporterID, hashClientIP(r, s.deps.AppSecret), reason, suggested); err != nil {
		if errors.Is(err, moderation.ErrInvalidReport) || errors.Is(err, catalog.ErrInvalidFlag) {
			view := s.buildWorkDetailView(r, *work, guideFlags, false, s.t(r, "error.bad_request"))
			s.renderer.Render(w, http.StatusBadRequest, "work.html", view)
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	http.Redirect(w, r, s.pagePrefix(r.Context())+"/work/"+url.PathEscape(work.Slug)+"?reported=1#report", http.StatusSeeOther)
}

func (s *server) handleGuide(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)

	var guideFlags []catalog.GuideFlag
	if s.deps.Catalog != nil {
		var err error
		guideFlags, err = s.deps.Catalog.ListGuideFlags(ctx, false)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	levels := make([]guideLevelView, 0, 4)
	for lvl := int16(0); lvl <= 3; lvl++ {
		levels = append(levels, guideLevelView{
			Level: lvl,
			Short: s.t(r, fmt.Sprintf("level.%d.short", lvl)),
			Name:  s.t(r, fmt.Sprintf("level.%d.name", lvl)),
			Desc:  s.t(r, fmt.Sprintf("level.%d.desc", lvl)),
		})
	}

	byCat := map[string][]workFlagItem{}
	var exceptions []workFlagItem
	for _, gf := range guideFlags {
		item := workFlagItem{
			Key:         gf.Key,
			Label:       guideLabel(gf, loc),
			Description: guideDesc(gf, loc),
		}
		if gf.Category == "exception" {
			exceptions = append(exceptions, item)
		} else {
			byCat[gf.Category] = append(byCat[gf.Category], item)
		}
	}

	catOrder := []struct {
		key      string
		titleKey string
	}{
		{"creedal", "category.creedal"},
		{"moral", "category.moral"},
		{"games", "category.games"},
	}
	categories := make([]guideCategoryView, 0, len(catOrder))
	for _, c := range catOrder {
		if items := byCat[c.key]; len(items) > 0 {
			categories = append(categories, guideCategoryView{
				Title: s.t(r, c.titleKey),
				Items: items,
			})
		}
	}

	view := guideView{
		BaseData:   s.baseData(r, "guide", s.t(r, "guide.title")),
		Levels:     levels,
		Categories: categories,
		Exceptions: exceptions,
	}
	s.renderer.Render(w, http.StatusOK, "guide.html", view)
}

func (s *server) handleAbout(w http.ResponseWriter, r *http.Request) {
	view := s.baseData(r, "about", s.t(r, "about.title"))
	s.renderer.Render(w, http.StatusOK, "about.html", view)
}

func (s *server) handlePoster(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.deps.DataDir) == "" {
		http.NotFound(w, r)
		return
	}
	file := chi.URLParam(r, "file")
	if !posterFileRegex.MatchString(file) {
		http.NotFound(w, r)
		return
	}
	fullPath := filepath.Join(s.deps.DataDir, "posters", file)
	f, err := os.Open(fullPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=604800, stale-while-revalidate=86400")
	http.ServeContent(w, r, file, info.ModTime(), f)
}

func (s *server) buildWorkDetailView(r *http.Request, wk catalog.Work, guideFlags []catalog.GuideFlag, reported bool, reportErr string) workDetailView {
	loc := i18n.LocaleFromContext(r.Context())
	primary, _ := pickLocalizedTitle(loc, wk)
	altTitles := collectAlternateTitles(primary, wk)

	guideMap := make(map[string]catalog.GuideFlag, len(guideFlags))
	for _, gf := range guideFlags {
		guideMap[gf.Key] = gf
	}

	flagItems := make([]workFlagItem, 0)
	seenFlags := make(map[string]bool)
	var reportFlags []workFlagItem

	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			continue
		}
		label := guideLabel(gf, loc)
		desc := guideDesc(gf, loc)
		reportFlags = append(reportFlags, workFlagItem{
			Key:   gf.Key,
			Label: label,
		})

		entry, hasEntry := wk.Flags[gf.Key]
		if gf.Category == "games" && wk.MediaType != "game" && (!hasEntry || entry.Level == 0) {
			continue
		}
		seenFlags[gf.Key] = true
		lvl := int16(entry.Level)
		flagItems = append(flagItems, workFlagItem{
			Key:         gf.Key,
			Label:       label,
			Description: desc,
			Level:       lvl,
			LevelShort:  s.t(r, fmt.Sprintf("level.%d.short", lvl)),
			LevelName:   s.t(r, fmt.Sprintf("level.%d.name", lvl)),
			Note:        entry.Note,
		})
	}

	// Include any extra flags present on the work even if missing from active guideFlags.
	extraKeys := make([]string, 0)
	for k := range wk.Flags {
		if !seenFlags[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		entry := wk.Flags[k]
		lvl := int16(entry.Level)
		flagItems = append(flagItems, workFlagItem{
			Key:        k,
			Label:      k,
			Level:      lvl,
			LevelShort: s.t(r, fmt.Sprintf("level.%d.short", lvl)),
			LevelName:  s.t(r, fmt.Sprintf("level.%d.name", lvl)),
			Note:       entry.Note,
		})
	}

	bd := s.baseData(r, "", primary)
	bd.PageCSS = "/static/css/card.css?v=" + s.deps.AssetVersion
	bd.PageJS = "/static/js/card.js?v=" + s.deps.AssetVersion

	return workDetailView{
		BaseData:          bd,
		Work:              wk,
		PrimaryTitle:      primary,
		AltTitles:         altTitles,
		MediaLabel:        s.t(r, "media."+wk.MediaType),
		LevelShort:        s.t(r, fmt.Sprintf("level.%d.short", wk.MaxLevel)),
		LevelName:         s.t(r, fmt.Sprintf("level.%d.name", wk.MaxLevel)),
		LevelDesc:         s.t(r, fmt.Sprintf("level.%d.desc", wk.MaxLevel)),
		Synopsis:          pickSynopsis(loc, wk),
		CardJSON:          s.buildCardJSON(loc, wk, guideFlags),
		KurdolphinSafeURL: safeHTTPURL(wk.KurdolphinURL),
		Exceptions:        s.workExceptions(loc, wk.Exceptions, guideMap),
		FlagItems:         flagItems,
		ReportFlags:       reportFlags,
		Reported:          reported,
		ReportError:       reportErr,
	}
}

func (s *server) buildWorkCard(r *http.Request, wk catalog.Work, guideFlags []catalog.GuideFlag, showWarning bool) templates.WorkCard {
	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)
	prefix := s.pagePrefix(ctx)
	title, alt := pickLocalizedTitle(loc, wk)

	guideMap := make(map[string]catalog.GuideFlag, len(guideFlags))
	for _, gf := range guideFlags {
		guideMap[gf.Key] = gf
	}

	return templates.WorkCard{
		ID:            wk.ID,
		Slug:          wk.Slug,
		URL:           prefix + "/work/" + url.PathEscape(wk.Slug),
		Title:         title,
		AltTitle:      alt,
		MediaType:     wk.MediaType,
		MediaLabel:    s.t(r, "media."+wk.MediaType),
		ReleaseYear:   wk.ReleaseYear,
		LengthLabel:   wk.LengthLabel,
		BasePath:      s.deps.BasePath,
		PosterPath:    wk.PosterPath,
		MaxLevel:      wk.MaxLevel,
		LevelShort:    s.t(r, fmt.Sprintf("level.%d.short", wk.MaxLevel)),
		LevelName:     s.t(r, fmt.Sprintf("level.%d.name", wk.MaxLevel)),
		IsFeatured:    wk.IsFeatured,
		KurdolphinURL: safeHTTPURL(wk.KurdolphinURL),
		Exceptions:    s.workExceptions(loc, wk.Exceptions, guideMap),
		WarningBadge:  showWarning && wk.MaxLevel >= 2,
		WarningLabel:  s.t(r, "search.level_warning_badge"),
		Reasons:       cardReasons(loc, wk, guideFlags, func(lvl int) string { return s.tLoc(loc, fmt.Sprintf("level.%d.name", lvl)) }),
	}
}

// cardReasons lists every flagged category (level >= 1) for a work card as a
// compact icon: highest level first, then the guide's sort order.
func cardReasons(loc string, wk catalog.Work, guideFlags []catalog.GuideFlag, levelName func(int) string) []templates.CardReason {
	type cand struct {
		key    string
		label  string
		detail string
		level  int
		order  int
	}
	var cands []cand
	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			continue
		}
		entry, ok := wk.Flags[gf.Key]
		if !ok || entry.Level < 1 {
			continue
		}
		// Tooltips stay short: only this work's own note, trimmed. The flag's
		// general description lives on the work and guide pages.
		detail := shortText(entry.Note, tooltipDetailRunes)
		cands = append(cands, cand{key: gf.Key, label: guideLabel(gf, loc), detail: detail, level: entry.Level, order: gf.SortOrder})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].level != cands[j].level {
			return cands[i].level > cands[j].level
		}
		return cands[i].order < cands[j].order
	})
	out := make([]templates.CardReason, 0, len(cands))
	for _, c := range cands {
		out = append(out, templates.CardReason{Key: c.key, Label: c.label, Level: int16(c.level), LevelName: levelName(c.level), Detail: c.detail})
	}
	return out
}

func (s *server) baseData(r *http.Request, activeNav, title string) templates.BaseData {
	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)
	prefix := s.pagePrefix(ctx)
	pathNoLoc := i18n.PathWithoutLocale(ctx)

	options := make([]templates.LocaleOption, 0, len(i18n.SupportedLocales))
	for _, code := range i18n.SupportedLocales {
		targetPath := s.deps.BasePath + localeTargetURL(code, pathNoLoc, r.URL.RawQuery)
		options = append(options, templates.LocaleOption{
			Code:     code,
			Label:    localeDisplayNames[code],
			Dir:      i18n.Dir(code),
			URL:      targetPath,
			Selected: code == loc,
		})
	}

	return templates.BaseData{
		Lang:              loc,
		Dir:               i18n.Dir(loc),
		BasePath:          s.deps.BasePath,
		AssetVersion:      s.deps.AssetVersion,
		LocalePrefix:      prefix,
		PathWithoutLocale: pathNoLoc,
		Title:             title,
		CSRFToken:         auth.CSRFToken(ctx),
		User:              auth.UserFromContext(ctx),
		ActiveNav:         activeNav,
		Locales:           options,
		Bundle:            s.deps.I18N,
	}
}

func (s *server) renderError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	view := errorView{
		BaseData:   s.baseData(r, "", strconv.Itoa(status)),
		StatusCode: status,
		Message:    msg,
	}
	s.renderer.Render(w, status, "error.html", view)
}

func (s *server) t(r *http.Request, key string) string {
	return s.tLoc(i18n.LocaleFromContext(r.Context()), key)
}

// pagePrefix returns the full external URL prefix for pages and links:
// mount base path (e.g. "/parezraw") + locale prefix (e.g. "/en").
func (s *server) pagePrefix(ctx context.Context) string {
	return s.deps.BasePath + i18n.LocalePrefix(ctx)
}

func (s *server) tLoc(loc, key string) string {
	if s.deps.I18N == nil {
		return key
	}
	return s.deps.I18N.T(loc, key)
}

type browseCounter interface {
	CountBrowseByMediaType(ctx context.Context, strict bool, exception string) (map[string]int, error)
}

type randomWorkPicker interface {
	RandomSafeWork(ctx context.Context, mediaType, exception string, strict bool) (*catalog.Work, error)
}

var mediaTypeIcons = map[string]template.HTML{
	"anime":  `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="6 4 20 12 6 20 6 4"/></svg>`,
	"manga":  `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 19.5A2.5 2.5 0 0 1 6.5 17H20"/><path d="M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z"/></svg>`,
	"movie":  `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="4" width="20" height="16" rx="2"/><path d="M7 4v16M17 4v16M2 12h20"/></svg>`,
	"series": `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="7" width="20" height="14" rx="2"/><path d="m17 2-5 5-5-5"/></svg>`,
	"game":   `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="6" width="20" height="12" rx="4"/><path d="M6 12h4M8 10v4M15 11h.01M18 13h.01"/></svg>`,
	"book":   `<svg class="tab-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2z"/><path d="M22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z"/></svg>`,
}

func (s *server) mediaOptions(loc string) []mediaOption {
	opts, _ := s.mediaOptionsWithCounts(loc, nil)
	return opts
}

func (s *server) mediaOptionsWithCounts(loc string, counts map[string]int) ([]mediaOption, int) {
	opts := make([]mediaOption, 0, len(allMediaTypes))
	total := 0
	for _, mt := range allMediaTypes {
		cnt := counts[mt]
		total += cnt
		opts = append(opts, mediaOption{
			Value: mt,
			Label: s.tLoc(loc, "media."+mt),
			Count: cnt,
			Icon:  mediaTypeIcons[mt],
		})
	}
	return opts, total
}

func (s *server) sortOptions(loc string) []sortOption {
	return []sortOption{
		{Value: "", Label: s.tLoc(loc, "home.sort_newest")},
		{Value: "cleanest", Label: s.tLoc(loc, "home.sort_cleanest")},
		{Value: "year", Label: s.tLoc(loc, "home.sort_year")},
	}
}

func normalizeSortFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cleanest", "year":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func (s *server) exceptionOptions(loc string, guideFlags []catalog.GuideFlag) []templates.ExceptionBadge {
	var out []templates.ExceptionBadge
	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			out = append(out, templates.ExceptionBadge{
				Key:   gf.Key,
				Label: guideLabel(gf, loc),
			})
		}
	}
	if len(out) == 0 {
		for _, k := range []string{"no_music", "no_profanity", "no_romance"} {
			out = append(out, templates.ExceptionBadge{
				Key:   k,
				Label: s.tLoc(loc, "exception."+k),
			})
		}
	}
	return out
}

func (s *server) workExceptions(loc string, ex map[string]bool, guideMap map[string]catalog.GuideFlag) []templates.ExceptionBadge {
	if len(ex) == 0 {
		return nil
	}
	keys := make([]string, 0, len(ex))
	for k, v := range ex {
		if v {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	out := make([]templates.ExceptionBadge, 0, len(keys))
	for _, k := range keys {
		label := s.tLoc(loc, "exception."+k)
		if gf, ok := guideMap[k]; ok {
			label = guideLabel(gf, loc)
		}
		out = append(out, templates.ExceptionBadge{Key: k, Label: label})
	}
	return out
}

func pickLocalizedTitle(loc string, w catalog.Work) (primary, alt string) {
	var order []string
	switch loc {
	case "kmr":
		order = []string{w.TitleKMR, w.TitleEN, w.TitleCKB, w.TitleRomaji, w.TitleAR, w.TitleJA}
	case "ar":
		order = []string{w.TitleAR, w.TitleCKB, w.TitleEN, w.TitleKMR, w.TitleRomaji, w.TitleJA}
	case "en", "tr":
		order = []string{w.TitleEN, w.TitleRomaji, w.TitleKMR, w.TitleCKB, w.TitleAR, w.TitleJA}
	default: // ckb, fa
		order = []string{w.TitleCKB, w.TitleEN, w.TitleAR, w.TitleKMR, w.TitleRomaji, w.TitleJA}
	}
	for _, cand := range order {
		c := strings.TrimSpace(cand)
		if c == "" {
			continue
		}
		if primary == "" {
			primary = c
			continue
		}
		if alt == "" && c != primary {
			alt = c
		}
	}
	if primary == "" {
		primary = w.Slug
	}
	return primary, alt
}

func collectAlternateTitles(primary string, w catalog.Work) []string {
	candidates := []string{w.TitleCKB, w.TitleKMR, w.TitleEN, w.TitleAR, w.TitleRomaji, w.TitleJA}
	candidates = append(candidates, w.Aliases...)
	seen := map[string]bool{primary: true}
	var out []string
	for _, c := range candidates {
		t := strings.TrimSpace(c)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func pickSynopsis(loc string, w catalog.Work) string {
	var order []string
	switch loc {
	case "ar":
		order = []string{w.SynopsisAR, w.SynopsisCKB, w.SynopsisEN}
	case "en", "kmr", "tr":
		order = []string{w.SynopsisEN, w.SynopsisCKB, w.SynopsisAR}
	default:
		order = []string{w.SynopsisCKB, w.SynopsisEN, w.SynopsisAR}
	}
	for _, s := range order {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func guideLabel(gf catalog.GuideFlag, loc string) string {
	for _, k := range []string{loc, "ckb", "en"} {
		if v := strings.TrimSpace(gf.Labels[k]); v != "" {
			return v
		}
	}
	return gf.Key
}

func guideDesc(gf catalog.GuideFlag, loc string) string {
	for _, k := range []string{loc, "ckb", "en"} {
		if v := strings.TrimSpace(gf.Descriptions[k]); v != "" {
			return v
		}
	}
	return ""
}

func normalizeMediaTypeFilter(raw string) string {
	mt := strings.ToLower(strings.TrimSpace(raw))
	for _, allowed := range allMediaTypes {
		if mt == allowed {
			return mt
		}
	}
	return ""
}

func isTruthyParam(raw string) bool {
	v := strings.TrimSpace(raw)
	return v == "1" || strings.EqualFold(v, "true")
}

func parsePage(raw string) int {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 1 {
		return 1
	}
	return p
}

func safeHTTPURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	return u.String()
}

func resolveOptionalLocaleParam(raw, fallback string) string {
	cand := strings.ToLower(strings.TrimSpace(raw))
	for _, supported := range i18n.SupportedLocales {
		if cand == supported {
			return cand
		}
	}
	return fallback
}

func localeURLPrefix(loc string) string {
	if loc == "" || loc == "ckb" {
		return ""
	}
	return "/" + loc
}

func localeTargetURL(loc, pathNoLoc, rawQuery string) string {
	pathNoLoc = "/" + strings.TrimLeft(pathNoLoc, "/")
	base := pathNoLoc
	if loc != "ckb" {
		if pathNoLoc == "/" {
			base = "/" + loc
		} else {
			base = "/" + loc + pathNoLoc
		}
	}
	if rawQuery != "" {
		return base + "?" + rawQuery
	}
	return base
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func clientIP(r *http.Request) string {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		// Trust proxy forwarding headers only when the immediate peer is loopback/private (Caddy).
		if addr.IsLoopback() || addr.IsPrivate() {
			// Behind Cloudflare, CF-Connecting-IP carries the real visitor IP and is
			// stripped by Caddy for non-CF traffic, so it cannot be spoofed here.
			if cfc := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfc != "" {
				if parsed, err := netip.ParseAddr(cfc); err == nil {
					return parsed.Unmap().String()
				}
			}
			if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
				parts := strings.Split(xff, ",")
				if candidate := strings.TrimSpace(parts[len(parts)-1]); candidate != "" {
					if parsed, err := netip.ParseAddr(candidate); err == nil {
						return parsed.Unmap().String()
					}
				}
			}
			if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
				if parsed, err := netip.ParseAddr(xri); err == nil {
					return parsed.Unmap().String()
				}
			}
		}
		return addr.String()
	}
	if host == "" {
		return "unknown"
	}
	return host
}

func hashClientIP(r *http.Request, secret []byte) string {
	ip := clientIP(r)
	if len(secret) > 0 {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("ip:"))
		mac.Write([]byte(ip))
		return hex.EncodeToString(mac.Sum(nil))
	}
	sum := sha256.Sum256([]byte(ip))
	return hex.EncodeToString(sum[:])
}

// tooltipDetailRunes caps the note shown in card flag tooltips.
const tooltipDetailRunes = 70

// shortText trims s to at most max runes, cutting at the last space when one
// is reasonably close and adding "…" when anything was removed.
func shortText(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	cut := max
	for i := max; i > max*2/3; i-- {
		if r[i] == ' ' {
			cut = i
			break
		}
	}
	return strings.TrimRight(string(r[:cut]), " ,.،؛") + "…"
}
