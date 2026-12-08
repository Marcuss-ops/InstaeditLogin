package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Marcuss-ops/InstaeditLogin/internal/auth"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

// catalogDestinationStore is the smallest ExternalDestinationStore that can
// answer the catalog's ListByWorkspace read. The other verbs belong to the
// admin and Velox routes and are never reached here.
type catalogDestinationStore struct {
	ExternalDestinationStore
	rows       []models.ExternalDestination
	err        error
	enabledArg *bool
	calls      int
}

func (s *catalogDestinationStore) ListByWorkspace(_ context.Context, _ int64, enabledOnly bool) ([]models.ExternalDestination, error) {
	s.calls++
	s.enabledArg = &enabledOnly
	return s.rows, s.err
}

func TestHandleListPublishingTargets_ReturnsYouTubeChannelsAndGroups(t *testing.T) {
	const (
		userID      = int64(1)
		workspaceID = int64(7)
	)

	userStore := &mockUserStore{
		listFilteredYouTubeAccountsFn: func(gotUserID int64, gotWorkspaceID *int64, _, _, _ string) ([]*models.PlatformAccount, error) {
			if gotUserID != userID || gotWorkspaceID == nil || *gotWorkspaceID != workspaceID {
				t.Fatalf("unexpected account scope: user=%d workspace=%v", gotUserID, gotWorkspaceID)
			}
			return []*models.PlatformAccount{
				{ID: 101, Platform: "youtube", PlatformUserID: "UC-it", Username: "Boxe IT", Status: models.AccountStatusActive},
				{ID: 102, Platform: "youtube", PlatformUserID: "UC-en", Username: "Boxe EN", Status: models.AccountStatusActive},
			}, nil
		},
	}
	r := mustNewRouterWithDefaults(
		services.NewCapabilityRouter(), userStore, auth.NewManager(testJWTSecret, 24),
		"https://app.instaedit.org", nil,
		WithWorkspaceStore(&mockWorkspaceStore{
			findByIDFn: func(id int64) (*models.Workspace, error) {
				return &models.Workspace{ID: id, OwnerID: userID}, nil
			},
			listChannelsFn: func(context.Context, int64) ([]models.WorkspaceChannel, error) {
				return []models.WorkspaceChannel{
					{WorkspaceID: workspaceID, PlatformAccountID: 101, Enabled: true},
					{WorkspaceID: workspaceID, PlatformAccountID: 102, Enabled: true},
				}, nil
			},
		}),
		WithGroupStore(&mockGroupStore{
			listByWorkspaceWithAccountsFn: func(int64) ([]models.GroupWithAccounts, error) {
				return []models.GroupWithAccounts{{
					Group:      models.Group{ID: 55, WorkspaceID: workspaceID, Name: "Boxe"},
					AccountIDs: []int64{101, 102},
				}}, nil
			},
		}),
		WithExternalDestinationStore(&fakeExternalDestinationStore{ByIDMap: map[string]*models.ExternalDestination{
			"extdst_it": {ID: "extdst_it", SourceSystem: veloxIntegrationSourceSystem, WorkspaceID: workspaceID, PlatformAccountID: 101, Enabled: true},
			"extdst_en": {ID: "extdst_en", SourceSystem: veloxIntegrationSourceSystem, WorkspaceID: workspaceID, PlatformAccountID: 102, Enabled: true},
		}}),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/publishing/targets", nil)
	withBearerJWTForWorkspace(t, req, userID, workspaceID)
	w := httptest.NewRecorder()
	r.Setup().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("catalog endpoint: want 200, got %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		WorkspaceID int64 `json:"workspace_id"`
		Channels    []struct {
			PlatformAccountID int64  `json:"platform_account_id"`
			ChannelID         string `json:"channel_id"`
			IsPublishable     bool   `json:"is_publishable"`
			ExternalID        string `json:"external_destination_id"`
			VeloxID           string `json:"velox_destination_id"`
		} `json:"channels"`
		Groups []struct {
			GroupID           int64   `json:"group_id"`
			ChannelAccountIDs []int64 `json:"channel_account_ids"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if response.WorkspaceID != workspaceID || len(response.Channels) != 2 || len(response.Groups) != 1 {
		t.Fatalf("unexpected catalog: %+v", response)
	}
	if !response.Channels[0].IsPublishable || response.Channels[0].ExternalID == "" || response.Channels[0].VeloxID == "" {
		t.Fatalf("channel destination contract missing: %+v", response.Channels[0])
	}
	if response.Groups[0].GroupID != 55 || len(response.Groups[0].ChannelAccountIDs) != 2 {
		t.Fatalf("unexpected Boxe group: %+v", response.Groups[0])
	}
}

// The catalog is the only place a consumer learns which opaque Velox
// destination a selectable channel maps to. Without it a multi-channel job
// degenerates into a name match, which the Master's delivery plan cannot
// resolve after the render has already been paid for.
func TestHandleListPublishingTargets_ExposesEnabledVeloxExternalDestinationID(t *testing.T) {
	const (
		userID      = int64(1)
		workspaceID = int64(7)
	)

	userStore := &mockUserStore{
		listFilteredYouTubeAccountsFn: func(int64, *int64, string, string, string) ([]*models.PlatformAccount, error) {
			return []*models.PlatformAccount{
				{ID: 101, Platform: "youtube", PlatformUserID: "UC-it", Username: "Storie Italiane", Status: models.AccountStatusActive},
				{ID: 102, Platform: "youtube", PlatformUserID: "UC-en", Username: "Documentari", Status: models.AccountStatusActive},
				{ID: 103, Platform: "youtube", PlatformUserID: "UC-x", Username: "News senza destinazione", Status: models.AccountStatusActive},
			}, nil
		},
	}
	destinations := &catalogDestinationStore{rows: []models.ExternalDestination{
		// Newest first, as the store orders by created_at DESC: account 102
		// has two rows and the catalog must pick one deterministically.
		{ID: "extdst_102_new", SourceSystem: "velox", WorkspaceID: workspaceID, PlatformAccountID: 102, Enabled: true},
		{ID: "extdst_102_old", SourceSystem: "velox", WorkspaceID: workspaceID, PlatformAccountID: 102, Enabled: true},
		{ID: "extdst_101", SourceSystem: "velox", WorkspaceID: workspaceID, PlatformAccountID: 101, Enabled: true},
		// Wrong source system: resolvable by someone else, never by Velox.
		{ID: "extdst_103_foreign", SourceSystem: "dropbox", WorkspaceID: workspaceID, PlatformAccountID: 103, Enabled: true},
		// Disabled rows are filtered again here, not only by the store.
		{ID: "extdst_103_disabled", SourceSystem: "velox", WorkspaceID: workspaceID, PlatformAccountID: 103, Enabled: false},
	}}

	r := mustNewRouterWithDefaults(
		services.NewCapabilityRouter(), userStore, auth.NewManager(testJWTSecret, 24),
		"https://app.instaedit.org", nil,
		WithWorkspaceStore(&mockWorkspaceStore{
			findByIDFn: func(id int64) (*models.Workspace, error) {
				return &models.Workspace{ID: id, OwnerID: userID}, nil
			},
			listChannelsFn: func(context.Context, int64) ([]models.WorkspaceChannel, error) {
				return []models.WorkspaceChannel{
					{WorkspaceID: workspaceID, PlatformAccountID: 101, Enabled: true},
					{WorkspaceID: workspaceID, PlatformAccountID: 102, Enabled: true},
					{WorkspaceID: workspaceID, PlatformAccountID: 103, Enabled: true},
				}, nil
			},
		}),
		WithGroupStore(&mockGroupStore{
			listByWorkspaceWithAccountsFn: func(int64) ([]models.GroupWithAccounts, error) {
				return nil, nil
			},
		}),
		WithExternalDestinationStore(destinations),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/publishing/targets", nil)
	withBearerJWTForWorkspace(t, req, userID, workspaceID)
	w := httptest.NewRecorder()
	r.Setup().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("catalog endpoint: want 200, got %d: %s", w.Code, w.Body.String())
	}

	var response struct {
		Channels []struct {
			PlatformAccountID     int64  `json:"platform_account_id"`
			ExternalDestinationID string `json:"external_destination_id"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if len(response.Channels) != 3 {
		t.Fatalf("want 3 channels, got %d: %s", len(response.Channels), w.Body.String())
	}

	got := make(map[int64]string, len(response.Channels))
	for _, channel := range response.Channels {
		got[channel.PlatformAccountID] = channel.ExternalDestinationID
	}
	if got[101] != "extdst_101" {
		t.Fatalf("account 101: want extdst_101, got %q", got[101])
	}
	if got[102] != "extdst_102_new" {
		t.Fatalf("account 102: want the newest extdst_102_new, got %q", got[102])
	}
	if got[103] != "" {
		t.Fatalf("account 103: foreign and disabled rows must not be exposed, got %q", got[103])
	}

	if destinations.calls != 1 || destinations.enabledArg == nil || !*destinations.enabledArg {
		t.Fatalf("destinations must be read once with enabledOnly=true, calls=%d enabledOnly=%v", destinations.calls, destinations.enabledArg)
	}
}

// A catalog with no destination store wired must keep serving channels: the
// id is omitted rather than the whole catalog failing.
func TestHandleListPublishingTargets_OmitsExternalDestinationWhenStoreMissing(t *testing.T) {
	const (
		userID      = int64(1)
		workspaceID = int64(7)
	)
	r := mustNewRouterWithDefaults(
		services.NewCapabilityRouter(),
		&mockUserStore{
			listFilteredYouTubeAccountsFn: func(int64, *int64, string, string, string) ([]*models.PlatformAccount, error) {
				return []*models.PlatformAccount{
					{ID: 101, Platform: "youtube", PlatformUserID: "UC-it", Username: "Storie Italiane", Status: models.AccountStatusActive},
				}, nil
			},
		},
		auth.NewManager(testJWTSecret, 24), "https://app.instaedit.org", nil,
		WithWorkspaceStore(&mockWorkspaceStore{
			findByIDFn: func(id int64) (*models.Workspace, error) {
				return &models.Workspace{ID: id, OwnerID: userID}, nil
			},
			listChannelsFn: func(context.Context, int64) ([]models.WorkspaceChannel, error) {
				return []models.WorkspaceChannel{{WorkspaceID: workspaceID, PlatformAccountID: 101, Enabled: true}}, nil
			},
		}),
		WithGroupStore(&mockGroupStore{
			listByWorkspaceWithAccountsFn: func(int64) ([]models.GroupWithAccounts, error) { return nil, nil },
		}),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/publishing/targets", nil)
	withBearerJWTForWorkspace(t, req, userID, workspaceID)
	w := httptest.NewRecorder()
	r.Setup().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("catalog endpoint: want 200, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "external_destination_id") {
		t.Fatalf("unwired store must omit external_destination_id: %s", w.Body.String())
	}
}
