package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/auth"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/repository"
)

type calendarPackageStore struct {
	repository.ContentPackageStore
	records      []repository.ContentPackageCalendarRecord
	targets      []*models.ContentPackageTarget
	publications []*models.ContentPackagePublicationStatus
	from, to     time.Time
	limit        int
}

func (s *calendarPackageStore) ListCalendarPackages(_ context.Context, workspaceID int64, from, to time.Time, limit int) ([]repository.ContentPackageCalendarRecord, error) {
	if workspaceID != 7 {
		return nil, context.Canceled
	}
	s.from, s.to, s.limit = from, to, limit
	return s.records, nil
}

func (s *calendarPackageStore) ListCalendarTargets(_ context.Context, packageIDs []int64) (map[int64][]*models.ContentPackageTarget, error) {
	result := make(map[int64][]*models.ContentPackageTarget, len(packageIDs))
	for _, id := range packageIDs {
		result[id] = s.targets
	}
	return result, nil
}

func (s *calendarPackageStore) ListCalendarPublicationStatuses(_ context.Context, packageIDs []int64) (map[int64][]*models.ContentPackagePublicationStatus, error) {
	result := make(map[int64][]*models.ContentPackagePublicationStatus, len(packageIDs))
	for _, id := range packageIDs {
		result[id] = s.publications
	}
	return result, nil
}

func TestHandleListContentPackageCalendar_ReturnsScheduleMetadataTargetsAndDeliveryStatus(t *testing.T) {
	scheduledAt := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	store := &calendarPackageStore{
		records: []repository.ContentPackageCalendarRecord{{
			Package:  &models.ContentPackage{ID: 31, WorkspaceID: 7, State: models.ContentPackageStateScheduled},
			Metadata: &models.ContentMetadataRevision{ContentPackageID: 31, Title: "Titolo salvato", Description: "Descrizione salvata"},
			Schedule: &models.ContentSchedule{ID: 41, ContentPackageID: 31, ScheduledAt: scheduledAt, Status: "scheduled"},
		}},
		targets:      []*models.ContentPackageTarget{{ContentPackageID: 31, PlatformAccountID: 91, Language: "it", PrivacyStatus: "private", Enabled: true}},
		publications: []*models.ContentPackagePublicationStatus{{ContentPackageID: 31, TargetAccountID: 91, Language: "it", UploadJobStatus: "completed", TargetStatus: "published", YouTubeVideoID: stringPointer("yt-91"), YouTubeVideoURL: "https://www.youtube.com/watch?v=yt-91"}},
	}
	r := &Router{
		contentPackageStore: store,
		userRepo: &mockUserStore{findPlatformAccountFn: func(id int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{ID: id, Username: "Canale IT"}, nil
		}},
		workspaceStore: &mockWorkspaceStore{findByIDFn: func(id int64) (*models.Workspace, error) {
			return &models.Workspace{ID: id, OwnerID: 7}, nil
		}},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/content-packages/calendar?from=2026-12-07T00:00:00Z&to=2026-12-09T00:00:00Z&limit=8", nil)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.NewUserIdentity(7, 7, 1)))
	response := httptest.NewRecorder()
	r.handleListContentPackageCalendar(response, req)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Count   int  `json:"count"`
		HasMore bool `json:"has_more"`
		Items   []struct {
			Metadata *models.ContentMetadataRevision `json:"metadata"`
			Schedule *models.ContentSchedule         `json:"schedule"`
			Targets  []struct {
				PlatformAccountID int64  `json:"platform_account_id"`
				ChannelName       string `json:"channel_name"`
			} `json:"targets"`
			Publications []*models.ContentPackagePublicationStatus `json:"publications"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Count != 1 || body.HasMore || len(body.Items) != 1 {
		t.Fatalf("unexpected page envelope: %+v", body)
	}
	item := body.Items[0]
	if item.Metadata == nil || item.Metadata.Title != "Titolo salvato" || item.Schedule == nil || !item.Schedule.ScheduledAt.Equal(scheduledAt) {
		t.Fatalf("metadata/schedule missing or wrong: %+v", item)
	}
	if len(item.Targets) != 1 || item.Targets[0].PlatformAccountID != 91 || item.Targets[0].ChannelName != "Canale IT" || len(item.Publications) != 1 || item.Publications[0].YouTubeVideoID == nil || *item.Publications[0].YouTubeVideoID != "yt-91" || item.Publications[0].YouTubeVideoURL != "https://www.youtube.com/watch?v=yt-91" {
		t.Fatalf("channel delivery data missing: %+v", item)
	}
	if store.limit != 9 || !store.from.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)) || !store.to.Equal(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("repository bounds=(%s,%s,%d)", store.from, store.to, store.limit)
	}
}

func TestHandleListContentPackageCalendar_RejectsInvalidRange(t *testing.T) {
	r := &Router{contentPackageStore: &calendarPackageStore{}, workspaceStore: &mockWorkspaceStore{findByIDFn: func(id int64) (*models.Workspace, error) {
		return &models.Workspace{ID: id, OwnerID: 7}, nil
	}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/content-packages/calendar?from=2026-12-10T00:00:00Z&to=2026-12-09T00:00:00Z", nil)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.NewUserIdentity(7, 7, 1)))
	response := httptest.NewRecorder()
	r.handleListContentPackageCalendar(response, req)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "calendar range") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}
