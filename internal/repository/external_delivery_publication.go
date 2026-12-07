package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

var ErrExternalDeliveryMediaConflict = errors.New("external delivery platform media id conflict")
var ErrExternalDeliveryRetryUnavailable = errors.New("external delivery is not safely retryable")

// RetryForPublish queues only the post target linked to this external delivery.
// It requires the already-uploaded platform media checkpoint, so retrying a
// translation/privacy failure cannot restart videos.insert or create a second
// YouTube video.
func (r *ExternalDeliveryRepository) RetryForPublish(ctx context.Context, id string) (string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("external delivery retry begin: %w", err)
	}
	defer tx.Rollback()
	var mediaID sql.NullString
	var deliveryStatus string
	var uploadJobID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT platform_media_id, status, upload_job_id FROM external_deliveries WHERE id=$1 FOR UPDATE`, strings.TrimSpace(id)).Scan(&mediaID, &deliveryStatus, &uploadJobID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%w: id=%s", ErrExternalDeliveryNotFound, id)
		}
		return "", fmt.Errorf("external delivery retry lookup: %w", err)
	}
	if deliveryStatus == string(models.ExternalDeliveryStatusPublished) {
		return string(models.ExternalDeliveryStatusPublished), nil
	}
	manualDeadLetterRetry := deliveryStatus == string(models.ExternalDeliveryStatusDeadLetter)
	if manualDeadLetterRetry && !models.ExternalDeliveryStatusDeadLetter.CanOperatorTransitionTo(models.ExternalDeliveryStatusRetryWait) {
		return "", fmt.Errorf("%w: terminal delivery has no operator retry transition", ErrExternalDeliveryRetryUnavailable)
	}
	if !manualDeadLetterRetry && deliveryStatus != string(models.ExternalDeliveryStatusRetryWait) && deliveryStatus != string(models.ExternalDeliveryStatusFailed) {
		return "", fmt.Errorf("%w: delivery status=%s", ErrExternalDeliveryRetryUnavailable, deliveryStatus)
	}
	if !mediaID.Valid || strings.TrimSpace(mediaID.String) == "" {
		return "", fmt.Errorf("%w: delivery has no saved platform media id", ErrExternalDeliveryRetryUnavailable)
	}
	if !uploadJobID.Valid || uploadJobID.Int64 <= 0 {
		return "", fmt.Errorf("%w: delivery has no linked upload job", ErrExternalDeliveryRetryUnavailable)
	}
	var targetID int64
	var postID int64
	var targetStatus string
	err = tx.QueryRowContext(ctx, `SELECT p.id, p.post_id, p.status
		FROM post_targets p
		JOIN youtube_target_publications y ON y.post_target_id=p.id
		WHERE y.upload_job_id=$1
		FOR UPDATE OF p`, uploadJobID.Int64).Scan(&targetID, &postID, &targetStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: linked post has no target", ErrExternalDeliveryRetryUnavailable)
	}
	if err != nil {
		return "", fmt.Errorf("external delivery retry target lookup: %w", err)
	}
	if manualDeadLetterRetry {
		// A manual retry from the terminal state is permitted only for the
		// exact target whose YouTube checkpoint is still present. This queues
		// enrichment/privacy work against that saved video; it cannot re-enter
		// the artifact upload path or create another videos.insert request.
		var youtubeVideoID, youtubeState string
		if err := tx.QueryRowContext(ctx, `SELECT youtube_video_id, state::text
			FROM youtube_target_publications WHERE upload_job_id=$1`, uploadJobID.Int64).Scan(&youtubeVideoID, &youtubeState); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", fmt.Errorf("%w: dead-letter retry has no YouTube publication checkpoint", ErrExternalDeliveryRetryUnavailable)
			}
			return "", fmt.Errorf("external delivery retry YouTube checkpoint lookup: %w", err)
		}
		if strings.TrimSpace(youtubeVideoID) == "" || strings.TrimSpace(youtubeVideoID) != strings.TrimSpace(mediaID.String) || youtubeState != "youtube_uploaded" {
			return "", fmt.Errorf("%w: dead-letter retry requires the matching uploaded YouTube video checkpoint", ErrExternalDeliveryRetryUnavailable)
		}
	}
	switch targetStatus {
	case string(models.PostStatusPublished):
		return string(models.ExternalDeliveryStatusPublished), nil
	case string(models.PostStatusQueued), string(models.PostStatusWaitingProvider), string(models.PostStatusPublishing):
		// Already queued or owned by a worker. The request is idempotent.
		return "processing", nil
	case string(models.PostStatusFailed), string(models.PostStatusRetrying):
	case string(models.PostStatusDLQ):
		if !manualDeadLetterRetry {
			return "", fmt.Errorf("%w: target status=%s", ErrExternalDeliveryRetryUnavailable, targetStatus)
		}
	default:
		return "", fmt.Errorf("%w: target status=%s", ErrExternalDeliveryRetryUnavailable, targetStatus)
	}
	if err := lockTargetTx(tx, targetID); err != nil {
		return "", fmt.Errorf("external delivery retry lock target: %w", err)
	}
	if err := lockPostTx(tx, postID); err != nil {
		return "", fmt.Errorf("external delivery retry lock post: %w", err)
	}
	resetAttempts := 0
	allowedStatuses := `('failed','retrying')`
	if manualDeadLetterRetry {
		resetAttempts = 1
		allowedStatuses = `('failed','retrying','dlq')`
	}
	query := `UPDATE post_targets SET status='queued', next_attempt_at=NOW(), next_retry_at=NOW(),
		error_message='', last_error_code=NULL, completed_at=NULL, lease_owner_id=NULL, leased_until=NULL, heartbeat_at=NULL,
		attempt_count=CASE WHEN $2=1 THEN 0 ELSE attempt_count END, version=version+1
		WHERE id=$1 AND status IN ` + allowedStatuses
	updateResult, err := tx.ExecContext(ctx, query, targetID, resetAttempts)
	if err != nil {
		return "", fmt.Errorf("external delivery retry enqueue target: %w", err)
	}
	updated, err := updateResult.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("external delivery retry enqueue target rows affected: %w", err)
	}
	if updated != 1 {
		return "", fmt.Errorf("%w: linked target changed before retry", ErrExternalDeliveryRetryUnavailable)
	}
	if err := persistAggregatePostStatusLockedTx(tx, postID); err != nil {
		return "", fmt.Errorf("external delivery retry aggregate: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE external_deliveries SET status='retry_wait', post_id=COALESCE(post_id,$2), next_attempt_at=NOW(), updated_at=NOW(), completed_at=NULL,
		last_error_code=NULL, last_error_message=NULL WHERE id=$1`, strings.TrimSpace(id), postID); err != nil {
		return "", fmt.Errorf("external delivery retry journal: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("external delivery retry commit: %w", err)
	}
	return "processing", nil
}

// GetByUploadJobID returns the social delivery linked to an upload job.
// The unique partial index on external_deliveries.upload_job_id guarantees
// at most one result.
func (r *ExternalDeliveryRepository) GetByUploadJobID(ctx context.Context, uploadJobID int64) (*models.ExternalDelivery, error) {
	if uploadJobID <= 0 {
		return nil, errors.New("external delivery GetByUploadJobID: uploadJobID must be positive")
	}
	delivery, err := scanExternalDeliveryByRow(r.db.QueryRowContext(ctx,
		`SELECT id, source_system, external_delivery_id, idempotency_key, external_destination_id,
		        source_artifact_id, expected_sha256, expected_size_bytes, expected_mime_type,
		        download_url, metadata, publish_at, callback_url,
		        status, request_sha256,
		        upload_job_id, post_id,
		        platform_media_id, platform_url, platform_privacy_status, platform_privacy_checked_at,
		        last_error_code, last_error_message,
		        created_at, updated_at, completed_at,
		        attempt_count, max_attempts,
		        lease_expires_at, next_attempt_at, leased_by_worker_id
		 FROM external_deliveries WHERE upload_job_id = $1`, uploadJobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("external delivery GetByUploadJobID: %w", err)
	}
	return delivery, nil
}

// StampPlatformMediaByUploadJobID durably records the YouTube ID as soon as
// videos.insert returns it. Replaying the same ID is safe; a different ID is
// rejected so recovery cannot silently replace an already verified upload.
func (r *ExternalDeliveryRepository) StampPlatformMediaByUploadJobID(ctx context.Context, uploadJobID int64, mediaID, mediaURL string) error {
	if uploadJobID <= 0 || strings.TrimSpace(mediaID) == "" {
		return errors.New("external delivery StampPlatformMedia: uploadJobID and mediaID are required")
	}
	mediaID = strings.TrimSpace(mediaID)
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET platform_media_id = COALESCE(platform_media_id, $2),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($3, '')),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $2)`,
		uploadJobID, mediaID, strings.TrimSpace(mediaURL))
	if err != nil {
		return fmt.Errorf("external delivery StampPlatformMedia: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("external delivery StampPlatformMedia rows affected: %w", err)
	}
	if n == 1 {
		return nil
	}
	delivery, lookupErr := r.GetByUploadJobID(ctx, uploadJobID)
	if lookupErr != nil {
		return lookupErr
	}
	if delivery == nil {
		return nil // non-Velox upload job; no upstream delivery journal to stamp
	}
	if delivery.PlatformMediaID != nil && *delivery.PlatformMediaID != mediaID {
		return fmt.Errorf("%w: upload_job_id=%d existing=%q received=%q", ErrExternalDeliveryMediaConflict, uploadJobID, *delivery.PlatformMediaID, mediaID)
	}
	return nil
}

// MarkPublishingByUploadJobID records that the existing platform media is
// being enriched or moved to its requested visibility. A retry_wait delivery
// is resumed here only when its verified platform_media_id is present.
func (r *ExternalDeliveryRepository) MarkPublishingByUploadJobID(ctx context.Context, uploadJobID int64, mediaID, mediaURL string) error {
	if uploadJobID <= 0 || strings.TrimSpace(mediaID) == "" {
		return errors.New("external delivery MarkPublishing: uploadJobID and mediaID are required")
	}
	mediaID = strings.TrimSpace(mediaID)
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'publishing',
		     platform_media_id = COALESCE(platform_media_id, $2),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($3, '')),
		     last_error_code = NULL,
		     last_error_message = NULL,
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $2)
		   AND (status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing')
		        OR (status = 'retry_wait' AND platform_media_id IS NOT NULL))`,
		uploadJobID, mediaID, strings.TrimSpace(mediaURL))
	if err != nil {
		return fmt.Errorf("external delivery MarkPublishing: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("external delivery MarkPublishing rows affected: %w", err)
	}
	if n == 1 {
		return nil
	}
	delivery, lookupErr := r.GetByUploadJobID(ctx, uploadJobID)
	if lookupErr != nil {
		return lookupErr
	}
	if delivery == nil {
		return nil
	}
	if delivery.PlatformMediaID != nil && *delivery.PlatformMediaID != mediaID {
		return fmt.Errorf("%w: upload_job_id=%d existing=%q received=%q", ErrExternalDeliveryMediaConflict, uploadJobID, *delivery.PlatformMediaID, mediaID)
	}
	if delivery.Status == models.ExternalDeliveryStatusPublished {
		return nil
	}
	return fmt.Errorf("external delivery MarkPublishing: status %q cannot resume publication for upload_job_id=%d", delivery.Status, uploadJobID)
}

// MarkRetryWaitByUploadJobID exposes a bounded publish retry in the durable
// delivery journal. The upload_job_id filter keeps this state out of the
// artifact downloader's claim pool; retries resume from the saved media ID.
func (r *ExternalDeliveryRepository) MarkRetryWaitByUploadJobID(ctx context.Context, uploadJobID int64, code, message string) error {
	if uploadJobID <= 0 {
		return errors.New("external delivery MarkRetryWait: uploadJobID must be positive")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'retry_wait',
		     last_error_code = NULLIF($2, ''),
		     last_error_message = NULLIF($3, ''),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing', 'retry_wait')`,
		uploadJobID, strings.TrimSpace(code), strings.TrimSpace(message))
	if err != nil {
		return fmt.Errorf("external delivery MarkRetryWait: %w", err)
	}
	return checkExternalDeliveryRowsAffected(res, "MarkRetryWait", uploadJobID)
}

// MarkDeadLetterByUploadJobID closes an upstream publication journal when
// the corresponding post target exhausts its bounded publish retry budget.
// The saved media ID and URL are deliberately preserved for operator review.
func (r *ExternalDeliveryRepository) MarkDeadLetterByUploadJobID(ctx context.Context, uploadJobID int64, code, message string) error {
	if uploadJobID <= 0 {
		return errors.New("external delivery MarkDeadLetter: uploadJobID must be positive")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'dead_letter',
		     last_error_code = NULLIF($2, ''),
		     last_error_message = NULLIF($3, ''),
		     completed_at = COALESCE(completed_at, NOW()),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing', 'retry_wait', 'dead_letter')`,
		uploadJobID, strings.TrimSpace(code), strings.TrimSpace(message))
	if err != nil {
		return fmt.Errorf("external delivery MarkDeadLetter: %w", err)
	}
	return checkExternalDeliveryRowsAffected(res, "MarkDeadLetter", uploadJobID)
}

// ClearPlatformMediaByUploadJobID removes a checkpoint only when YouTube
// confirms that exact video no longer exists. This permits one safe re-upload
// after orphan detection without clearing a newer media ID.
func (r *ExternalDeliveryRepository) ClearPlatformMediaByUploadJobID(ctx context.Context, uploadJobID int64, expectedMediaID string) error {
	if uploadJobID <= 0 || strings.TrimSpace(expectedMediaID) == "" {
		return errors.New("external delivery ClearPlatformMedia: uploadJobID and expectedMediaID are required")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'retry_wait', platform_media_id = NULL, platform_url = NULL,
		     last_error_code = 'PLATFORM_MEDIA_MISSING',
		     last_error_message = 'Previously uploaded YouTube video was not found; safe re-upload required',
		     updated_at = NOW()
		 WHERE upload_job_id = $1 AND platform_media_id = $2 AND status <> 'published'`,
		uploadJobID, strings.TrimSpace(expectedMediaID))
	if err != nil {
		return fmt.Errorf("external delivery ClearPlatformMedia: %w", err)
	}
	return checkExternalDeliveryRowsAffected(res, "ClearPlatformMedia", uploadJobID)
}

func checkExternalDeliveryRowsAffected(res sql.Result, operation string, uploadJobID int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("external delivery %s rows affected: %w", operation, err)
	}
	if n == 0 {
		return nil // no upstream delivery row for a non-Velox upload job
	}
	return nil
}

// MarkPublishedByUploadJobID settles the Velox-facing journal only after the
// publish worker has verified the requested YouTube visibility. The same
// media ID is an idempotent replay; a conflicting ID never overwrites it.
func (r *ExternalDeliveryRepository) MarkPublishedByUploadJobID(ctx context.Context, uploadJobID, postID int64, mediaID, mediaURL, effectivePrivacy string) error {
	effectivePrivacy = strings.ToLower(strings.TrimSpace(effectivePrivacy))
	if uploadJobID <= 0 || postID <= 0 || strings.TrimSpace(mediaID) == "" || (effectivePrivacy != "private" && effectivePrivacy != "unlisted" && effectivePrivacy != "public") {
		return errors.New("external delivery MarkPublished: uploadJobID, postID, mediaID and verified privacy are required")
	}
	mediaID = strings.TrimSpace(mediaID)
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'published',
		     post_id = $2,
		     platform_media_id = COALESCE(platform_media_id, $3),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($4, '')),
		     platform_privacy_status = $5,
		     platform_privacy_checked_at = NOW(),
		     last_error_code = NULL,
		     last_error_message = NULL,
		     completed_at = COALESCE(completed_at, NOW()),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $3)
		   AND status <> 'published'`,
		uploadJobID, postID, mediaID, strings.TrimSpace(mediaURL), effectivePrivacy)
	if err != nil {
		return fmt.Errorf("external delivery MarkPublished: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("external delivery MarkPublished rows affected: %w", err)
	}
	if n == 1 {
		return nil
	}
	delivery, lookupErr := r.GetByUploadJobID(ctx, uploadJobID)
	if lookupErr != nil {
		return lookupErr
	}
	if delivery == nil {
		return nil // non-Velox upload job; no upstream delivery journal to settle
	}
	if delivery.PlatformMediaID != nil && *delivery.PlatformMediaID != mediaID {
		return fmt.Errorf("%w: upload_job_id=%d existing=%q received=%q", ErrExternalDeliveryMediaConflict, uploadJobID, *delivery.PlatformMediaID, mediaID)
	}
	if delivery.Status == models.ExternalDeliveryStatusPublished {
		return nil
	}
	return fmt.Errorf("external delivery MarkPublished: status %q cannot be reconciled to published for upload_job_id=%d", delivery.Status, uploadJobID)
}

// MarkPublishedExportByUploadJobID settles a non-YouTube export delivery
// (currently Google Drive) after its provider has returned the durable
// remote file ID. It deliberately does not write YouTube privacy evidence.
func (r *ExternalDeliveryRepository) MarkPublishedExportByUploadJobID(ctx context.Context, uploadJobID, postID int64, mediaID, mediaURL string) error {
	if uploadJobID <= 0 || postID <= 0 || strings.TrimSpace(mediaID) == "" {
		return errors.New("external delivery MarkPublishedExport: uploadJobID, postID and mediaID are required")
	}
	mediaID = strings.TrimSpace(mediaID)
	res, err := r.db.ExecContext(ctx,
		`UPDATE external_deliveries
		 SET status = 'published',
		     post_id = $2,
		     platform_media_id = COALESCE(platform_media_id, $3),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($4, '')),
		     last_error_code = NULL,
		     last_error_message = NULL,
		     completed_at = COALESCE(completed_at, NOW()),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $3)
		   AND status <> 'published'`,
		uploadJobID, postID, mediaID, strings.TrimSpace(mediaURL))
	if err != nil {
		return fmt.Errorf("external delivery MarkPublishedExport: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("external delivery MarkPublishedExport rows affected: %w", err)
	}
	if n == 1 {
		return nil
	}
	delivery, lookupErr := r.GetByUploadJobID(ctx, uploadJobID)
	if lookupErr != nil {
		return lookupErr
	}
	if delivery == nil {
		return nil // non-Velox upload job; no upstream delivery journal to settle
	}
	if delivery.PlatformMediaID != nil && *delivery.PlatformMediaID != mediaID {
		return fmt.Errorf("%w: upload_job_id=%d existing=%q received=%q", ErrExternalDeliveryMediaConflict, uploadJobID, *delivery.PlatformMediaID, mediaID)
	}
	if delivery.Status == models.ExternalDeliveryStatusPublished {
		return nil
	}
	return fmt.Errorf("external delivery MarkPublishedExport: status %q cannot be reconciled to published for upload_job_id=%d", delivery.Status, uploadJobID)
}
