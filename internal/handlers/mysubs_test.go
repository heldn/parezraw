package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"parezraw/internal/moderation"
)

// ListSubmissionsByUser for the in-memory fake: everything recorded for that user is "pending".
func (m *fakeModeration) ListSubmissionsByUser(_ context.Context, userID int64, _ int) ([]moderation.Submission, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]moderation.Submission, 0)
	for i := len(m.submissions) - 1; i >= 0; i-- {
		rec := m.submissions[i]
		if rec.UserID != nil && *rec.UserID == userID {
			out = append(out, moderation.Submission{
				ID: int64(i + 1), SubmitterUserID: rec.UserID, Payload: rec.Payload,
				Status: "pending", CreatedAt: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC),
			})
		}
	}
	return out, nil
}

func TestAccountShowsMySubmissionsAndEmptyStates(t *testing.T) {
	f := newAdminFixtures(t)
	helper := f.loginAs(t, "helper")

	// Nothing submitted yet -> friendly empty state with a submit button.
	rec := adminGet(t, f, "/en/account", helper)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /en/account = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "My submissions") || !strings.Contains(body, "You haven&#39;t submitted anything yet.") {
		t.Fatalf("account page lacks the empty 'My submissions' section")
	}

	// After a submission it is listed with its title and pending status.
	uid := int64(0)
	for _, u := range f.auth.users {
		if u.Username == "user-helper" {
			uid = u.ID
		}
	}
	if _, err := f.mod.CreateSubmission(context.Background(), &uid, "h", moderation.SubmissionPayload{
		MediaType: "anime", TitleEN: "My Listed Show",
	}); err != nil {
		t.Fatalf("CreateSubmission: %v", err)
	}
	body = adminGet(t, f, "/en/account", helper).Body.String()
	if !strings.Contains(body, "My Listed Show") || !strings.Contains(body, "Waiting for review") {
		t.Fatalf("account page does not list the helper's submission with its status")
	}

	// Search with no results invites the visitor to submit it, with the title prefilled.
	sr := adminGet(t, f, "/en/search?q=Nothing+Like+This", nil).Body.String()
	if !strings.Contains(sr, "Submit this work") || !strings.Contains(sr, "/submit?title=Nothing") {
		t.Fatalf("empty search should offer a prefilled submit link")
	}
	sub := httptest.NewRecorder()
	f.router.ServeHTTP(sub, httptest.NewRequest(http.MethodGet, "/en/submit?title=Nothing+Like+This", nil))
	if !strings.Contains(sub.Body.String(), `value="Nothing Like This"`) {
		t.Fatalf("submit form should prefill the title from ?title=")
	}
}
