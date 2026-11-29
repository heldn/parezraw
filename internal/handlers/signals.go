package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/moderation"
	"parezraw/internal/signals"
)

const signalsTimeout = 25 * time.Second

// workFromPayload maps a submission to the identifiers the signal sources use.
func workFromPayload(p moderation.SubmissionPayload) signals.Work {
	return signals.Work{
		MediaType:   p.MediaType,
		Source:      p.ExternalSource,
		ExternalID:  strings.TrimSpace(p.ExternalID),
		Title:       firstNonEmpty(p.TitleEN, p.TitleRomaji),
		ReleaseYear: p.ReleaseYear,
	}
}

// fetchSignals returns cached-or-fresh signals for a submission, or nil when
// the source is unsupported or everything failed (callers treat nil as "none").
func (s *server) fetchSignals(ctx context.Context, p moderation.SubmissionPayload, refresh bool) *signals.Signals {
	if s.deps.Signals == nil {
		return nil
	}
	w := workFromPayload(p)
	if !signals.Supported(w) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, signalsTimeout)
	defer cancel()
	sig, err := s.deps.Signals.Fetch(ctx, w, refresh)
	if err != nil || sig.Empty() {
		return nil
	}
	return sig
}

// handleAdminSignals returns third-party content signals for one submission
// (POST /admin/submissions/{id}/signals, refresh=1 bypasses the week cache).
func (s *server) handleAdminSignals(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil || s.deps.Signals == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	subID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || subID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	sub, err := s.deps.Moderation.GetSubmission(r.Context(), subID)
	if errors.Is(err, moderation.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed"})
		return
	}
	sig := s.fetchSignals(r.Context(), sub.Payload, r.URL.Query().Get("refresh") == "1")
	writeJSON(w, http.StatusOK, map[string]any{"signals": sig})
}

// handleAPIKurdishTitles returns Wikidata's Sorani/Kurmanji titles for a
// lookup result so the submit form can pre-fill them
// (GET /api/kurdish-titles?type=anime&source=anilist&id=20&title=Naruto).
func (s *server) handleAPIKurdishTitles(w http.ResponseWriter, r *http.Request) {
	if s.deps.LookupLimiter != nil && !s.deps.LookupLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
		return
	}
	q := r.URL.Query()
	work := signals.Work{
		MediaType:  strings.TrimSpace(q.Get("type")),
		Source:     strings.TrimSpace(q.Get("source")),
		ExternalID: strings.TrimSpace(q.Get("id")),
		Title:      strings.TrimSpace(q.Get("title")),
	}
	if _, err := strconv.ParseInt(work.ExternalID, 10, 64); err != nil || s.deps.Signals == nil || !signals.Supported(work) {
		writeJSON(w, http.StatusOK, signals.KurdishTitles{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signalsTimeout)
	defer cancel()
	t, err := s.deps.Signals.KurdishTitlesFor(ctx, work)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "lookup failed"})
		return
	}
	writeJSON(w, http.StatusOK, t)
}
