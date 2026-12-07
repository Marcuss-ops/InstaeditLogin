package repository

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestExternalDeliveryRetryRequiresSavedPlatformMedia(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT platform_media_id, status, upload_job_id FROM external_deliveries WHERE id=$1 FOR UPDATE`)).
		WithArgs("delivery-no-media").
		WillReturnRows(sqlmock.NewRows([]string{"platform_media_id", "status", "upload_job_id"}).AddRow(sql.NullString{}, "retry_wait", sql.NullInt64{}))
	mock.ExpectRollback()
	if _, err := repo.RetryForPublish(context.Background(), "delivery-no-media"); !errors.Is(err, ErrExternalDeliveryRetryUnavailable) {
		t.Fatalf("RetryForPublish error = %v; want safe-retry refusal", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryOperatorRetryDeadLetterUsesSavedYouTubeTarget(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT platform_media_id, status, upload_job_id FROM external_deliveries WHERE id=$1 FOR UPDATE`)).
		WithArgs("delivery-dead-letter").
		WillReturnRows(sqlmock.NewRows([]string{"platform_media_id", "status", "upload_job_id"}).AddRow("video-91", "dead_letter", int64(91)))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT p.id, p.post_id, p.status
		FROM post_targets p
		JOIN youtube_target_publications y ON y.post_target_id=p.id
		WHERE y.upload_job_id=$1
		FOR UPDATE OF p`)).
		WithArgs(int64(91)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "post_id", "status"}).AddRow(int64(201), int64(101), "dlq"))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT youtube_video_id, state::text
			FROM youtube_target_publications WHERE upload_job_id=$1`)).
		WithArgs(int64(91)).
		WillReturnRows(sqlmock.NewRows([]string{"youtube_video_id", "state"}).AddRow("video-91", "youtube_uploaded"))
	mock.ExpectQuery(regexp.QuoteMeta(qLockTargetForAggregate)).
		WithArgs(int64(201)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(201)))
	mock.ExpectQuery(regexp.QuoteMeta(qLockPostForAggregate)).
		WithArgs(int64(101)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(101)))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE post_targets SET status='queued', next_attempt_at=NOW(), next_retry_at=NOW(),
		error_message='', last_error_code=NULL, completed_at=NULL, lease_owner_id=NULL, leased_until=NULL, heartbeat_at=NULL,
		attempt_count=CASE WHEN $2=1 THEN 0 ELSE attempt_count END, version=version+1
		WHERE id=$1 AND status IN ('failed','retrying','dlq')`)).
		WithArgs(int64(201), 1).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta(qSelectTargetStatusesByPost)).
		WithArgs(int64(101)).
		WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("queued"))
	mock.ExpectExec(regexp.QuoteMeta(qUpdatePostAggregateStatus)).
		WithArgs("queued", int64(101)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries SET status='retry_wait', post_id=COALESCE(post_id,$2), next_attempt_at=NOW(), updated_at=NOW(), completed_at=NULL,
		last_error_code=NULL, last_error_message=NULL WHERE id=$1`)).
		WithArgs("delivery-dead-letter", int64(101)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	status, err := repo.RetryForPublish(context.Background(), "delivery-dead-letter")
	if err != nil {
		t.Fatalf("RetryForPublish: %v", err)
	}
	if status != "processing" {
		t.Fatalf("RetryForPublish status=%q, want processing", status)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryOperatorRetryDeadLetterRejectsMismatchedYouTubeID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT platform_media_id, status, upload_job_id FROM external_deliveries WHERE id=$1 FOR UPDATE`)).
		WithArgs("delivery-dead-letter").
		WillReturnRows(sqlmock.NewRows([]string{"platform_media_id", "status", "upload_job_id"}).AddRow("video-91", "dead_letter", int64(91)))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT p.id, p.post_id, p.status
		FROM post_targets p
		JOIN youtube_target_publications y ON y.post_target_id=p.id
		WHERE y.upload_job_id=$1
		FOR UPDATE OF p`)).
		WithArgs(int64(91)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "post_id", "status"}).AddRow(int64(201), int64(101), "dlq"))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT youtube_video_id, state::text
			FROM youtube_target_publications WHERE upload_job_id=$1`)).
		WithArgs(int64(91)).
		WillReturnRows(sqlmock.NewRows([]string{"youtube_video_id", "state"}).AddRow("video-92", "youtube_uploaded"))
	mock.ExpectRollback()

	if _, err := repo.RetryForPublish(context.Background(), "delivery-dead-letter"); !errors.Is(err, ErrExternalDeliveryRetryUnavailable) {
		t.Fatalf("RetryForPublish error=%v, want safe-retry refusal", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryStampPlatformMediaByUploadJobID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries
		 SET platform_media_id = COALESCE(platform_media_id, $2),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($3, '')),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $2)`)).
		WithArgs(int64(91), "video-91", "https://www.youtube.com/watch?v=video-91").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.StampPlatformMediaByUploadJobID(context.Background(), 91, "video-91", "https://www.youtube.com/watch?v=video-91"); err != nil {
		t.Fatalf("StampPlatformMediaByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkPublishingResumesSavedMedia(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries
		 SET status = 'publishing',
		     platform_media_id = COALESCE(platform_media_id, $2),
		     platform_url = COALESCE(NULLIF(platform_url, ''), NULLIF($3, '')),
		     last_error_code = NULL,
		     last_error_message = NULL,
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND (platform_media_id IS NULL OR platform_media_id = $2)
		   AND (status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing')
		        OR (status = 'retry_wait' AND platform_media_id IS NOT NULL))`)).
		WithArgs(int64(91), "video-91", "https://www.youtube.com/watch?v=video-91").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.MarkPublishingByUploadJobID(context.Background(), 91, "video-91", "https://www.youtube.com/watch?v=video-91"); err != nil {
		t.Fatalf("MarkPublishingByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkRetryWaitDoesNotClearUploadLink(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries
		 SET status = 'retry_wait',
		     last_error_code = NULLIF($2, ''),
		     last_error_message = NULLIF($3, ''),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing', 'retry_wait')`)).
		WithArgs(int64(91), "YOUTUBE_PRIVACY_UPDATE_FAILED", "retry safely").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.MarkRetryWaitByUploadJobID(context.Background(), 91, "YOUTUBE_PRIVACY_UPDATE_FAILED", "retry safely"); err != nil {
		t.Fatalf("MarkRetryWaitByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkDeadLetterPreservesUploadLink(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries
		 SET status = 'dead_letter',
		     last_error_code = NULLIF($2, ''),
		     last_error_message = NULLIF($3, ''),
		     completed_at = COALESCE(completed_at, NOW()),
		     updated_at = NOW()
		 WHERE upload_job_id = $1
		   AND status IN ('downloading', 'artifact_verified', 'ingest_completed', 'queued', 'publishing', 'retry_wait', 'dead_letter')`)).
		WithArgs(int64(91), "PUBLISH_RETRIES_EXHAUSTED", "translation provider unavailable").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.MarkDeadLetterByUploadJobID(context.Background(), 91, "PUBLISH_RETRIES_EXHAUSTED", "translation provider unavailable"); err != nil {
		t.Fatalf("MarkDeadLetterByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryClearPlatformMediaUsesExpectedID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	mock.ExpectExec(regexp.QuoteMeta(`UPDATE external_deliveries
		 SET status = 'retry_wait', platform_media_id = NULL, platform_url = NULL,
		     last_error_code = 'PLATFORM_MEDIA_MISSING',
		     last_error_message = 'Previously uploaded YouTube video was not found; safe re-upload required',
		     updated_at = NOW()
		 WHERE upload_job_id = $1 AND platform_media_id = $2 AND status <> 'published'`)).
		WithArgs(int64(91), "video-91").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.ClearPlatformMediaByUploadJobID(context.Background(), 91, "video-91"); err != nil {
		t.Fatalf("ClearPlatformMediaByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkPublishedByUploadJobIDIsIdempotent(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	update := regexp.QuoteMeta(`UPDATE external_deliveries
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
		   AND status <> 'published'`)
	mock.ExpectExec(update).WithArgs(int64(91), int64(191), "video-91", "https://www.youtube.com/watch?v=video-91", "private").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.MarkPublishedByUploadJobID(context.Background(), 91, 191, "video-91", "https://www.youtube.com/watch?v=video-91", "private"); err != nil {
		t.Fatalf("MarkPublishedByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkPublishedByUploadJobIDRejectsConflictingMediaID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	update := regexp.QuoteMeta(`UPDATE external_deliveries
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
		   AND status <> 'published'`)
	mock.ExpectExec(update).WithArgs(int64(91), int64(191), "video-92", "https://www.youtube.com/watch?v=video-92", "private").WillReturnResult(sqlmock.NewResult(0, 0))
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, source_system, external_delivery_id, idempotency_key, external_destination_id,
		        source_artifact_id, expected_sha256, expected_size_bytes, expected_mime_type,
		        download_url, metadata, publish_at, callback_url,
		        status, request_sha256,
		        upload_job_id, post_id,
		        platform_media_id, platform_url, platform_privacy_status, platform_privacy_checked_at,
		        last_error_code, last_error_message,
		        created_at, updated_at, completed_at,
		        attempt_count, max_attempts,
		        lease_expires_at, next_attempt_at, leased_by_worker_id
		 FROM external_deliveries WHERE upload_job_id = $1`)).WithArgs(int64(91)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "source_system", "external_delivery_id", "idempotency_key", "external_destination_id", "source_artifact_id", "expected_sha256", "expected_size_bytes", "expected_mime_type", "download_url", "metadata", "publish_at", "callback_url", "status", "request_sha256", "upload_job_id", "post_id", "platform_media_id", "platform_url", "platform_privacy_status", "platform_privacy_checked_at", "last_error_code", "last_error_message", "created_at", "updated_at", "completed_at", "attempt_count", "max_attempts", "lease_expires_at", "next_attempt_at", "leased_by_worker_id"}).AddRow(
			"sdel_1", "velox", "ext_1", "idem_1", "dest_1", "asset_1", "sha", int64(10), "video/mp4", nil, []byte(`{}`), nil, nil, "publishing", "sha", int64(91), int64(191), "video-91", "https://www.youtube.com/watch?v=video-91", nil, nil, nil, nil, now, now, nil, int64(1), int64(5), nil, nil, nil))

	err = repo.MarkPublishedByUploadJobID(context.Background(), 91, 191, "video-92", "https://www.youtube.com/watch?v=video-92", "private")
	if !errors.Is(err, ErrExternalDeliveryMediaConflict) {
		t.Fatalf("MarkPublishedByUploadJobID error = %v, want media conflict", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExternalDeliveryMarkPublishedExportByUploadJobID(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewExternalDeliveryRepository(db)

	update := regexp.QuoteMeta(`UPDATE external_deliveries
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
		   AND status <> 'published'`)
	mock.ExpectExec(update).WithArgs(int64(91), int64(191), "drive-file-91", "https://drive.google.com/file/d/drive-file-91/view").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.MarkPublishedExportByUploadJobID(context.Background(), 91, 191, "drive-file-91", "https://drive.google.com/file/d/drive-file-91/view"); err != nil {
		t.Fatalf("MarkPublishedExportByUploadJobID: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
