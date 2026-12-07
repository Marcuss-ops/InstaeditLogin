package worker

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

type retryBudgetPostStore struct {
	*mockPostStore
	retrying int
	dead     int
}

type retryBudgetDeliveryFinalizer struct{ deadLetterCalls int }

func (*retryBudgetDeliveryFinalizer) MarkPublishedByUploadJobID(context.Context, int64, int64, string, string, string) error {
	return nil
}
func (*retryBudgetDeliveryFinalizer) MarkPublishedExportByUploadJobID(context.Context, int64, int64, string, string) error {
	return nil
}
func (*retryBudgetDeliveryFinalizer) MarkPublishingByUploadJobID(context.Context, int64, string, string) error {
	return nil
}
func (*retryBudgetDeliveryFinalizer) MarkRetryWaitByUploadJobID(context.Context, int64, string, string) error {
	return nil
}
func (f *retryBudgetDeliveryFinalizer) MarkDeadLetterByUploadJobID(_ context.Context, uploadJobID int64, code, message string) error {
	if uploadJobID != 55 || code != "PUBLISH_RETRIES_EXHAUSTED" || message == "" {
		return fmt.Errorf("unexpected dead-letter journal args: %d %q %q", uploadJobID, code, message)
	}
	f.deadLetterCalls++
	return nil
}
func (*retryBudgetDeliveryFinalizer) ClearPlatformMediaByUploadJobID(context.Context, int64, string) error {
	return nil
}

func (s *retryBudgetPostStore) UpdateStatusWithLease(*models.PostTarget, string) error { return nil }
func (s *retryBudgetPostStore) MarkRetrying(int64, string, string, time.Time) error {
	s.retrying++
	return nil
}
func (s *retryBudgetPostStore) MarkDeadLetter(int64, string, string) error {
	s.dead++
	return nil
}
func (s *retryBudgetPostStore) UpdatePublishProgress(int64, string, int64, string, time.Duration) error {
	return nil
}
func (s *retryBudgetPostStore) ReclaimExpiredLeases(string) (int64, error) { return 0, nil }

func TestRetryTargetDeadLettersAtBoundedAttemptLimit(t *testing.T) {
	jobID := int64(55)
	store := &retryBudgetPostStore{mockPostStore: &mockPostStore{findByIDFn: func(id int64) (*models.Post, error) {
		return &models.Post{ID: id, UploadJobID: &jobID}, nil
	}}}
	finalizer := &retryBudgetDeliveryFinalizer{}
	w := &PublishWorker{postRepo: store, workerID: "worker-test", logger: slog.Default(), externalDeliveryFinalizer: finalizer}
	target := &models.PostTarget{ID: 8, PostID: 3, AttemptCount: maxPublishTargetAttempts - 1}
	if err := w.retryTarget(context.Background(), target, "translation provider unavailable"); err != nil {
		t.Fatalf("retryTarget: %v", err)
	}
	if store.dead != 1 || store.retrying != 0 {
		t.Fatalf("MarkDeadLetter=%d MarkRetrying=%d, want 1 and 0", store.dead, store.retrying)
	}
	if target.Status != models.PostStatusDLQ || target.AttemptCount != maxPublishTargetAttempts {
		t.Fatalf("target status/count = %q/%d, want dlq/%d", target.Status, target.AttemptCount, maxPublishTargetAttempts)
	}
	if finalizer.deadLetterCalls != 1 {
		t.Fatalf("external delivery dead-letter calls=%d, want 1", finalizer.deadLetterCalls)
	}
}

func TestRetryTargetRequeuesBeforeAttemptLimit(t *testing.T) {
	store := &retryBudgetPostStore{mockPostStore: &mockPostStore{}}
	w := &PublishWorker{postRepo: store, workerID: "worker-test", logger: slog.Default()}
	target := &models.PostTarget{ID: 8, PostID: 3, AttemptCount: maxPublishTargetAttempts - 2}
	if err := w.retryTarget(context.Background(), target, "temporary provider timeout"); err != nil {
		t.Fatalf("retryTarget: %v", err)
	}
	if store.dead != 0 || store.retrying != 1 {
		t.Fatalf("MarkDeadLetter=%d MarkRetrying=%d, want 0 and 1", store.dead, store.retrying)
	}
	if target.Status != models.PostStatusRetrying || target.AttemptCount != maxPublishTargetAttempts-1 {
		t.Fatalf("target status/count = %q/%d, want retrying/%d", target.Status, target.AttemptCount, maxPublishTargetAttempts-1)
	}
}

func TestMarkRateLimitedDeadLettersAtBoundedAttemptLimit(t *testing.T) {
	jobID := int64(55)
	store := &retryBudgetPostStore{mockPostStore: &mockPostStore{findByIDFn: func(id int64) (*models.Post, error) {
		return &models.Post{ID: id, UploadJobID: &jobID}, nil
	}}}
	finalizer := &retryBudgetDeliveryFinalizer{}
	w := &PublishWorker{postRepo: store, workerID: "worker-test", logger: slog.Default(), externalDeliveryFinalizer: finalizer}
	target := &models.PostTarget{ID: 8, PostID: 3, AttemptCount: maxPublishTargetAttempts - 1}
	if err := w.markRateLimited(target, &services.RateLimitError{RetryAfter: time.Minute}); err != nil {
		t.Fatalf("markRateLimited: %v", err)
	}
	if store.dead != 1 || store.retrying != 0 {
		t.Fatalf("MarkDeadLetter=%d MarkRetrying=%d, want 1 and 0", store.dead, store.retrying)
	}
	if target.Status != models.PostStatusDLQ || target.AttemptCount != maxPublishTargetAttempts {
		t.Fatalf("target status/count = %q/%d, want dlq/%d", target.Status, target.AttemptCount, maxPublishTargetAttempts)
	}
	if finalizer.deadLetterCalls != 1 {
		t.Fatalf("external delivery dead-letter calls=%d, want 1", finalizer.deadLetterCalls)
	}
}
