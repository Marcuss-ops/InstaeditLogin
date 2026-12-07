package worker

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

type driveDeliveryTestProvider struct {
	result *models.DeliveryResult
}

func (p *driveDeliveryTestProvider) Name() string { return models.PlatformGoogleDrive }

func (p *driveDeliveryTestProvider) Deliver(context.Context, *models.MediaAsset, *models.DeliveryDestination, string) (*models.DeliveryResult, error) {
	return p.result, nil
}

type driveExportPublicationFinalizer struct {
	calls    int
	jobID    int64
	postID   int64
	mediaID  string
	mediaURL string
}

func (f *driveExportPublicationFinalizer) MarkPublishedByUploadJobID(context.Context, int64, int64, string, string, string) error {
	return nil
}
func (f *driveExportPublicationFinalizer) MarkPublishedExportByUploadJobID(_ context.Context, jobID, postID int64, mediaID, mediaURL string) error {
	f.calls++
	f.jobID, f.postID, f.mediaID, f.mediaURL = jobID, postID, mediaID, mediaURL
	return nil
}
func (*driveExportPublicationFinalizer) MarkPublishingByUploadJobID(context.Context, int64, string, string) error {
	return nil
}
func (*driveExportPublicationFinalizer) MarkRetryWaitByUploadJobID(context.Context, int64, string, string) error {
	return nil
}
func (*driveExportPublicationFinalizer) MarkDeadLetterByUploadJobID(context.Context, int64, string, string) error {
	return nil
}
func (*driveExportPublicationFinalizer) ClearPlatformMediaByUploadJobID(context.Context, int64, string) error {
	return nil
}

func TestPublishDriveExportDoesNotPublishBeforeDelivery(t *testing.T) {
	posts := &mockPostStore{
		claimFn: func(int64) (bool, error) { return true, nil },
		findByIDFn: func(int64) (*models.Post, error) {
			return &models.Post{ID: 100, MediaURL: "https://cdn.example.test/video.mp4", Metadata: json.RawMessage(`{"folder_id":"folder-1"}`)}, nil
		},
	}
	users := &mockUserStore{
		findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{ID: 10, Platform: models.PlatformGoogleDrive, PlatformUserID: "drive-user"}, nil
		},
	}
	vault := &mockCredentialVault{}
	provider := &mockProvider{baseMockProvider: baseMockProvider{platform: models.PlatformGoogleDrive}}
	w := newTestWorker(posts, users, models.PlatformGoogleDrive, provider, vault)
	registry := services.NewDeliveryRegistry()
	if err := registry.Register(&driveDeliveryTestProvider{result: &models.DeliveryResult{
		ProviderName: models.PlatformGoogleDrive,
		Status:       "retrying",
		Metadata:     map[string]string{"error_code": "drive_auth_required"},
	}}); err != nil {
		t.Fatal(err)
	}
	w.WithDeliveryRegistry(registry)

	if err := w.publishTarget(context.Background(), scheduledTarget()); err == nil {
		t.Fatal("publishTarget: expected blocked auth error")
	}
	if posts.updateCalls != 1 || posts.updateTargets[0].Status != models.PostStatusBlockedAuth {
		t.Fatalf("target transition: got %d calls, status=%q; want one blocked_auth transition", posts.updateCalls, posts.updateTargets[0].Status)
	}
}

func TestPublishDriveExportPersistsRemoteResultBeforeCompletingTarget(t *testing.T) {
	jobID := int64(91)
	posts := &mockPostStore{
		claimFn: func(int64) (bool, error) { return true, nil },
		findByIDFn: func(int64) (*models.Post, error) {
			return &models.Post{ID: 100, UploadJobID: &jobID, Metadata: json.RawMessage(`{"folder_id":"folder-1"}`)}, nil
		},
	}
	users := &mockUserStore{findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
		return &models.PlatformAccount{ID: 10, Platform: models.PlatformGoogleDrive, PlatformUserID: "drive-user"}, nil
	}}
	w := newTestWorker(posts, users, models.PlatformGoogleDrive, &mockProvider{baseMockProvider: baseMockProvider{platform: models.PlatformGoogleDrive}}, &mockCredentialVault{})
	registry := services.NewDeliveryRegistry()
	if err := registry.Register(&driveDeliveryTestProvider{result: &models.DeliveryResult{
		ProviderName: models.PlatformGoogleDrive,
		Status:       "published",
		RemoteID:     "drive-file-91",
		RemoteURL:    "https://drive.google.com/file/d/drive-file-91/view",
	}}); err != nil {
		t.Fatal(err)
	}
	w.WithDeliveryRegistry(registry)
	finalizer := &driveExportPublicationFinalizer{}
	w.SetExternalDeliveryPublicationFinalizer(finalizer)
	target := scheduledTarget()

	if err := w.publishTarget(context.Background(), target); err != nil {
		t.Fatalf("publishTarget: %v", err)
	}
	if finalizer.calls != 1 || finalizer.jobID != jobID || finalizer.postID != target.PostID || finalizer.mediaID != "drive-file-91" || finalizer.mediaURL != "https://drive.google.com/file/d/drive-file-91/view" {
		t.Fatalf("export journal = %+v, want one write with the Drive result", finalizer)
	}
	if posts.updateCalls != 1 || posts.updateTargets[0].Status != models.PostStatusPublished || posts.updateTargets[0].PlatformPostID != "drive-file-91" {
		t.Fatalf("target update = %+v, want published with the Drive file ID", posts.updateTargets)
	}
}
