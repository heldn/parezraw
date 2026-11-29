package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
	"parezraw/internal/templates"
)

const helpersPageSize = 30

type leaderboardPager interface {
	GetLeaderboardStats(ctx context.Context) (moderation.LeaderboardStats, error)
	ListLeaderboardPage(ctx context.Context, query string, limit, offset int) ([]moderation.HelperSummary, error)
}

type helperProfilePager interface {
	GetHelperProfilePage(ctx context.Context, username, mediaType string, limit, offset int) (*moderation.HelperSummary, error)
}

type helperRow struct {
	Rank          int
	Username      string
	DisplayName   string
	Initials      string
	Bio           string
	ApprovedCount int
}

type helpersLeaderboardView struct {
	templates.BaseData
	Query      string
	Stats      moderation.LeaderboardStats
	TopThree   []helperRow
	Rest       []helperRow
	HasHelpers bool
	Page       int
	HasPrev    bool
	HasNext    bool
	PrevPage   int
	NextPage   int
}

type helperProfileView struct {
	templates.BaseData
	Helper     moderation.HelperSummary
	Initials   string
	MediaType  string
	MediaTypes []mediaOption
	Works      []templates.WorkCard
	Page       int
	HasPrev    bool
	HasNext    bool
	PrevPage   int
	NextPage   int
}

func helperInitials(displayName, username string) string {
	src := strings.TrimSpace(displayName)
	if src == "" {
		src = strings.TrimSpace(username)
	}
	for _, r := range src {
		return string(unicode.ToUpper(r))
	}
	return "؟"
}

func (s *server) handleHelpersLeaderboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePage(r.URL.Query().Get("page"))
	offset := (page - 1) * helpersPageSize

	var rawHelpers []moderation.HelperSummary
	var stats moderation.LeaderboardStats
	if s.deps.Moderation != nil {
		var err error
		if pager, ok := s.deps.Moderation.(leaderboardPager); ok {
			stats, err = pager.GetLeaderboardStats(ctx)
			if err != nil {
				s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
				return
			}
			rawHelpers, err = pager.ListLeaderboardPage(ctx, query, helpersPageSize+1, offset)
		} else {
			rawHelpers, err = s.deps.Moderation.ListLeaderboard(ctx, helpersPageSize+1)
			stats.TotalHelpers = len(rawHelpers)
			for _, h := range rawHelpers {
				stats.TotalContributions += h.ApprovedCount
			}
		}
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	hasNext := false
	if len(rawHelpers) > helpersPageSize {
		hasNext = true
		rawHelpers = rawHelpers[:helpersPageSize]
	}

	rows := make([]helperRow, 0, len(rawHelpers))
	for i, h := range rawHelpers {
		rows = append(rows, helperRow{
			Rank:          offset + i + 1,
			Username:      h.Username,
			DisplayName:   h.DisplayName,
			Initials:      helperInitials(h.DisplayName, h.Username),
			Bio:           strings.TrimSpace(h.Bio),
			ApprovedCount: h.ApprovedCount,
		})
	}

	var topThree, rest []helperRow
	if page == 1 && query == "" && len(rows) > 0 {
		cut := 3
		if len(rows) < cut {
			cut = len(rows)
		}
		topThree = rows[:cut]
		rest = rows[cut:]
	} else {
		rest = rows
	}

	view := helpersLeaderboardView{
		BaseData:   s.baseData(r, "helpers", s.t(r, "helpers.title")),
		Query:      query,
		Stats:      stats,
		TopThree:   topThree,
		Rest:       rest,
		HasHelpers: len(rows) > 0,
		Page:       page,
		HasPrev:    page > 1,
		HasNext:    hasNext,
		PrevPage:   page - 1,
		NextPage:   page + 1,
	}
	s.renderer.Render(w, http.StatusOK, "helpers.html", view)
}

func (s *server) handleHelperProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}

	ctx := r.Context()
	username := chi.URLParam(r, "username")
	mediaType := normalizeMediaTypeFilter(r.URL.Query().Get("type"))
	page := parsePage(r.URL.Query().Get("page"))
	offset := (page - 1) * browsePageSize

	var profile *moderation.HelperSummary
	var err error
	if pager, ok := s.deps.Moderation.(helperProfilePager); ok {
		profile, err = pager.GetHelperProfilePage(ctx, username, mediaType, browsePageSize+1, offset)
	} else {
		profile, err = s.deps.Moderation.GetHelperProfile(ctx, username)
	}
	if errors.Is(err, moderation.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	works := profile.Works
	hasNext := false
	if len(works) > browsePageSize {
		hasNext = true
		works = works[:browsePageSize]
	}

	var guideFlags []catalog.GuideFlag
	if s.deps.Catalog != nil {
		guideFlags, err = s.deps.Catalog.ListGuideFlags(ctx, false)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	cards := make([]templates.WorkCard, 0, len(works))
	for _, wk := range works {
		if wk.MaxLevel > 1 {
			continue
		}
		if mediaType != "" && wk.MediaType != mediaType {
			continue
		}
		cards = append(cards, s.buildWorkCard(r, wk, guideFlags, false))
	}

	title := profile.DisplayName
	if title == "" {
		title = "@" + profile.Username
	}
	loc := i18n.LocaleFromContext(ctx)
	view := helperProfileView{
		BaseData:   s.baseData(r, "helpers", title),
		Helper:     *profile,
		Initials:   helperInitials(profile.DisplayName, profile.Username),
		MediaType:  mediaType,
		MediaTypes: s.mediaOptions(loc),
		Works:      cards,
		Page:       page,
		HasPrev:    page > 1,
		HasNext:    hasNext,
		PrevPage:   page - 1,
		NextPage:   page + 1,
	}
	s.renderer.Render(w, http.StatusOK, "helper_profile.html", view)
}
