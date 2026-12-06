package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const maxVeloxDeliveryBatchItems = 100

type veloxDeliveryBatchRequest struct {
	Deliveries []VeloxDeliverArtifactRequest `json:"deliveries"`
}

type veloxDeliveryBatchItem struct {
	ExternalDeliveryID string `json:"external_delivery_id"`
	SocialDeliveryID   string `json:"social_delivery_id,omitempty"`
	Status             string `json:"status"`
	Error              string `json:"error,omitempty"`
}

type veloxDeliveryBatchResponse struct {
	AcceptedCount int                      `json:"accepted_count"`
	FailedCount   int                      `json:"failed_count"`
	Deliveries    []veloxDeliveryBatchItem `json:"deliveries"`
}

// handleCreateInternalDeliveryBatch creates several durable InstaEdit
// delivery records within one authenticated API request. It reuses the same
// validation and idempotent persistence path as the single-delivery endpoint.
func (m *VeloxModule) handleCreateInternalDeliveryBatch(w http.ResponseWriter, req *http.Request) {
	if m.deps.ExternalDeliveryStore == nil || m.deps.ExternalDestinationStore == nil {
		writeError(w, http.StatusServiceUnavailable, "internal velox delivery stores not configured")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxDeliveryBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "delivery batch request too large")
			return
		}
		writeError(w, http.StatusBadRequest, "delivery batch body read failed")
		return
	}
	var batch veloxDeliveryBatchRequest
	if err := json.Unmarshal(body, &batch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid delivery batch JSON")
		return
	}
	if len(batch.Deliveries) == 0 || len(batch.Deliveries) > maxVeloxDeliveryBatchItems {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "deliveries must contain 1..100 entries"})
		return
	}

	ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancel()
	response := veloxDeliveryBatchResponse{Deliveries: make([]veloxDeliveryBatchItem, 0, len(batch.Deliveries))}
	for i := range batch.Deliveries {
		item := &batch.Deliveries[i]
		encoded, marshalErr := json.Marshal(item)
		result := veloxDeliveryBatchItem{ExternalDeliveryID: item.ExternalDeliveryID}
		if marshalErr != nil {
			result.Status = "rejected"
			result.Error = "invalid delivery item"
			response.FailedCount++
			response.Deliveries = append(response.Deliveries, result)
			continue
		}
		status, accepted := m.acceptInternalDelivery(ctx, encoded, item)
		if status == http.StatusAccepted {
			var acceptedBody VeloxDeliverArtifactResponse
			acceptedJSON, _ := json.Marshal(accepted)
			if json.Unmarshal(acceptedJSON, &acceptedBody) == nil {
				result.SocialDeliveryID = acceptedBody.SocialDeliveryID
			}
			result.Status = "accepted"
			response.AcceptedCount++
		} else {
			result.Status = "rejected"
			result.Error = deliveryBatchErrorMessage(accepted)
			response.FailedCount++
		}
		response.Deliveries = append(response.Deliveries, result)
	}
	status := http.StatusAccepted
	if response.FailedCount > 0 {
		status = http.StatusMultiStatus
		slog.Warn("velox delivery batch partially accepted", "accepted", response.AcceptedCount, "failed", response.FailedCount)
	}
	writeJSON(w, status, response)
}

func deliveryBatchErrorMessage(body any) string {
	encoded, err := json.Marshal(body)
	if err != nil {
		return "delivery rejected"
	}
	var value map[string]any
	if json.Unmarshal(encoded, &value) != nil {
		return "delivery rejected"
	}
	if message, ok := value["error"].(string); ok && message != "" {
		return message
	}
	return "delivery rejected"
}
