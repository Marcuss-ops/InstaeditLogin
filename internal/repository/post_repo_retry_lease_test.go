package repository

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestReclaimExpiredLeasesUsesSavedVideoGuard(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	repo := NewPostRepository(db)

	// YouTube targets may be reclaimed only after their remote video ID is
	// durable. Rows without that evidence stay parked for reconciliation.
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(qSelectExpiredLeaseTargets)).
		WithArgs("worker-new").
		WillReturnRows(sqlmock.NewRows([]string{"id", "post_id"}))
	mock.ExpectCommit()

	count, err := repo.ReclaimExpiredLeases("worker-new")
	if err != nil {
		t.Fatalf("ReclaimExpiredLeases: %v", err)
	}
	if count != 0 {
		t.Fatalf("reclaimed = %d, want no rows without verified YouTube ID", count)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(qSelectExpiredLeaseTargets, "youtube_target_publications") ||
		!strings.Contains(qReclaimExpiredLeaseByID, "youtube_target_publications") {
		t.Fatal("both expired-lease selection and update must guard YouTube retries with a saved video ID")
	}
}
