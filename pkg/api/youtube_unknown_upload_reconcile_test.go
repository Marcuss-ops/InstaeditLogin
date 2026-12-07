package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Marcuss-ops/InstaeditLogin/internal/auth"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/go-chi/chi/v5"
)

type unknownUploadStoreFake struct {
	publication *models.YouTubeTargetPublication
	videoID     string
	called      int
}

func (s *unknownUploadStoreFake) FindByPostTargetID(context.Context, int64) (*models.YouTubeTargetPublication, error) {
	return s.publication, nil
}
func (s *unknownUploadStoreFake) ReconcileUnknownUpload(_ context.Context, _ int64, videoID string) error {
	s.called++
	s.videoID = videoID
	return nil
}

func TestHandleReconcileUnknownYouTubeUpload_VerifiesPrivateChannelVideo(t *testing.T) {
	store := &unknownUploadStoreFake{publication: &models.YouTubeTargetPublication{
		ID: 77, PlatformAccountID: 42, State: string(models.YouTubeDeliveryUploadResultUnknown),
	}}
	r := &Router{
		postStore: &mockPostStore{findTargetByIDFn: func(int64) (*models.PostTarget, error) {
			return &models.PostTarget{ID: 11, PlatformAccountID: 42}, nil
		}},
		userRepo: &mockUserStore{findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{ID: 42, UserID: 7, Platform: models.PlatformYouTube, PlatformUserID: "channel-abc"}, nil
		}},
		youtubeUnknownUploadStore: store,
		vault: &mockCredentialVault{getFn: func(context.Context, int64, string) (*models.OAuthToken, error) {
			return &models.OAuthToken{AccessToken: "token"}, nil
		}},
		youTubeSvc: &mockYouTubeOAuthServiceForEditor{getVideoFn: func(_ context.Context, token, videoID string) (*models.YouTubeVideoDetails, error) {
			if token != "token" || videoID != "video-123" {
				t.Fatalf("GetYouTubeVideo(%q, %q)", token, videoID)
			}
			return &models.YouTubeVideoDetails{ID: videoID, ChannelID: "channel-abc", Privacy: "private"}, nil
		}},
	}
	req := httptest.NewRequest("POST", "/api/v1/post-targets/11/reconcile-upload", strings.NewReader(`{"youtube_video_id":"video-123"}`))
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", "11")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.NewUserIdentity(7, 1, 1)))
	res := httptest.NewRecorder()
	r.handleReconcileUnknownYouTubeUpload(res, req)
	if res.Code != 200 {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	if store.called != 1 || store.videoID != "video-123" {
		t.Fatalf("repository reconciliation called=%d videoID=%q", store.called, store.videoID)
	}
}

func TestHandleReconcileUnknownYouTubeUpload_RejectsNonPrivateVideo(t *testing.T) {
	store := &unknownUploadStoreFake{publication: &models.YouTubeTargetPublication{
		ID: 77, PlatformAccountID: 42, State: string(models.YouTubeDeliveryUploadResultUnknown),
	}}
	r := &Router{
		postStore: &mockPostStore{findTargetByIDFn: func(int64) (*models.PostTarget, error) {
			return &models.PostTarget{ID: 11, PlatformAccountID: 42}, nil
		}},
		userRepo: &mockUserStore{findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{ID: 42, UserID: 7, Platform: models.PlatformYouTube, PlatformUserID: "channel-abc"}, nil
		}},
		youtubeUnknownUploadStore: store,
		vault: &mockCredentialVault{getFn: func(context.Context, int64, string) (*models.OAuthToken, error) {
			return &models.OAuthToken{AccessToken: "token"}, nil
		}},
		youTubeSvc: &mockYouTubeOAuthServiceForEditor{getVideoFn: func(_ context.Context, _, videoID string) (*models.YouTubeVideoDetails, error) {
			return &models.YouTubeVideoDetails{ID: videoID, ChannelID: "channel-abc", Privacy: "public"}, nil
		}},
	}
	req := httptest.NewRequest("POST", "/api/v1/post-targets/11/reconcile-upload", strings.NewReader(`{"youtube_video_id":"video-123"}`))
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", "11")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.NewUserIdentity(7, 1, 1)))
	res := httptest.NewRecorder()
	r.handleReconcileUnknownYouTubeUpload(res, req)
	if res.Code != 409 {
		t.Fatalf("status=%d body=%s, want 409", res.Code, res.Body.String())
	}
	if store.called != 0 {
		t.Fatalf("unsafe video was persisted, calls=%d", store.called)
	}
}
