package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

type copyrightYouTubeService struct{ YouTubeOAuthService }

func (s copyrightYouTubeService) ListPrivateVideos(ctx context.Context, accessToken, channelID, pageToken string) (*services.YouTubeVideoPage, error) {
	return s.YouTubeOAuthService.ListEditableVideos(ctx, accessToken, channelID, pageToken)
}

func (s copyrightYouTubeService) CheckCopyright(_ context.Context, _, videoID string) (*services.YouTubeCopyrightCheck, error) {
	return &services.YouTubeCopyrightCheck{Status: "clear", Message: "clear:" + videoID}, nil
}

func TestVeloxDestinationVideosReturnsPrivateOnlyAndCopyright(t *testing.T) {
	const workspaceID, accountID = int64(42), int64(9)
	account := &models.PlatformAccount{ID: accountID, Platform: models.PlatformYouTube, PlatformUserID: "UCtest", Status: models.AccountStatusActive}
	userLookup := &mockUserLookup{platformAccounts: map[int64]*models.PlatformAccount{accountID: account}}
	workspaceLookup := &mockWorkspaceLookupResolve{
		findByIDResult:    &models.Workspace{ID: workspaceID},
		findChannelResult: &models.WorkspaceChannel{WorkspaceID: workspaceID, PlatformAccountID: accountID, Enabled: true},
	}
	destination := &mockExternalDestinationStore{GetByIDResult: &models.ExternalDestination{
		ID: "extdst_test", WorkspaceID: workspaceID, PlatformAccountID: accountID, Enabled: true,
	}}
	youtube := &mockYouTubeOAuthServiceForEditor{listEditableVideosFn: func(_ context.Context, accessToken, channelID, pageToken string) (*services.YouTubeVideoPage, error) {
		if accessToken != "fake-renewed-bearer-for-test" || channelID != "UCtest" || pageToken != "page-1" {
			t.Fatalf("unexpected YouTube call args: token=%q channel=%q page=%q", accessToken, channelID, pageToken)
		}
		return &services.YouTubeVideoPage{Items: []models.YouTubeVideoDetails{
			{ID: "private1", Privacy: "private", UploadStatus: "processed"},
			{ID: "unlisted1", Privacy: "unlisted", UploadStatus: "processed"},
		}, NextPageToken: "page-2"}, nil
	}}
	module := NewVeloxModule(VeloxModuleDeps{
		ExternalDestinationStore: destination,
		WorkspaceStore:           wrapWorkspaceLookupResolve(workspaceLookup),
		UserStore:                wrapUserLookup(userLookup),
		CredentialVault:          &fakeVault{},
		YouTubeService:           copyrightYouTubeService{YouTubeOAuthService: youtube},
		VeloxAPIToken:            testVeloxAPIToken,
	})
	mux := chi.NewRouter()
	module.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/velox/destinations/extdst_test/videos?workspace_id=42&page_token=page-1", nil)
	req.Header.Set("Authorization", "Bearer "+testVeloxAPIToken)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var body destinationVideosResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].ID != "private1" || body.Items[0].Copyright == nil || body.Items[0].Copyright.Status != "clear" || body.Items[0].CopyrightSource != "youtube_live" || body.Items[0].CopyrightCheckedAt == nil || body.NextPageToken != "page-2" {
		t.Fatalf("unexpected response: %+v", body)
	}
}
