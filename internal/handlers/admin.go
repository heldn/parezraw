package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"parezraw/internal/auth"
	"parezraw/internal/catalog"
	"parezraw/internal/i18n"
	"parezraw/internal/moderation"
	"parezraw/internal/settings"
	"parezraw/internal/signals"
	"parezraw/internal/templates"
)

// Staged pending posters are random hex filenames written by the submit flow.
var pendingPosterNameRegex = regexp.MustCompile(`^[0-9a-f]+\.jpg$`)

var validGuideFlagCategories = map[string]bool{"creedal": true, "moral": true, "games": true, "exception": true}

var errAdminBadInput = errors.New("invalid admin form input")

// adminSection is one entry in the admin side navigation.
type adminSection struct {
	Key      string
	Href     string
	LabelKey string
	DescKey  string
	Icon     template.HTML
	Count    int
}

var adminIcons = struct {
	Dashboard   template.HTML
	Submissions template.HTML
	Reports     template.HTML
	Featured    template.HTML
	Flags       template.HTML
	Settings    template.HTML
}{
	Dashboard:   `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/></svg>`,
	Submissions: `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 5v9m0 0-3-3m3 3 3-3"/><rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 15h5m8 0h5"/></svg>`,
	Reports:     `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 9v4m0 3h.01"/><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/></svg>`,
	Featured:    `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m12 3 2.7 5.6 6.3.9-4.5 4.4 1 6.1-5.5-2.9-5.5 2.9 1-6.1L3 9.5l6.3-.9Z"/></svg>`,
	Flags:       `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 15s1-1 4-1 5 2 8 2 4-1 4-1V4s-1 1-4 1-5-2-8-2-4 1-4 1Zm0 7v-4"/></svg>`,
	Settings:    `<svg class="admin-nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1-1.6 1.7 1.7 0 0 0-1.9.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.6-1 1.7 1.7 0 0 0-.3-1.9l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.9.3h.1a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5h.1a1.7 1.7 0 0 0 1.9-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.9v.1a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1Z"/></svg>`,
}

// adminCounts powers the dashboard cards and sidebar badges.
type adminCounts struct {
	PendingSubmissions int
	PendingReports     int
	PendingReviews     int
	Featured           int
}

// adminQueueItem pairs a submission with the editable form fields rendered
// on the review page and the compact summary shown in the list.
type adminQueueItem struct {
	Submission          moderation.Submission
	FlagFields          []submitFlagField
	ExceptionFields     []submitExceptionField
	HasTarget           bool
	TargetTitle         string
	TargetIsFeatured    bool
	TargetFeaturedOrder int
	TargetKurdolphinURL string
	// RowTitle is the best display title for compact queue rows.
	RowTitle string
	// MaxLevel is derived from the payload flags for compact list badges.
	MaxLevel int16
}

type adminPageView struct {
	templates.BaseData
	Nav     []adminSection
	Active  string
	OKMsg   string
	WarnMsg string
	Counts  adminCounts

	// Section-specific payloads.
	Sub            *moderation.Submission
	Queue          []adminQueueItem
	Reports        []moderation.Report
	Reviews        []moderation.Review
	Featured       []catalog.Work
	Flags          []catalog.GuideFlag
	Settings       []settings.SettingView
	NotPending     bool
	Activity       []moderation.Activity
	ApprovedRecent int
	Tab            string
	Remaining      int
	RemainingTotal int
	// AIEnabled shows the Gemini pre-review panel on the review page.
	AIEnabled bool
	// SignalsEnabled shows the external content-signals panel (AniList/TMDB sources only).
	SignalsEnabled bool
}

func (s *server) buildAdminNav(c adminCounts) []adminSection {
	return []adminSection{
		{Key: "dashboard", Href: "/admin", LabelKey: "admin.section.dashboard", Icon: adminIcons.Dashboard},
		{Key: "queue", Href: "/admin/queue", LabelKey: "admin.section.queue", DescKey: "admin.section.submissions_desc", Icon: adminIcons.Submissions, Count: c.PendingSubmissions},
		{Key: "reports", Href: "/admin/reports", LabelKey: "admin.section.reports", DescKey: "admin.section.reports_desc", Icon: adminIcons.Reports, Count: c.PendingReports},
		{Key: "featured", Href: "/admin/featured", LabelKey: "admin.section.featured", DescKey: "admin.section.featured_desc", Icon: adminIcons.Featured},
		{Key: "flags", Href: "/admin/flags", LabelKey: "admin.section.flags", DescKey: "admin.section.flags_desc", Icon: adminIcons.Flags},
		{Key: "settings", Href: "/admin/settings", LabelKey: "admin.section.settings", DescKey: "admin.section.settings_desc", Icon: adminIcons.Settings},
	}
}

// adminViewData assembles the shared view fields every admin page needs.
func (s *server) adminViewData(r *http.Request, active string, c adminCounts) adminPageView {
	view := adminPageView{
		BaseData: s.baseData(r, "admin", s.t(r, "admin.section."+active)),
		Nav:      s.buildAdminNav(c),
		Active:   active,
		Counts:   c,
	}
	if r.URL.Query().Get("msg") == "ok" {
		view.OKMsg = s.t(r, "admin.flash_ok")
	}
	if r.URL.Query().Get("warn") == "1" {
		view.WarnMsg = s.t(r, "admin.flash_warn")
	}
	return view
}

// adminSectionCounts gathers the numbers shown on the dashboard and sidebar.
func (s *server) adminSectionCounts(r *http.Request) (c adminCounts, err error) {
	ctx := r.Context()
	if s.deps.Moderation != nil {
		if c.PendingSubmissions, err = s.deps.Moderation.CountPendingSubmissions(ctx); err != nil {
			return c, err
		}
		if c.PendingReports, err = s.deps.Moderation.CountPendingReports(ctx); err != nil {
			return c, err
		}
		if c.PendingReviews, err = s.deps.Moderation.CountPendingReviews(ctx); err != nil {
			return c, err
		}
	}
	if s.deps.Catalog != nil {
		featured, err := s.deps.Catalog.ListFeatured(ctx, 100)
		if err != nil {
			return c, err
		}
		c.Featured = len(featured)
	}
	return c, nil
}

// handleAdmin renders the dashboard overview (GET /admin).
func (s *server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	// Legacy /admin?tab=X URLs redirect to their new section pages.
	if tab := strings.TrimSpace(r.URL.Query().Get("tab")); tab != "" {
		http.Redirect(w, r, s.deps.BasePath+i18n.LocalePrefix(r.Context())+"/admin/"+tabAlias(tab), http.StatusSeeOther)
		return
	}
	if s.deps.Catalog == nil || s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	counts, err := s.adminSectionCounts(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	view := s.adminViewData(r, "dashboard", counts)
	view.BaseData.Title = s.t(r, "admin.section.dashboard")

	// Recent moderation activity feeds the dashboard timeline; a feed failure
	// degrades to an empty timeline rather than blocking the whole dashboard.
	if activity, err := s.deps.Moderation.ListRecentActivity(r.Context(), 15); err == nil {
		view.Activity = activity
	} else {
		log.Printf("admin dashboard activity feed: %v", err)
	}
	if approved, err := s.deps.Moderation.CountApprovedRecent(r.Context(), 7); err == nil {
		view.ApprovedRecent = approved
	} else {
		log.Printf("admin dashboard approved-recent count: %v", err)
	}

	s.renderer.Render(w, http.StatusOK, "admin_dashboard.html", view)
}

func tabAlias(tab string) string {
	switch tab {
	case "queue", "submissions":
		return "queue"
	case "reports":
		return "reports"
	case "featured":
		return "featured"
	case "flags":
		return "flags"
	case "settings":
		return "settings"
	default:
		return ""
	}
}

// handleAdminSubmissions renders the pending submissions list (GET /admin/submissions).
// handleAdminQueue renders the consolidated triage queue (submissions +
// reports tabs). GET /admin/queue?tab=submissions|reports.
func (s *server) handleAdminQueue(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil || s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	counts, err := s.adminSectionCounts(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	switch tab {
	case "reports", "reviews":
	default:
		tab = "submissions" // unknown or empty tabs fall back to submissions
	}
	view := s.adminViewData(r, "queue", counts)
	view.Tab = tab
	view.BaseData.Title = s.t(r, "admin.section.queue")

	if tab == "submissions" {
		subs, err := s.deps.Moderation.ListPendingSubmissions(r.Context(), 50)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		loc := i18n.LocaleFromContext(r.Context())
		for _, sub := range subs {
			item := adminQueueItem{
				Submission: sub,
				MaxLevel:   catalog.ComputeMaxLevel(sub.Payload.Flags),
				RowTitle:   queueRowTitle(loc, sub),
			}
			if sub.TargetWorkID != nil {
				existing, err := s.deps.Catalog.GetByID(r.Context(), *sub.TargetWorkID)
				if errors.Is(err, catalog.ErrNotFound) {
					// Target work vanished; approve falls back to new-work defaults.
				} else if err != nil {
					s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
					return
				} else {
					item.HasTarget = true
					item.TargetTitle, _ = pickLocalizedTitle(loc, *existing)
					item.TargetIsFeatured = existing.IsFeatured
					item.TargetFeaturedOrder = existing.FeaturedOrder
					item.TargetKurdolphinURL = existing.KurdolphinURL
				}
			}
			view.Queue = append(view.Queue, item)
		}
	} else if tab == "reviews" {
		reviews, err := s.deps.Moderation.ListPendingReviews(r.Context(), 50)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Reviews = reviews
	} else {
		reports, err := s.deps.Moderation.ListPendingReports(r.Context(), 50)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Reports = reports
	}
	s.renderer.Render(w, http.StatusOK, "admin_queue.html", view)
}

// queueRowTitle picks the best display title from a submission payload.
func queueRowTitle(loc string, sub moderation.Submission) string {
	p := sub.Payload
	order := []string{p.TitleEN, p.TitleRomaji, p.TitleCKB, p.TitleKMR, p.TitleAR, p.TitleJA}
	switch loc {
	case "ckb", "fa":
		order = []string{p.TitleCKB, p.TitleEN, p.TitleAR, p.TitleKMR, p.TitleRomaji, p.TitleJA}
	case "ar":
		order = []string{p.TitleAR, p.TitleCKB, p.TitleEN, p.TitleKMR, p.TitleRomaji, p.TitleJA}
	case "kmr":
		order = []string{p.TitleKMR, p.TitleEN, p.TitleCKB, p.TitleRomaji, p.TitleAR, p.TitleJA}
	}
	for _, c := range order {
		if t := strings.TrimSpace(c); t != "" {
			return t
		}
	}
	if sub.TargetWorkID != nil {
		return fmt.Sprintf("#%d", *sub.TargetWorkID)
	}
	return fmt.Sprintf("#%d", sub.ID)
}

// handleAdminQueueNext redirects to the oldest pending submission's review
// page, or back to the queue when nothing is pending (never loops on itself).
func (s *server) handleAdminQueueNext(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	subs, err := s.deps.Moderation.ListPendingSubmissions(r.Context(), 1)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	prefix := s.pagePrefix(r.Context())
	if len(subs) == 0 {
		http.Redirect(w, r, prefix+"/admin/queue", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("%s/admin/submissions/%d", prefix, subs[0].ID), http.StatusSeeOther)
}

// handleAdminSubmissions redirects the legacy list URL to the queue; the
// focused review route /admin/submissions/{id} is unchanged.
func (s *server) handleAdminSubmissions(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/queue", http.StatusSeeOther)
}

// handleAdminSubmissionReview renders one submission for focused review
// (GET /admin/submissions/{id}).
func (s *server) handleAdminSubmissionReview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil || s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	subID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || subID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	counts, err := s.adminSectionCounts(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	sub, err := s.deps.Moderation.GetSubmission(r.Context(), subID)
	if errors.Is(err, moderation.ErrNotFound) {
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
	loc := i18n.LocaleFromContext(r.Context())
	item := adminQueueItem{Submission: *sub}
	for _, gf := range guideFlags {
		label := guideLabel(gf, loc)
		desc := guideDesc(gf, loc)
		if gf.Category == "exception" {
			item.ExceptionFields = append(item.ExceptionFields, submitExceptionField{
				Key:     gf.Key,
				Label:   label,
				Checked: sub.Payload.Exceptions[gf.Key],
			})
			continue
		}
		entry := sub.Payload.Flags[gf.Key]
		item.FlagFields = append(item.FlagFields, submitFlagField{
			Key:         gf.Key,
			Label:       label,
			Description: desc,
			Level:       entry.Level,
			Note:        entry.Note,
		})
	}
	if sub.TargetWorkID != nil {
		existing, err := s.deps.Catalog.GetByID(r.Context(), *sub.TargetWorkID)
		if errors.Is(err, catalog.ErrNotFound) {
			// Target work vanished; approve falls back to new-work defaults.
		} else if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		} else {
			item.HasTarget = true
			item.TargetTitle, _ = pickLocalizedTitle(loc, *existing)
			item.TargetIsFeatured = existing.IsFeatured
			item.TargetFeaturedOrder = existing.FeaturedOrder
			item.TargetKurdolphinURL = existing.KurdolphinURL
		}
	}

	view := s.adminViewData(r, "queue", counts)
	view.Tab = "submissions"
	view.Sub = sub
	view.Queue = []adminQueueItem{item}
	view.NotPending = sub.Status != "pending"
	view.AIEnabled = s.aiEnabled(r.Context())
	view.SignalsEnabled = s.deps.Signals != nil && signals.Supported(workFromPayload(sub.Payload))
	if view.AIEnabled || view.SignalsEnabled {
		view.BaseData.PageJS = "/static/js/admin-ai.js?v=" + s.deps.AssetVersion
	}
	// "n of m remaining": position of this item in pending order.
	view.RemainingTotal = counts.PendingSubmissions
	if before, err := s.deps.Moderation.CountPendingSubmissionsBefore(r.Context(), sub.CreatedAt, sub.ID); err == nil {
		view.Remaining = counts.PendingSubmissions - (before + 1)
		if view.Remaining < 0 {
			view.Remaining = 0
		}
	}
	s.renderer.Render(w, http.StatusOK, "admin_review.html", view)
}

func (s *server) handleAdminApprove(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil || s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	subID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || subID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if err := r.ParseMultipartForm(maxUploadBodyBytes); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				s.renderError(w, r, http.StatusRequestEntityTooLarge, s.t(r, "error.bad_request"))
				return
			}
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
	} else if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.renderError(w, r, http.StatusRequestEntityTooLarge, s.t(r, "error.bad_request"))
			return
		}
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	sub, err := s.deps.Moderation.GetSubmission(r.Context(), subID)
	if errors.Is(err, moderation.ErrNotFound) {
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

	ov, err := s.buildApproveOverrides(r, sub, guideFlags)
	if err != nil {
		if errors.Is(err, errAdminBadInput) || errors.Is(err, catalog.ErrInvalidFlag) || errors.Is(err, catalog.ErrInvalidException) {
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	workID, _, approvedPosterURL, err := s.deps.Moderation.ApproveSubmission(r.Context(), subID, s.adminUserID(r), ov)
	if err != nil {
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, moderation.ErrDuplicateExternalWork):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.duplicate_work"))
		case errors.Is(err, moderation.ErrNotPending):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.bad_request"))
		case errors.Is(err, moderation.ErrInvalidSubmission),
			errors.Is(err, catalog.ErrInvalidFlag),
			errors.Is(err, catalog.ErrInvalidException),
			errors.Is(err, catalog.ErrFeaturedLevelTooHigh):
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		default:
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}

	warn := s.resolveApprovedPoster(r, workID, sub.Payload.PosterURL, approvedPosterURL)
	// Auto-advance triage: clean approvals jump to the next pending item;
	// poster failures surface on the queue list with the warning flash.
	if warn {
		s.redirectAdmin(w, r, "queue", true)
	} else {
		http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/queue/next", http.StatusSeeOther)
	}
}

func (s *server) handleAdminReject(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	subID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || subID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	note := strings.TrimSpace(r.PostForm.Get("admin_note"))
	if err := s.deps.Moderation.RejectSubmission(r.Context(), subID, s.adminUserID(r), note); err != nil {
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, moderation.ErrNotPending):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.bad_request"))
		case errors.Is(err, moderation.ErrInvalidSubmission):
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		default:
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}
	// Auto-advance to the next pending submission after a clean rejection.
	http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/queue/next", http.StatusSeeOther)
}

func (s *server) handleAdminResolve(w http.ResponseWriter, r *http.Request) {
	if s.deps.Moderation == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	reportID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || reportID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	status := strings.TrimSpace(r.PostForm.Get("status"))
	if err := s.deps.Moderation.ResolveReport(r.Context(), reportID, s.adminUserID(r), status); err != nil {
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, moderation.ErrNotPending):
			s.renderError(w, r, http.StatusConflict, s.t(r, "error.bad_request"))
		case errors.Is(err, moderation.ErrInvalidReport):
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		default:
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}
	s.redirectAdmin(w, r, "reports", false)
}

func (s *server) handleAdminFeatured(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	workID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("work_id")), 10, 64)
	if err != nil || workID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	featured := anyTruthyParam(r.PostForm["is_featured"])
	order := 0
	if raw := strings.TrimSpace(r.PostForm.Get("featured_order")); raw != "" {
		if order, err = strconv.Atoi(raw); err != nil || order < 0 {
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
	}
	kurl := strings.TrimSpace(r.PostForm.Get("kurdolphin_url"))
	if kurl != "" {
		safeURL := safeHTTPURL(kurl)
		if safeURL == "" {
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
		kurl = safeURL
	}

	if err := s.deps.Catalog.SetFeatured(r.Context(), workID, featured, order, kurl); err != nil {
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
		case errors.Is(err, catalog.ErrFeaturedLevelTooHigh), errors.Is(err, catalog.ErrFeaturedNotAllowed):
			// Level 2-3 works and non-approved works can NEVER appear on Home Featured.
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		default:
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		}
		return
	}
	s.redirectAdmin(w, r, "featured", false)
}

func (s *server) handleAdminFlags(w http.ResponseWriter, r *http.Request) {
	if s.deps.Catalog == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	key := strings.ToLower(strings.TrimSpace(r.PostForm.Get("key")))
	category := strings.ToLower(strings.TrimSpace(r.PostForm.Get("category")))
	if key == "" || !validGuideFlagCategories[category] {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}
	sortOrder := 0
	if raw := strings.TrimSpace(r.PostForm.Get("sort_order")); raw != "" {
		var err error
		if sortOrder, err = strconv.Atoi(raw); err != nil {
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
	}

	gf := catalog.GuideFlag{
		Key:          key,
		Category:     category,
		SortOrder:    sortOrder,
		Labels:       labelsFromForm(r, "labels_"),
		Descriptions: labelsFromForm(r, "descriptions_"),
		Active:       isTruthyParam(r.PostForm.Get("active")),
	}

	if err := s.deps.Catalog.UpsertGuideFlag(r.Context(), gf); err != nil {
		if errors.Is(err, catalog.ErrInvalidFlag) {
			s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
			return
		}
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	s.redirectAdmin(w, r, "flags", false)
}

func labelsFromForm(r *http.Request, prefix string) map[string]string {
	out := make(map[string]string, len(i18n.SupportedLocales))
	for _, loc := range i18n.SupportedLocales {
		if v := strings.TrimSpace(r.PostForm.Get(prefix + loc)); v != "" {
			out[loc] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if s.deps.Settings == nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
		return
	}

	views, err := s.deps.Settings.GetMaskedList(r.Context())
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}

	updates := make(map[string]string, 2*len(views))
	for _, v := range views {
		if _, ok := r.PostForm[v.Key]; ok {
			val := r.PostForm.Get(v.Key)
			if v.Key == "kurdolphin_banner_url" && strings.TrimSpace(val) != "" {
				safeURL := safeHTTPURL(val)
				if safeURL == "" {
					s.renderError(w, r, http.StatusBadRequest, s.t(r, "error.bad_request"))
					return
				}
				val = safeURL
			}
			updates[v.Key] = val
		}
		if cf, ok := r.PostForm["clear_"+v.Key]; ok {
			updates["clear_"+v.Key] = cf[0]
		}
	}

	if err := s.deps.Settings.SaveBulk(r.Context(), updates); err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	s.redirectAdmin(w, r, "settings", false)
}

// handleAdminSectionGet renders the standalone section pages: reports,
// featured, flags, and settings (GET /admin/{section}).
func (s *server) handleAdminSectionGet(w http.ResponseWriter, r *http.Request) {
	section := chi.URLParam(r, "section")
	counts, err := s.adminSectionCounts(r)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
		return
	}
	view := s.adminViewData(r, section, counts)

	switch section {
	case "reports":
		if s.deps.Moderation == nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		reports, err := s.deps.Moderation.ListPendingReports(r.Context(), 50)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Reports = reports
		s.renderer.Render(w, http.StatusOK, "admin_reports.html", view)
	case "featured":
		featured, err := s.deps.Catalog.ListFeatured(r.Context(), 100)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Featured = featured
		s.renderer.Render(w, http.StatusOK, "admin_featured.html", view)
	case "flags":
		flags, err := s.deps.Catalog.ListGuideFlags(r.Context(), true)
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Flags = flags
		s.renderer.Render(w, http.StatusOK, "admin_flags.html", view)
	case "settings":
		if s.deps.Settings == nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		list, err := s.deps.Settings.GetMaskedList(r.Context())
		if err != nil {
			s.renderError(w, r, http.StatusInternalServerError, s.t(r, "error.internal"))
			return
		}
		view.Settings = list
		s.renderer.Render(w, http.StatusOK, "admin_settings.html", view)
	default:
		s.renderError(w, r, http.StatusNotFound, s.t(r, "error.not_found"))
	}
}

func anyTruthyParam(vals []string) bool {
	for _, v := range vals {
		if isTruthyParam(v) {
			return true
		}
	}
	return false
}

// buildApproveOverrides merges admin edits with the submission payload. On edit approvals
// (TargetWorkID != nil) the existing work's featured state is preserved unless the form
// explicitly changes it, and is_featured is force-cleared when the merged flags reach
// max_level >= 2 so Level 2-3 works can NEVER appear on Home Featured.
func (s *server) buildApproveOverrides(r *http.Request, sub *moderation.Submission, guideFlags []catalog.GuideFlag) (moderation.ApproveOverrides, error) {
	ov := moderation.ApproveOverrides{}
	if v := strings.TrimSpace(r.PostForm.Get("title_ckb")); v != "" {
		ov.TitleCKB = v
	}
	if v := strings.TrimSpace(r.PostForm.Get("title_kmr")); v != "" {
		ov.TitleKMR = v
	}
	if v := strings.TrimSpace(r.PostForm.Get("title_en")); v != "" {
		ov.TitleEN = v
	}
	if v := strings.TrimSpace(r.PostForm.Get("title_ar")); v != "" {
		ov.TitleAR = v
	}
	if v := strings.TrimSpace(r.PostForm.Get("synopsis_ckb")); v != "" {
		ov.SynopsisCKB = v
	}
	flags, err := parseSubmittedFlags(r, guideFlags, true)
	if err != nil {
		return ov, err
	}
	ex, err := parseSubmittedExceptions(r, guideFlags)
	if err != nil {
		return ov, err
	}
	flagsSubmitted := r.PostForm.Get("flags_submitted") == "1"
	if flagsSubmitted || len(flags) > 0 {
		ov.Flags = flags
	}
	if flagsSubmitted || len(ex) > 0 {
		ov.Exceptions = ex
	}

	isFeaturedExplicit := false
	isFeatured := false
	if vals, ok := r.PostForm["is_featured"]; ok {
		isFeaturedExplicit = true
		isFeatured = anyTruthyParam(vals)
	}
	orderRaw := strings.TrimSpace(r.PostForm.Get("featured_order"))
	orderVal := 0
	if orderRaw != "" {
		var err error
		if orderVal, err = strconv.Atoi(orderRaw); err != nil || orderVal < 0 {
			return ov, fmt.Errorf("%w: invalid featured_order %q", errAdminBadInput, orderRaw)
		}
	}
	kurl, kurlPresent := r.PostForm["kurdolphin_url"]
	kurlVal := ""
	if kurlPresent {
		kurlVal = strings.TrimSpace(kurl[0])
		if kurlVal != "" {
			safeURL := safeHTTPURL(kurlVal)
			if safeURL == "" {
				return ov, fmt.Errorf("%w: invalid kurdolphin_url", errAdminBadInput)
			}
			kurlVal = safeURL
		}
	}

	if sub.TargetWorkID != nil {
		existing, err := s.deps.Catalog.GetByID(r.Context(), *sub.TargetWorkID)
		if err != nil && !errors.Is(err, catalog.ErrNotFound) {
			return ov, err
		}
		if existing != nil {
			if !isFeaturedExplicit {
				isFeatured = existing.IsFeatured
			}
			if orderRaw == "" {
				orderVal = existing.FeaturedOrder
			}
			if !kurlPresent {
				kurlVal = existing.KurdolphinURL
			}
		}
	}

	merged := sub.Payload.Flags
	if ov.Flags != nil {
		merged = ov.Flags
	}
	if isFeatured && catalog.ComputeMaxLevel(merged) >= 2 {
		isFeatured = false
		orderVal = 0
	}

	ov.IsFeatured = isFeatured
	ov.FeaturedOrder = orderVal
	ov.KurdolphinURL = kurlVal
	ov.AdminNote = strings.TrimSpace(r.PostForm.Get("admin_note"))
	return ov, nil
}

// resolveApprovedPoster persists the poster AFTER the approval transaction has committed:
// a direct upload in the approve form, a staged pending file from the submit flow, or a
// remote URL. A failure never rolls back the approval; it only logs and triggers a warning flash.
func (s *server) resolveApprovedPoster(r *http.Request, workID int64, payloadPosterURL, approvedPosterURL string) (warn bool) {
	if s.deps.Posters == nil {
		return false
	}

	posterURL := approvedPosterURL
	if posterURL == "" {
		posterURL = payloadPosterURL
	}

	if r.MultipartForm != nil {
		file, _, err := r.FormFile("poster_file")
		if err == nil {
			defer file.Close()
			path, err := s.deps.Posters.SaveFromUpload(workID, file)
			if err != nil {
				log.Printf("admin approve work %d poster_file save: %v", workID, err)
				return true
			}
			if err := s.deps.Catalog.SetPosterPath(r.Context(), workID, path); err != nil {
				log.Printf("admin approve work %d set poster path: %v", workID, err)
				return true
			}
			// Clean up any superseded staged pending file once the replacement upload succeeded.
			if name, ok := strings.CutPrefix(posterURL, "pending:"); ok && pendingPosterNameRegex.MatchString(name) && s.deps.DataDir != "" {
				_ = os.Remove(filepath.Join(s.deps.DataDir, "pending", name))
			}
			return false
		}
		if !errors.Is(err, http.ErrMissingFile) {
			log.Printf("admin approve work %d poster_file read: %v", workID, err)
			return true
		}
	}

	if posterURL == "" {
		return false
	}

	if name, ok := strings.CutPrefix(posterURL, "pending:"); ok {
		if !pendingPosterNameRegex.MatchString(name) || s.deps.DataDir == "" {
			log.Printf("admin approve work %d invalid pending poster ref %q", workID, posterURL)
			return true
		}
		fullPath := filepath.Join(s.deps.DataDir, "pending", name)
		f, err := os.Open(fullPath)
		if err != nil {
			log.Printf("admin approve work %d open pending poster %q: %v", workID, name, err)
			return true
		}
		path, err := s.deps.Posters.SaveFromUpload(workID, f)
		_ = f.Close()
		if err != nil {
			log.Printf("admin approve work %d save pending poster %q: %v", workID, name, err)
			return true
		}
		if err := s.deps.Catalog.SetPosterPath(r.Context(), workID, path); err != nil {
			log.Printf("admin approve work %d set pending poster path: %v", workID, err)
			return true
		}
		_ = os.Remove(fullPath)
		return false
	}

	path, err := s.deps.Posters.SaveFromURL(r.Context(), workID, posterURL)
	if err != nil {
		log.Printf("admin approve work %d save poster url: %v", workID, err)
		return true
	}
	if err := s.deps.Catalog.SetPosterPath(r.Context(), workID, path); err != nil {
		log.Printf("admin approve work %d set poster url path: %v", workID, err)
		return true
	}
	return false
}

func (s *server) redirectAdmin(w http.ResponseWriter, r *http.Request, section string, warn bool) {
	q := url.Values{}
	if warn {
		q.Set("warn", "1")
	} else {
		q.Set("msg", "ok")
	}
	http.Redirect(w, r, s.pagePrefix(r.Context())+"/admin/"+section+"?"+q.Encode(), http.StatusSeeOther)
}

func (s *server) adminUserID(r *http.Request) int64 {
	if u := auth.UserFromContext(r.Context()); u != nil {
		return u.ID
	}
	return 0
}
