package handlers

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/catalog"
	"parezraw/internal/moderation"
	"parezraw/internal/templates"
)

type helpersLeaderboardView struct {
	templates.BaseData
	Helpers []moderation.HelperSummary
}

type helperProfileView struct {
	templates.BaseData
	Helper moderation.HelperSummary
	Works  []templates.WorkCard
}

func (s *server) handleHelpersLeaderboard(w http.ResponseWriter, r *http.Request) {
	var helpers []moderation.HelperSummary
	if s.deps.Moderation != nil {
		var err error
		helpers, err = s.deps.Moderation.ListLeaderboard(r.Context(), 100)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	view := helpersLeaderboardView{
		BaseData: s.baseData(r, "helpers", s.t(r, "helpers.title")),
		Helpers:  helpers,
	}
	s.renderer.Render(w, http.StatusOK, "helpers.html", view)
}

func (s *server) handleHelperProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}

	username := chi.URLParam(r, "username")
	profile, err := s.deps.Moderation.GetHelperProfile(r.Context(), username)
	if errors.Is(err, moderation.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	var guideFlags []catalog.GuideFlag
	if s.deps.Catalog != nil {
		var err error
		guideFlags, err = s.deps.Catalog.ListGuideFlags(r.Context(), false)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
	}

	cards := make([]templates.WorkCard, 0, len(profile.Works))
	for _, wk := range profile.Works {
		cards = append(cards, s.buildWorkCard(r, wk, guideFlags, wk.MaxLevel >= 2))
	}

	title := profile.DisplayName
	if title == "" {
		title = "@" + profile.Username
	}
	view := helperProfileView{
		BaseData: s.baseData(r, "helpers", title),
		Helper:   *profile,
		Works:    cards,
	}
	s.renderer.Render(w, http.StatusOK, "helper_profile.html", view)
}
