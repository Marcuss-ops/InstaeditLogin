package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/Marcuss-ops/InstaeditLogin/internal/repository"
)

func (m *VeloxModule) handleRetryInternalDelivery(w http.ResponseWriter, req *http.Request) {
	id := strings.TrimSpace(chi.URLParam(req, "id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "delivery id required")
		return
	}
	status, err := m.deps.ExternalDeliveryStore.RetryForPublish(req.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrExternalDeliveryRetryUnavailable) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "delivery_not_retryable", "message": err.Error()})
			return
		}
		if errors.Is(err, repository.ErrExternalDeliveryNotFound) {
			writeError(w, http.StatusNotFound, "delivery not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "delivery retry failed")
		return
	}
	if status == "published" {
		writeJSON(w, http.StatusOK, map[string]any{"delivery_id": id, "publish_status": status, "status": "already_published"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"delivery_id": id, "publish_status": status, "status": "scheduled"})
}
