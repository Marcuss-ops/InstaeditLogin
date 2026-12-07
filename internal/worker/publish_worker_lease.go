package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

const maxPublishTargetAttempts = 8

// updateTargetStatus persists a child-job mutation with a lease CAS when the
// SQL repository supports it. The fallback keeps older in-memory fixtures
// usable while production always takes the lease-aware branch.
func (w *PublishWorker) syncContentPackageState(ctx context.Context, post *models.Post) {
	if w.packageStateSync == nil || post == nil {
		return
	}
	packageID, ok := contentPackageIDFromMetadata(post.Metadata)
	if !ok {
		return
	}
	if err := w.packageStateSync.SyncPublicationState(ctx, packageID); err != nil {
		w.logger.Warn("publish worker: content package state sync failed", "package_id", packageID, "post_id", post.ID, "error", err)
	}
}

func (w *PublishWorker) updateTargetStatus(ctx context.Context, target *models.PostTarget) error {
	if leaseStore, ok := w.postRepo.(LeaseAwarePublisherPostStore); ok {
		if err := leaseStore.UpdateStatusWithLease(target, w.workerID); err != nil {
			return err
		}
		return nil
	}
	return w.postRepo.UpdateStatus(target)
}

func publishRetryBackoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	backoff := 5 * time.Second
	for i := 0; i < attempt && backoff < 5*time.Minute; i++ {
		backoff *= 2
	}
	if backoff > 5*time.Minute {
		return 5 * time.Minute
	}
	return backoff
}

func (w *PublishWorker) retryTarget(ctx context.Context, target *models.PostTarget, reason string) error {
	if leaseStore, ok := w.postRepo.(LeaseAwarePublisherPostStore); ok {
		if target.AttemptCount+1 >= maxPublishTargetAttempts {
			if err := w.deadLetterTarget(ctx, target, reason); err != nil {
				return err
			}
			target.AttemptCount++
			if post, err := w.postRepo.FindByID(target.PostID); err == nil {
				w.markExternalDeliveryDeadLetter(ctx, post, reason)
			} else {
				w.logger.Error("publish worker: load post for terminal external delivery status failed", "post_id", target.PostID, "error", err)
			}
			return nil
		}
		next := time.Now().Add(publishRetryBackoff(target.AttemptCount))
		if err := leaseStore.MarkRetrying(target.ID, w.workerID, reason, next); err != nil {
			return err
		}
		target.Status = models.PostStatusRetrying
		target.NextAttemptAt = &next
		target.AttemptCount++
		target.ErrorMessage = reason
		return nil
	}
	return w.postRepo.UpdateStatus(target)
}

func (w *PublishWorker) deadLetterTarget(ctx context.Context, target *models.PostTarget, reason string) error {
	if leaseStore, ok := w.postRepo.(LeaseAwarePublisherPostStore); ok {
		if err := leaseStore.MarkDeadLetter(target.ID, w.workerID, reason); err != nil {
			return err
		}
		target.Status = models.PostStatusDLQ
		target.ErrorMessage = reason
		target.LastErrorCode = "DLQ"
		now := time.Now()
		target.CompletedAt = &now
		return nil
	}
	return w.postRepo.UpdateStatus(target)
}

var errPublishLeaseLost = errors.New("publish child job lease lost")

func wrapPublishLeaseError(targetID int64, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("publish child target %d: %w", targetID, err)
}

var _ = context.Background
var _ = errPublishLeaseLost
