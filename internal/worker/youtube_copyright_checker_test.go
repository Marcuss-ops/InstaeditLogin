package worker

import (
	"context"
	"testing"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/credentials"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

type copyrightCycleStore struct {
	candidate models.YouTubeCopyrightCandidate
	result    chan models.YouTubeCopyrightResult
	err       chan error
}

func (s *copyrightCycleStore) ListPendingCopyrightChecks(_ context.Context, limit int, _ time.Time) ([]models.YouTubeCopyrightCandidate, error) {
	if limit != 100 {
		return nil, nil
	}
	return []models.YouTubeCopyrightCandidate{s.candidate}, nil
}

func (s *copyrightCycleStore) MarkCopyrightChecked(_ context.Context, id int64, result models.YouTubeCopyrightResult) error {
	if id != s.candidate.ID {
		s.err <- context.Canceled
		return nil
	}
	s.result <- result
	return nil
}

func (s *copyrightCycleStore) MarkCopyrightCheckError(_ context.Context, _ int64, _ string) error {
	s.err <- context.DeadlineExceeded
	return nil
}

type copyrightCycleProvider struct {
	*mockProvider
	check *services.YouTubeCopyrightCheck
}

func (p *copyrightCycleProvider) CheckCopyright(context.Context, string, string) (*services.YouTubeCopyrightCheck, error) {
	return p.check, nil
}

func TestYouTubeCopyrightWorkerScheduledCyclePersistsVerifiedResult(t *testing.T) {
	store := &copyrightCycleStore{
		candidate: models.YouTubeCopyrightCandidate{ID: 7, PlatformAccountID: 9, VideoID: "video-1"},
		result:    make(chan models.YouTubeCopyrightResult, 1),
		err:       make(chan error, 1),
	}
	provider := &copyrightCycleProvider{
		mockProvider: &mockProvider{baseMockProvider: baseMockProvider{platform: models.PlatformYouTube}},
		check: &services.YouTubeCopyrightCheck{
			Status: "clear", Message: "no current restriction", ProcessingStatus: "succeeded",
			BlockedRegions: []string{}, AllowedRegions: []string{},
		},
	}
	cap := services.NewCapabilityRouter()
	cap.Register(models.PlatformYouTube, provider)
	users := &mockUserStore{findPlatformAccountFn: func(id int64) (*models.PlatformAccount, error) {
		if id != 9 {
			t.Fatalf("platform account id=%d, want 9", id)
		}
		return &models.PlatformAccount{ID: id, Platform: models.PlatformYouTube}, nil
	}}
	vault := &mockCredentialVault{renewFn: func(_ context.Context, id int64, tokenType string, refresh credentials.TokenRefresher) (*models.OAuthToken, error) {
		if id != 9 || tokenType != models.TokenTypeBearer || refresh == nil {
			t.Fatalf("unexpected token renewal args: account=%d type=%q refresh_nil=%v", id, tokenType, refresh == nil)
		}
		return &models.OAuthToken{AccessToken: "fresh-token"}, nil
	}}
	worker := NewYouTubeCopyrightWorker(store, users, cap, vault, time.Hour, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()

	select {
	case result := <-store.result:
		if result.Status != models.YouTubeCopyrightClear || result.ProcessingStatus != "succeeded" {
			t.Fatalf("copyright result=%+v, want verified clear", result)
		}
		if result.BlockedRegions == nil || len(result.BlockedRegions) != 0 || result.AllowedRegions == nil || len(result.AllowedRegions) != 0 {
			t.Fatalf("region lists=%#v/%#v, want non-nil empty slices", result.BlockedRegions, result.AllowedRegions)
		}
	case err := <-store.err:
		t.Fatalf("scheduled copyright cycle recorded an error: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled copyright worker did not run its initial check")
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("worker.Run error=%v, want context cancellation", err)
	}
}
