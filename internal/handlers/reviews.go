package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
)

// reviewFlagField is one flag row in the work page review form.
type reviewFlagField struct {
	Key   string
	Label string
	Level int
	Note  string
}

func buildReviewFlagFields(loc string, guideFlags []catalog.GuideFlag, wk catalog.Work, mine *moderation.Review) []reviewFlagField {
	out := make([]reviewFlagField, 0, len(guideFlags))
	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			continue
		}
		if gf.Category == "games" && wk.MediaType != "game" && wk.Flags[gf.Key].Level == 0 {
			continue
		}
		field := reviewFlagField{Key: gf.Key, Label: guideLabel(gf, loc)}
		if entry, ok := wk.Flags[gf.Key]; ok {
			field.Level = entry.Level
			field.Note = entry.Note
		}
		if mine != nil {
			if entry, ok := mine.Flags[gf.Key]; ok {
				field.Level = entry.Level
				field.Note = entry.Note
			}
		}
		out = append(out, field)
	}
	return out
}

// attachReviews adds approved reviews, the signed-in user's own review, and
// the review form defaults to a work detail view.
func (s *server) attachReviews(r *http.Request, view *workDetailView, wk catalog.Work, guideFlags []catalog.GuideFlag) {
	if s.deps.Moderation == nil {
		return
	}
	ctx := r.Context()
	if u := auth.UserFromContext(ctx); u != nil {
		view.ReviewSignedIn = true
		rev, err := s.deps.Moderation.GetReviewForUser(ctx, wk.ID, u.ID)
		switch {
		case err == nil:
			view.MyReview = rev
		case errors.Is(err, moderation.ErrNotFound):
		default:
			log.Printf("loading review for user %d work %d: %v", u.ID, wk.ID, err)
		}
	}
	if revs, err := s.deps.Moderation.ListApprovedReviews(ctx, wk.ID, 50); err == nil {
		view.Reviews = revs
	} else {
		log.Printf("listing approved reviews for work %d: %v", wk.ID, err)
	}
	view.ReviewFlags = buildReviewFlagFields(i18n.LocaleFromContext(ctx), guideFlags, wk, view.MyReview)
}

func (s *server) handleCreateReview(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubmitLimiter != nil && !s.deps.SubmitLimiter.Allow(clientIP(r)) {
		s.renderError(w, r, http.StatusTooManyRequests, s.t(r, "error.rate_limited"))
		return
	}
	u := auth.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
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
	guideFlags, err := s.deps.Catalog.ListGuideFlags(r.Context(), false)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	if err := r.ParseForm(); err != nil {
		s.renderReviewError(w, r, work, guideFlags, s.t(r, "error.bad_request"))
		return
	}
	flags, err := parseSubmittedFlags(r, guideFlags, true)
	if err != nil || len(flags) == 0 {
		s.renderReviewError(w, r, work, guideFlags, s.t(r, "work.review_error"))
		return
	}
	note := strings.TrimSpace(r.PostForm.Get("review_note"))

	if _, err := s.deps.Moderation.UpsertReview(r.Context(), work.ID, u.ID, flags, note); err != nil {
		if errors.Is(err, moderation.ErrInvalidReview) || errors.Is(err, catalog.ErrInvalidFlag) {
			s.renderReviewError(w, r, work, guideFlags, s.t(r, "work.review_error"))
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	http.Redirect(w, r, s.pagePrefix(r.Context())+"/work/"+url.PathEscape(work.Slug)+"?review=1#reviews", http.StatusSeeOther)
}

func (s *server) renderReviewError(w http.ResponseWriter, r *http.Request, work *catalog.Work, guideFlags []catalog.GuideFlag, msg string) {
	view := s.buildWorkDetailView(r, *work, guideFlags, false, "")
	s.attachReviews(r, &view, *work, guideFlags)
	view.ReviewError = msg
	s.renderer.Render(w, http.StatusBadRequest, "work.html", view)
}

func (s *server) handleAdminApproveReview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if _, _, err := s.deps.Moderation.ApproveReview(r.Context(), id, s.adminUserID(r)); err != nil {
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, moderation.ErrNotPending):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.bad_request"))
		default:
			log.Printf("approving review %d: %v", id, err)
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}
	http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/queue?tab=reviews&msg=ok", http.StatusSeeOther)
}

func (s *server) handleAdminRejectReview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if err := s.deps.Moderation.RejectReview(r.Context(), id, s.adminUserID(r)); err != nil {
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, moderation.ErrNotPending):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.bad_request"))
		default:
			log.Printf("rejecting review %d: %v", id, err)
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}
	http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/queue?tab=reviews&msg=ok", http.StatusSeeOther)
}
