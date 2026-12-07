package repository

import (
	"context"
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

type emptyPostgresArrayArgument struct{}

func (emptyPostgresArrayArgument) Match(value driver.Value) bool {
	return value == "{}"
}

func TestListPendingCopyrightChecksIncludesUnknownEvidence(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta("copyright_status IN ('pending', 'processing', 'error', 'unknown')")).
		WithArgs(sqlmock.AnyArg(), 10).
		WillReturnRows(sqlmock.NewRows([]string{"id", "platform_account_id", "youtube_video_id"}).AddRow(7, 42, "video-1"))

	rows, err := NewYouTubeTargetPublicationRepository(db).ListPendingCopyrightChecks(context.Background(), 10, time.Now())
	if err != nil {
		t.Fatalf("ListPendingCopyrightChecks: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != 7 || rows[0].PlatformAccountID != 42 || rows[0].VideoID != "video-1" {
		t.Fatalf("candidates = %+v, want the unknown-evidence video", rows)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestMarkCopyrightCheckedPersistsNilRegionsAsEmptyArrays(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	repo := NewYouTubeTargetPublicationRepository(db)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE youtube_target_publications`).
		WithArgs(int64(7), "clear", "clear", "", "", "", false,
			emptyPostgresArrayArgument{}, emptyPostgresArrayArgument{}).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err = repo.MarkCopyrightChecked(context.Background(), 7, models.YouTubeCopyrightResult{
		Status: models.YouTubeCopyrightClear, Message: "clear",
	})
	if err != nil {
		t.Fatalf("MarkCopyrightChecked: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestMarkCopyrightCheckedReconcilesVerifiedExternalDelivery(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	repo := NewYouTubeTargetPublicationRepository(db)
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE youtube_target_publications`).
		WithArgs(int64(7), "clear", "clear", "", "", "succeeded", false,
			emptyPostgresArrayArgument{}, emptyPostgresArrayArgument{}).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE external_deliveries ed`).
		WithArgs(int64(7), "private", "clear", "succeeded").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err = repo.MarkCopyrightChecked(context.Background(), 7, models.YouTubeCopyrightResult{
		Status: models.YouTubeCopyrightClear, Message: "clear", PrivacyStatus: "private",
		ProcessingStatus: "succeeded",
	})
	if err != nil {
		t.Fatalf("MarkCopyrightChecked: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}
