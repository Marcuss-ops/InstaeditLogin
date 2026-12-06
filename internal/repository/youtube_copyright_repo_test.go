package repository

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

type emptyPostgresArrayArgument struct{}

func (emptyPostgresArrayArgument) Match(value driver.Value) bool {
	return value == "{}"
}

func TestMarkCopyrightCheckedPersistsNilRegionsAsEmptyArrays(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	repo := NewYouTubeTargetPublicationRepository(db)
	mock.ExpectExec(`UPDATE youtube_target_publications`).
		WithArgs(int64(7), "clear", "clear", "", "", "", false,
			emptyPostgresArrayArgument{}, emptyPostgresArrayArgument{}).
		WillReturnResult(sqlmock.NewResult(0, 1))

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
