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
