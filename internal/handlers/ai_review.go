package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/ai"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
)

const (
	aiReviewCacheTTL = 30 * 24 * time.Hour
	aiReviewTimeout  = 50 * time.Second
	// aiReviewCacheVersion bumps when the prompt/schema changes so old results are not reused.
	aiReviewCacheVersion = "v2" // v2: prompt includes external signals
)

type aiReviewResponse struct {
	Review *ai.Review        `json:"review"`
	Cached bool              `json:"cached"`
	Labels map[string]string `json:"labels"`
}

func (s *server) aiEnabled(ctx context.Context) bool {
	return s.deps.AI != nil && s.deps.AI.Configured(ctx)
}

// handleAdminAIReview returns a Gemini pre-review for one submission
// (POST /admin/submissions/{id}/ai-review). Results are cached per submission
// and admin locale so each item spends free-tier quota once; refresh=1 forces
// a new check. The review is advisory only: it never changes the submission.
func (s *server) handleAdminAIReview(w http.ResponseWriter, r *http.Request) {
	if !s.aiEnabled(r.Context()) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "not_configured"})
		return
	}
	if s.deps.Moderation == nil || s.deps.Catalog == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed"})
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
	guideFlags, err := s.deps.Catalog.ListGuideFlags(r.Context(), false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed"})
		return
	}

	loc := i18n.LocaleFromContext(r.Context())
	labels := map[string]string{}
	in := ai.ReviewInput{
		MediaType:      sub.Payload.MediaType,
		ExternalSource: sub.Payload.ExternalSource,
		ExternalID:     sub.Payload.ExternalID,
		TitleCKB:       sub.Payload.TitleCKB,
		TitleKMR:       sub.Payload.TitleKMR,
		TitleEN:        sub.Payload.TitleEN,
		TitleAR:        sub.Payload.TitleAR,
		TitleJA:        sub.Payload.TitleJA,
		TitleRomaji:    sub.Payload.TitleRomaji,
		SynopsisCKB:    sub.Payload.SynopsisCKB,
		SynopsisEN:     sub.Payload.SynopsisEN,
		SynopsisAR:     sub.Payload.SynopsisAR,
		Genres:         sub.Payload.Genres,
		ReleaseYear:    sub.Payload.ReleaseYear,
		SubmittedFlags: map[string]int16{},
		Language:       loc,
	}
	for _, gf := range guideFlags {
		if gf.Category == "exception" {
			continue
		}
		// English labels/descriptions give the model the clearest definitions.
		in.Flags = append(in.Flags, ai.FlagDef{Key: gf.Key, Label: guideLabel(gf, "en"), Description: guideDesc(gf, "en")})
		labels[gf.Key] = guideLabel(gf, loc)
		in.SubmittedFlags[gf.Key] = int16(sub.Payload.Flags[gf.Key].Level)
	}

	cacheKey := fmt.Sprintf("ai_review:%s:%d:%s", aiReviewCacheVersion, subID, loc)
	refresh := r.URL.Query().Get("refresh") == "1"
	if s.deps.AICache != nil && !refresh {
		if raw, ok, err := s.deps.AICache.Get(r.Context(), cacheKey); err == nil && ok {
			var rv ai.Review
			if json.Unmarshal(raw, &rv) == nil {
				writeJSON(w, http.StatusOK, aiReviewResponse{Review: &rv, Cached: true, Labels: labels})
				return
			}
		}
	}

	in.Poster = s.pendingPosterBytes(sub.Payload.PosterURL)
	if sig := s.fetchSignals(r.Context(), sub.Payload, false); sig != nil {
		in.Signals = sig
	}

	ctx, cancel := context.WithTimeout(r.Context(), aiReviewTimeout)
	defer cancel()
	rv, err := s.deps.AI.ReviewSubmission(ctx, in)
	if err != nil {
		switch {
		case errors.Is(err, ai.ErrQuotaExceeded):
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "quota"})
		case errors.Is(err, ai.ErrNotConfigured):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "not_configured"})
		default:
			log.Printf("ai review submission %d: %v", subID, err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed"})
		}
		return
	}
	rv.Model = s.deps.AI.ModelName(r.Context())
	rv.CreatedAt = time.Now().UTC()

	if s.deps.AICache != nil {
		if raw, err := json.Marshal(rv); err == nil {
			if err := s.deps.AICache.Put(r.Context(), cacheKey, raw, rv.CreatedAt.Add(aiReviewCacheTTL)); err != nil {
				log.Printf("ai review cache put %d: %v", subID, err)
			}
		}
	}
	writeJSON(w, http.StatusOK, aiReviewResponse{Review: rv, Cached: false, Labels: labels})
}

// pendingPosterBytes loads a staged upload ("pending:<hex>.jpg") so the model
// can check it. Remote posters come from allow-listed metadata hosts matched
// to the work, so only user uploads are sent.
func (s *server) pendingPosterBytes(posterURL string) []byte {
	name, ok := strings.CutPrefix(posterURL, "pending:")
	if !ok || s.deps.DataDir == "" || !pendingPosterNameRegex.MatchString(name) {
		return nil
	}
	f, err := os.Open(filepath.Join(s.deps.DataDir, "pending", name))
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 5<<20+1))
	if err != nil || len(raw) > 5<<20 {
		return nil
	}
	return raw
}
