package handlers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "golang.org/x/image/webp"

	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/metadata"
	"parezraw/internal/moderation"
	"parezraw/internal/templates"
)

const (
	maxPendingPosterBytes     = 5 << 20
	maxPendingPosterDimension = 8192
	maxPendingPosterPixels    = 25_000_000
	pendingPosterJPEGQuality  = 88
)

type submitFlagField struct {
	Key         string
	Label       string
	Description string
	Category    string
	Level       int
	Note        string
	// Set is true only when a level was really chosen (or loaded from an
	// existing work); otherwise no radio is pre-checked.
	Set bool
	// Hidden marks game-only questions while the media type is not "game".
	Hidden bool
}

type submitExceptionField struct {
	Key     string
	Label   string
	Checked bool
}

type submitFormState struct {
	TargetWorkID   string
	MediaType      string
	ExternalSource string
	ExternalID     string
	TitleCKB       string
	TitleKMR       string
	TitleEN        string
	TitleAR        string
	TitleJA        string
	TitleRomaji    string
	Aliases        string
	SynopsisCKB    string
	SynopsisEN     string
	SynopsisAR     string
	Genres         string
	ReleaseYear    int
	LengthLabel    string
	PosterURL      string
	Flags          map[string]catalog.FlagEntry
	Exceptions     map[string]bool
}

type submitView struct {
	templates.BaseData
	EditingSlug  string
	EditingTitle string
	Submitted    bool
	Error        string
	HasTranslate bool
	// TranslateLogin is the sign-in URL shown instead of the translate button for anonymous visitors.
	TranslateLogin  string
	MediaTypes      []mediaOption
	Form            submitFormState
	FlagFields      []submitFlagField
	ExceptionFields []submitExceptionField
}

func (s *server) handleSubmitGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)

	guideFlags, err := s.loadActiveGuideFlags(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	form := submitFormState{
		MediaType:      "anime",
		ExternalSource: "manual",
		Flags:          make(map[string]catalog.FlagEntry),
		Exceptions:     make(map[string]bool),
	}

	// Prefill the title when coming from a search that found nothing.
	if t := strings.TrimSpace(r.URL.Query().Get("title")); t != "" && utf8.RuneCountInString(t) <= 200 {
		if hasArabicScript(t) {
			form.TitleCKB = t
		} else {
			form.TitleEN = t
		}
	}

	var editingSlug, editingTitle string
	if editSlug := strings.TrimSpace(r.URL.Query().Get("edit")); editSlug != "" {
		if s.deps.Catalog == nil {
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
			return
		}
		wk, err := s.deps.Catalog.GetBySlug(ctx, editSlug)
		if errors.Is(err, catalog.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
			return
		}
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		editingSlug = wk.Slug
		editingTitle, _ = pickLocalizedTitle(loc, *wk)
		form = submitFormFromWork(*wk)
	}

	view := s.buildSubmitView(r, form, guideFlags, editingSlug, editingTitle, r.URL.Query().Get("submitted") == "1", "")
	s.renderer.Render(w, http.StatusOK, "submit.html", view)
}

func (s *server) handleSubmitPost(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubmitLimiter != nil && !s.deps.SubmitLimiter.Allow(clientIP(r)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxUploadBodyBytes); err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				s.renderError(w, r, http.StatusRequestEntityTooLarge, s.t(r, "error.bad_request"))
				return
			}
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
	} else if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.renderError(w, r, http.StatusRequestEntityTooLarge, s.t(r, "error.bad_request"))
			return
		}
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	guideFlags, err := s.loadActiveGuideFlags(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	form := submitFormFromRequest(r)

	// Reject bot submissions that fill the hidden honeypot input.
	if strings.TrimSpace(r.FormValue("hp_website")) != "" {
		view := s.buildSubmitView(r, form, guideFlags, "", "", false, s.t(r, "error.bad_request"))
		s.renderer.Render(w, http.StatusBadRequest, "submit.html", view)
		return
	}

	payload, err := s.buildSubmissionPayload(r, form, guideFlags)
	if err != nil {
		view := s.buildSubmitView(r, form, guideFlags, "", "", false, err.Error())
		s.renderer.Render(w, http.StatusBadRequest, "submit.html", view)
		return
	}

	var userID *int64
	if u := auth.UserFromContext(r.Context()); u != nil {
		userID = &u.ID
	}

	if _, err := s.deps.Moderation.CreateSubmission(r.Context(), userID, hashClientIP(r, s.deps.AppSecret), payload); err != nil {
		cleanupPendingPoster(s.deps.DataDir, payload.PosterURL)
		switch {
		case errors.Is(err, moderation.ErrDuplicateExternalWork):
			// Guide the submitter to the existing work instead of re-adding it.
			if s.deps.Catalog != nil && payload.ExternalSource != "" && payload.ExternalSource != "manual" {
				if wk, lookupErr := s.deps.Catalog.GetByExternal(r.Context(), payload.ExternalSource, payload.ExternalID); lookupErr == nil {
					http.Redirect(w, r, s.pagePrefix(r.Context())+"/work/"+url.PathEscape(wk.Slug)+"?exists=1#reviews", http.StatusSeeOther)
					return
				}
			}
			view := s.buildSubmitView(r, form, guideFlags, "", "", false, s.t(r, "error.duplicate_work"))
			s.renderer.Render(w, http.StatusConflict, "submit.html", view)
		case errors.Is(err, moderation.ErrInvalidSubmission),
			errors.Is(err, catalog.ErrInvalidFlag),
			errors.Is(err, catalog.ErrInvalidException),
			errors.Is(err, moderation.ErrNotFound):
			view := s.buildSubmitView(r, form, guideFlags, "", "", false, s.t(r, "error.bad_request"))
			s.renderer.Render(w, http.StatusBadRequest, "submit.html", view)
		default:
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}

	http.Redirect(w, r, s.pagePrefix(r.Context())+"/submit?submitted=1", http.StatusSeeOther)
}

type lookupLocalItem struct {
	ID          int64  `json:"id"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	AltTitle    string `json:"alt_title,omitempty"`
	MediaType   string `json:"media_type"`
	MediaLabel  string `json:"media_type_label"`
	ReleaseYear int    `json:"release_year,omitempty"`
	PosterURL   string `json:"poster_url,omitempty"`
	MaxLevel    int16  `json:"max_level"`
	LevelLabel  string `json:"level_label"`
	URL         string `json:"url"`
	ReviewURL   string `json:"review_url"`
}

// lookupExternalItem is an upstream hit annotated with whether the work is
// already cataloged locally.
type lookupExternalItem struct {
	metadata.LookupResult
	ExistingSlug      string `json:"existing_slug,omitempty"`
	ExistingTitle     string `json:"existing_title,omitempty"`
	ExistingAltTitle  string `json:"existing_alt_title,omitempty"`
	ExistingMaxLevel  int16  `json:"existing_max_level,omitempty"`
	ExistingURL       string `json:"existing_url,omitempty"`
	ExistingReviewURL string `json:"existing_review_url,omitempty"`
}

func (s *server) handleAPILookup(w http.ResponseWriter, r *http.Request) {
	if s.deps.LookupLimiter != nil && !s.deps.LookupLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
		return
	}

	mediaType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSON(w, http.StatusOK, map[string]any{"results": []metadata.LookupResult{}, "local": []any{}})
		return
	}

	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)
	prefix := s.pagePrefix(ctx)

	// Local matches are instant and free, so the preview can render them
	// before (or without) any external request.
	localItems := make([]lookupLocalItem, 0, 5)
	if s.deps.Catalog != nil {
		works, err := s.deps.Catalog.SearchWorks(ctx, catalog.SearchFilter{Query: query, MediaType: mediaType, Limit: 5})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "local search failed"})
			return
		}
		for _, wk := range works {
			title, alt := pickLocalizedTitle(loc, wk)
			poster := ""
			if wk.PosterPath != "" {
				poster = s.deps.BasePath + wk.PosterPath
			}
			workURL := prefix + "/work/" + url.PathEscape(wk.Slug)
			localItems = append(localItems, lookupLocalItem{
				ID:          wk.ID,
				Slug:        wk.Slug,
				Title:       title,
				AltTitle:    alt,
				MediaType:   wk.MediaType,
				MediaLabel:  s.tLoc(loc, "media."+wk.MediaType),
				ReleaseYear: wk.ReleaseYear,
				PosterURL:   poster,
				MaxLevel:    wk.MaxLevel,
				LevelLabel:  s.tLoc(loc, fmt.Sprintf("level.%d.short", wk.MaxLevel)),
				URL:         workURL,
				ReviewURL:   workURL + "?review=1#reviews",
			})
		}
	}

	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, map[string]any{"results": []any{}, "local": localItems})
		return
	}

	results, err := s.deps.Metadata.Search(ctx, mediaType, query)
	if err != nil {
		switch {
		case errors.Is(err, metadata.ErrUnsupportedMediaType):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported media type"})
		case errors.Is(err, metadata.ErrAPIKeyNotConfigured):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "provider API key not configured"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream lookup failed"})
		}
		return
	}
	if results == nil {
		results = []metadata.LookupResult{}
	}
	if len(results) > 5 {
		results = results[:5]
	}

	// Annotate upstream hits that already exist locally so the preview can
	// guide the submitter to the work page instead of re-adding a duplicate.
	external := make([]lookupExternalItem, 0, len(results))
	for _, item := range results {
		annotated := lookupExternalItem{LookupResult: item}
		if s.deps.Catalog != nil && item.ExternalSource != "" && item.ExternalID != "" {
			if wk, err := s.deps.Catalog.GetByExternal(ctx, item.ExternalSource, item.ExternalID); err == nil {
				workURL := prefix + "/work/" + url.PathEscape(wk.Slug)
				annotated.ExistingSlug = wk.Slug
				annotated.ExistingTitle, annotated.ExistingAltTitle = pickLocalizedTitle(loc, *wk)
				annotated.ExistingMaxLevel = wk.MaxLevel
				annotated.ExistingURL = workURL
				annotated.ExistingReviewURL = workURL + "?review=1#reviews"
			}
		}
		external = append(external, annotated)
	}

	writeJSON(w, http.StatusOK, map[string]any{"results": external, "local": localItems})
}

func (s *server) handleAPITranslateDraft(w http.ResponseWriter, r *http.Request) {
	// Translation spends a paid key or the shared Gemini free quota, so it is
	// limited to signed-in helpers (anonymous visitors see a sign-in hint).
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if s.deps.LookupLimiter != nil && !s.deps.LookupLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
		return
	}

	var text, target string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var reqBody struct {
			Text   string `json:"text"`
			Target string `json:"target"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		text = reqBody.Text
		target = reqBody.Target
	} else {
		_ = r.ParseForm()
		text = r.FormValue("text")
		target = r.FormValue("target")
	}

	text = strings.TrimSpace(text)
	if text == "" {
		writeJSON(w, http.StatusOK, map[string]string{"translated_text": ""})
		return
	}
	if utf8.RuneCountInString(text) > 5000 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text too long"})
		return
	}
	if strings.TrimSpace(target) == "" {
		target = "ckb"
	}

	// Prefer Gemini (better Sorani/Kurmanji, free tier); fall back to the
	// Google Translate key when Gemini is unset, over quota, or fails.
	if s.deps.AI != nil && s.deps.AI.Configured(r.Context()) {
		translated, err := s.deps.AI.Translate(r.Context(), text, target)
		if err == nil && translated != "" {
			writeJSON(w, http.StatusOK, map[string]string{"translated_text": translated})
			return
		}
		log.Printf("gemini translate failed, falling back: %v", err)
	}

	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "translation unavailable"})
		return
	}
	translated, err := s.deps.Metadata.TranslateDraft(r.Context(), text, target)
	if err != nil {
		if errors.Is(err, metadata.ErrTranslationNotConfigured) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "translation API key not configured"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "translation failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"translated_text": translated})
}

// translateAvailable reports whether any translation backend is configured.
func (s *server) translateAvailable(r *http.Request) bool {
	if s.deps.AI != nil && s.deps.AI.Configured(r.Context()) {
		return true
	}
	if s.deps.Settings != nil {
		if key, err := s.deps.Settings.Get(r.Context(), "translate_api_key"); err == nil && strings.TrimSpace(key) != "" {
			return true
		}
	}
	return false
}

func (s *server) loadActiveGuideFlags(r *http.Request) ([]catalog.GuideFlag, error) {
	if s.deps.Catalog == nil {
		return nil, nil
	}
	return s.deps.Catalog.ListGuideFlags(r.Context(), false)
}

func (s *server) buildSubmitView(
	r *http.Request,
	form submitFormState,
	guideFlags []catalog.GuideFlag,
	editingSlug, editingTitle string,
	submitted bool,
	errMsg string,
) submitView {
	ctx := r.Context()
	loc := i18n.LocaleFromContext(ctx)

	var flagFields []submitFlagField
	var exFields []submitExceptionField
	for _, gf := range guideFlags {
		label := guideLabel(gf, loc)
		desc := guideDesc(gf, loc)
		if gf.Category == "exception" {
			exFields = append(exFields, submitExceptionField{
				Key:     gf.Key,
				Label:   label,
				Checked: form.Exceptions[gf.Key],
			})
			continue
		}
		entry, set := form.Flags[gf.Key]
		flagFields = append(flagFields, submitFlagField{
			Key:         gf.Key,
			Label:       label,
			Description: desc,
			Category:    gf.Category,
			Level:       entry.Level,
			Note:        entry.Note,
			Set:         set,
			Hidden:      gf.Category == "games" && normalizeMediaTypeFilter(form.MediaType) != "game",
		})
	}

	hasTranslate := s.translateAvailable(r)
	translateNeedsLogin := hasTranslate && auth.UserFromContext(ctx) == nil
	translateLoginURL := ""
	if translateNeedsLogin {
		translateLoginURL = s.pagePrefix(ctx) + "/login?next=" + url.QueryEscape(s.loginNextPath(r))
	}

	pageTitle := s.t(r, "submit.title")
	if editingSlug != "" {
		pageTitle = s.t(r, "submit.edit_title")
	}

	return submitView{
		BaseData:        s.baseData(r, "submit", pageTitle),
		EditingSlug:     editingSlug,
		EditingTitle:    editingTitle,
		Submitted:       submitted,
		Error:           errMsg,
		HasTranslate:    hasTranslate && !translateNeedsLogin,
		TranslateLogin:  translateLoginURL,
		MediaTypes:      s.mediaOptions(loc),
		Form:            form,
		FlagFields:      flagFields,
		ExceptionFields: exFields,
	}
}

func (s *server) buildSubmissionPayload(r *http.Request, form submitFormState, guideFlags []catalog.GuideFlag) (moderation.SubmissionPayload, error) {
	var targetWorkID *int64
	if rawTarget := strings.TrimSpace(form.TargetWorkID); rawTarget != "" {
		id, err := strconv.ParseInt(rawTarget, 10, 64)
		if err != nil || id <= 0 {
			return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
		}
		targetWorkID = &id
	}

	mt := normalizeMediaTypeFilter(form.MediaType)
	if mt == "" {
		return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
	}

	if form.TitleCKB == "" && form.TitleKMR == "" && form.TitleEN == "" &&
		form.TitleAR == "" && form.TitleJA == "" && form.TitleRomaji == "" {
		return moderation.SubmissionPayload{}, errors.New(s.t(r, "submit.error_title_required"))
	}

	if rawYear := strings.TrimSpace(r.FormValue("release_year")); rawYear != "" {
		y, err := strconv.Atoi(rawYear)
		if err != nil || y < 0 || y > 3000 {
			return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
		}
		form.ReleaseYear = y
	}

	flags, err := parseSubmittedFlags(r, guideFlags, true)
	if err != nil {
		return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
	}
	// Every applicable question must be answered on purpose: a skipped question
	// must never be stored as "0 = clean". Game-only questions apply to games only.
	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			continue
		}
		if gf.Category == "games" && mt != "game" {
			delete(flags, gf.Key)
			continue
		}
		if _, ok := flags[gf.Key]; !ok {
			return moderation.SubmissionPayload{}, errors.New(s.t(r, "submit.error_ratings_missing"))
		}
	}
	exceptions, err := parseSubmittedExceptions(r, guideFlags)
	if err != nil {
		return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
	}

	posterURL := strings.TrimSpace(form.PosterURL)
	if posterURL != "" {
		u, err := url.Parse(posterURL)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") {
			return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
		}
	}

	if r.MultipartForm != nil {
		if file, _, err := r.FormFile("poster_file"); err == nil {
			defer file.Close()
			pendingName, err := savePendingPoster(s.deps.DataDir, file)
			if err != nil {
				return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
			}
			posterURL = "pending:" + pendingName
		} else if !errors.Is(err, http.ErrMissingFile) {
			return moderation.SubmissionPayload{}, errors.New(s.t(r, "error.bad_request"))
		}
	}

	return moderation.SubmissionPayload{
		TargetWorkID:   targetWorkID,
		MediaType:      mt,
		ExternalSource: form.ExternalSource,
		ExternalID:     form.ExternalID,
		TitleCKB:       form.TitleCKB,
		TitleKMR:       form.TitleKMR,
		TitleEN:        form.TitleEN,
		TitleAR:        form.TitleAR,
		TitleJA:        form.TitleJA,
		TitleRomaji:    form.TitleRomaji,
		Aliases:        splitCSV(form.Aliases),
		SynopsisCKB:    form.SynopsisCKB,
		SynopsisEN:     form.SynopsisEN,
		SynopsisAR:     form.SynopsisAR,
		Genres:         splitCSV(form.Genres),
		ReleaseYear:    form.ReleaseYear,
		LengthLabel:    form.LengthLabel,
		PosterURL:      posterURL,
		Flags:          flags,
		Exceptions:     exceptions,
	}, nil
}

func submitFormFromWork(w catalog.Work) submitFormState {
	extSource := w.ExternalSource
	if extSource == "" {
		extSource = "manual"
	}
	flags := make(map[string]catalog.FlagEntry, len(w.Flags))
	for k, v := range w.Flags {
		flags[k] = v
	}
	ex := make(map[string]bool, len(w.Exceptions))
	for k, v := range w.Exceptions {
		ex[k] = v
	}
	return submitFormState{
		TargetWorkID:   strconv.FormatInt(w.ID, 10),
		MediaType:      w.MediaType,
		ExternalSource: extSource,
		ExternalID:     w.ExternalID,
		TitleCKB:       w.TitleCKB,
		TitleKMR:       w.TitleKMR,
		TitleEN:        w.TitleEN,
		TitleAR:        w.TitleAR,
		TitleJA:        w.TitleJA,
		TitleRomaji:    w.TitleRomaji,
		Aliases:        strings.Join(w.Aliases, ", "),
		SynopsisCKB:    w.SynopsisCKB,
		SynopsisEN:     w.SynopsisEN,
		SynopsisAR:     w.SynopsisAR,
		Genres:         strings.Join(w.Genres, ", "),
		ReleaseYear:    w.ReleaseYear,
		LengthLabel:    w.LengthLabel,
		PosterURL:      "",
		Flags:          flags,
		Exceptions:     ex,
	}
}

func submitFormFromRequest(r *http.Request) submitFormState {
	year, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("release_year")))
	flags, _ := parseSubmittedFlags(r, nil, false)
	ex, _ := parseSubmittedExceptions(r, nil)
	return submitFormState{
		TargetWorkID:   strings.TrimSpace(r.FormValue("target_work_id")),
		MediaType:      strings.TrimSpace(r.FormValue("media_type")),
		ExternalSource: strings.TrimSpace(r.FormValue("external_source")),
		ExternalID:     strings.TrimSpace(r.FormValue("external_id")),
		TitleCKB:       strings.TrimSpace(r.FormValue("title_ckb")),
		TitleKMR:       strings.TrimSpace(r.FormValue("title_kmr")),
		TitleEN:        strings.TrimSpace(r.FormValue("title_en")),
		TitleAR:        strings.TrimSpace(r.FormValue("title_ar")),
		TitleJA:        strings.TrimSpace(r.FormValue("title_ja")),
		TitleRomaji:    strings.TrimSpace(r.FormValue("title_romaji")),
		Aliases:        strings.TrimSpace(r.FormValue("aliases")),
		SynopsisCKB:    strings.TrimSpace(r.FormValue("synopsis_ckb")),
		SynopsisEN:     strings.TrimSpace(r.FormValue("synopsis_en")),
		SynopsisAR:     strings.TrimSpace(r.FormValue("synopsis_ar")),
		Genres:         strings.TrimSpace(r.FormValue("genres")),
		ReleaseYear:    year,
		LengthLabel:    strings.TrimSpace(r.FormValue("length_label")),
		PosterURL:      strings.TrimSpace(r.FormValue("poster_url")),
		Flags:          flags,
		Exceptions:     ex,
	}
}

func parseSubmittedFlags(r *http.Request, activeGuide []catalog.GuideFlag, validateKeys bool) (map[string]catalog.FlagEntry, error) {
	validKeys := make(map[string]bool)
	for _, gf := range activeGuide {
		if gf.Category != "exception" {
			validKeys[gf.Key] = true
		}
	}

	out := make(map[string]catalog.FlagEntry)
	for k, vals := range r.PostForm {
		if !strings.HasPrefix(k, "flag_") || len(vals) == 0 {
			continue
		}
		flagKey := strings.TrimPrefix(k, "flag_")
		rawVal := strings.TrimSpace(vals[0])
		if rawVal == "" {
			continue
		}
		lvl, err := strconv.Atoi(rawVal)
		if err != nil || lvl < 0 || lvl > 3 {
			return nil, catalog.ErrInvalidFlag
		}
		if validateKeys && len(validKeys) > 0 && !validKeys[flagKey] {
			return nil, fmt.Errorf("%w: %s", catalog.ErrInvalidFlag, flagKey)
		}
		note := strings.TrimSpace(r.PostForm.Get("note_" + flagKey))
		if utf8.RuneCountInString(note) > catalog.MaxNoteRunes {
			return nil, catalog.ErrInvalidFlag
		}
		out[flagKey] = catalog.FlagEntry{Level: lvl, Note: note}
	}
	return out, nil
}

func parseSubmittedExceptions(r *http.Request, activeGuide []catalog.GuideFlag) (map[string]bool, error) {
	validEx := make(map[string]bool)
	for _, gf := range activeGuide {
		if gf.Category == "exception" {
			validEx[gf.Key] = true
		}
	}
	out := make(map[string]bool)
	for k, vals := range r.PostForm {
		if !strings.HasPrefix(k, "exception_") || len(vals) == 0 {
			continue
		}
		exKey := strings.TrimPrefix(k, "exception_")
		if isTruthyParam(vals[0]) || strings.EqualFold(strings.TrimSpace(vals[0]), "on") {
			if len(validEx) > 0 && !validEx[exKey] {
				return nil, fmt.Errorf("%w: %s", catalog.ErrInvalidException, exKey)
			}
			out[exKey] = true
		}
	}
	return out, nil
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	replaced := strings.ReplaceAll(raw, "،", ",")
	parts := strings.Split(replaced, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func savePendingPoster(dataDir string, src io.Reader) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("dataDir not configured for uploads")
	}
	raw, err := io.ReadAll(io.LimitReader(src, maxPendingPosterBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || len(raw) > maxPendingPosterBytes {
		return "", errors.New("invalid poster file size")
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	switch format {
	case "jpeg", "png", "webp":
	default:
		return "", fmt.Errorf("unsupported poster format %q", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxPendingPosterDimension || cfg.Height > maxPendingPosterDimension ||
		int64(cfg.Width)*int64(cfg.Height) > maxPendingPosterPixels {
		return "", errors.New("poster dimensions out of bounds")
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, bounds, img, bounds.Min, draw.Over)

	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	filename := hex.EncodeToString(buf) + ".jpg"

	pendingDir := filepath.Join(dataDir, "pending")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(pendingDir, ".pending-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := jpeg.Encode(tmp, dst, &jpeg.Options{Quality: pendingPosterJPEGQuality}); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, filepath.Join(pendingDir, filename)); err != nil {
		return "", err
	}
	cleanup = false
	return filename, nil
}

func cleanupPendingPoster(dataDir, posterURL string) {
	if dataDir == "" || !strings.HasPrefix(posterURL, "pending:") {
		return
	}
	name := strings.TrimPrefix(posterURL, "pending:")
	if name == "" || strings.ContainsAny(name, `/\`) {
		return
	}
	_ = os.Remove(filepath.Join(dataDir, "pending", name))
}

// hasArabicScript reports whether s contains Arabic-script letters (Sorani, Arabic, Persian).
func hasArabicScript(s string) bool {
	for _, r := range s {
		if (r >= 0x0600 && r <= 0x06FF) || (r >= 0x0750 && r <= 0x077F) || (r >= 0xFB50 && r <= 0xFEFF) {
			return true
		}
	}
	return false
}
