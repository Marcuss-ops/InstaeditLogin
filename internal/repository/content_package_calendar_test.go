package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestContentPackageRepository_ListCalendarPackages(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	from := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	to := from.Add(48 * time.Hour)
	scheduledAt := from.Add(12 * time.Hour)
	createdAt := from.Add(-24 * time.Hour)
	query := `SELECT p.id, p.workspace_id, p.created_by, p.source_type,
	       p.drive_account_id, p.drive_file_id, p.source_filename, p.source_fingerprint,
	       p.velox_project_id, p.source_language, p.current_metadata_revision_id,
	       p.current_cover_media_id, p.current_cover_template_version_id,
	       p.state, p.version, p.created_at, p.updated_at,
	       m.id, m.content_package_id, m.revision_number, m.source_language,
	       m.title, m.description, m.tags, m.created_by, m.created_at,
	       s.id, s.content_package_id, s.scheduled_at, s.prepare_at, s.timezone,
	       s.status, s.package_version, s.created_at, s.updated_at,
	       s.attempt_count, s.next_attempt_at
	 FROM content_packages p
	 LEFT JOIN content_metadata_revisions m ON m.id=p.current_metadata_revision_id
	 JOIN content_schedules s ON s.content_package_id=p.id
	 WHERE p.workspace_id=$1 AND s.scheduled_at >= $2 AND s.scheduled_at < $3
	 ORDER BY s.scheduled_at ASC, p.id ASC
	 LIMIT $4`
	columns := []string{"id", "workspace_id", "created_by", "source_type", "drive_account_id", "drive_file_id", "source_filename", "source_fingerprint", "velox_project_id", "source_language", "current_metadata_revision_id", "current_cover_media_id", "current_cover_template_version_id", "state", "version", "created_at", "updated_at", "metadata_id", "metadata_package_id", "revision_number", "metadata_source_language", "title", "description", "tags", "metadata_created_by", "metadata_created_at", "schedule_id", "content_package_id", "scheduled_at", "prepare_at", "timezone", "schedule_status", "package_version", "schedule_created_at", "schedule_updated_at", "attempt_count", "next_attempt_at"}
	mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs(int64(7), from, to, 12).WillReturnRows(
		sqlmock.NewRows(columns).AddRow(
			int64(31), int64(7), int64(9), "google_drive", nil, "drive-file-31", "video.mp4", "sha256:abc", nil, "it", int64(18), nil, nil, "scheduled", int64(3), createdAt, createdAt,
			int64(18), int64(31), int64(4), "it", "Titolo salvato", "Descrizione salvata", []byte(`[]`), int64(9), createdAt,
			int64(41), int64(31), scheduledAt, scheduledAt.Add(-time.Hour), "Europe/Rome", "scheduled", int64(3), createdAt, createdAt, 0, nil,
		),
	)

	items, err := NewContentPackageRepository(db).ListCalendarPackages(context.Background(), 7, from, to, 12)
	if err != nil {
		t.Fatalf("ListCalendarPackages: %v", err)
	}
	if len(items) != 1 || items[0].Package.ID != 31 || items[0].Schedule.ID != 41 || !items[0].Schedule.ScheduledAt.Equal(scheduledAt) || items[0].Metadata == nil || items[0].Metadata.Title != "Titolo salvato" {
		t.Fatalf("unexpected calendar rows: %+v", items)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestContentPackageRepository_ListCalendarTargets(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT id, content_package_id, platform_account_id, language, privacy_status,
	        playlist_id, cover_media_id, cover_template_version_id, enabled, created_at, updated_at
	 FROM content_package_targets
	 WHERE content_package_id=ANY($1::bigint[])
	 ORDER BY content_package_id, id`)).WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"id", "content_package_id", "platform_account_id", "language", "privacy_status", "playlist_id", "cover_media_id", "cover_template_version_id", "enabled", "created_at", "updated_at"}).
			AddRow(int64(1), int64(31), int64(91), "it", "private", nil, "cover-1", nil, true, time.Now(), time.Now()),
	)
	got, err := NewContentPackageRepository(db).ListCalendarTargets(context.Background(), []int64{31})
	if err != nil {
		t.Fatalf("ListCalendarTargets: %v", err)
	}
	if len(got[31]) != 1 || got[31][0].PlatformAccountID != 91 || got[31][0].CoverMediaID == nil || *got[31][0].CoverMediaID != "cover-1" {
		t.Fatalf("unexpected target map: %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestContentPackageRepository_ListCalendarPublicationStatuses(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery("WITH package_jobs AS").WithArgs(sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"content_package_id", "content_schedule_id", "target_account_id", "language", "title", "privacy_status", "upload_job_id", "upload_job_status", "post_id", "post_target_id", "target_status", "youtube_video_id", "thumbnail_status", "delivery_state", "upload_status", "processing_status", "youtube_error", "youtube_error_code", "youtube_attempt_count", "effective_privacy", "privacy_checked_at", "retry_at", "resume_state", "published_at"}).
			AddRow(int64(31), int64(41), int64(91), "it", "Titolo", "private", int64(51), "completed", int64(61), int64(71), "published", "yt-91", "thumbnail_ready", "verified", "youtube_uploaded", "processed", nil, nil, int64(2), "private", time.Now(), nil, nil, time.Now()),
	)
	got, err := NewContentPackageRepository(db).ListCalendarPublicationStatuses(context.Background(), []int64{31})
	if err != nil {
		t.Fatalf("ListCalendarPublicationStatuses: %v", err)
	}
	status := got[31][0]
	if status.YouTubeDeliveryState != "verified" || status.YouTubeUploadStatus != "youtube_uploaded" || status.YouTubeProcessingStatus != "processed" || status.YouTubeAttemptCount != 2 || status.RequestedPrivacy != "private" || status.EffectivePrivacy != "private" || status.PrivacyCheckedAt == nil || status.YouTubeVideoURL != "https://www.youtube.com/watch?v=yt-91" {
		t.Fatalf("YouTube state projection missing: %+v", status)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
