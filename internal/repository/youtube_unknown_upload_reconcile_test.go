package repository_test

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Marcuss-ops/InstaeditLogin/internal/repository"
)

func TestReconcileUnknownUpload_BindsVerifiedVideo(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := repository.NewYouTubeTargetPublicationRepository(db)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM pg_advisory_xact_lock").WithArgs("video-123").WillReturnRows(sqlmock.NewRows([]string{"lock"}).AddRow(1))
	mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM youtube_target_publications`).WithArgs("video-123", int64(9)).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("UPDATE youtube_target_publications").WithArgs(int64(9), "video-123").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := repo.ReconcileUnknownUpload(context.Background(), 9, " video-123 "); err != nil {
		t.Fatalf("ReconcileUnknownUpload: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileUnknownUpload_RejectsVideoAlreadyBound(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := repository.NewYouTubeTargetPublicationRepository(db)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM pg_advisory_xact_lock").WithArgs("video-123").WillReturnRows(sqlmock.NewRows([]string{"lock"}).AddRow(1))
	mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM youtube_target_publications`).WithArgs("video-123", int64(9)).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectRollback()
	if err := repo.ReconcileUnknownUpload(context.Background(), 9, "video-123"); !errors.Is(err, repository.ErrYouTubeVideoAlreadyBound) {
		t.Fatalf("ReconcileUnknownUpload error = %v, want ErrYouTubeVideoAlreadyBound", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
