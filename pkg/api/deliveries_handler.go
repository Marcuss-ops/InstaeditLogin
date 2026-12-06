// Package api — handler for POST /internal/v1/deliveries.
//
// The endpoint accepts one wire contract only: the flat
// VeloxDeliverArtifactRequest with contract_version=velox.delivery.v1.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// handleCreateInternalDelivery implements POST /internal/v1/deliveries
// for the Velox integration contract. The request is decoded and
// validated once, then persisted through the single canonical path.
func (m *VeloxModule) handleCreateInternalDelivery(w http.ResponseWriter, req *http.Request) {
	if m.deps.ExternalDeliveryStore == nil {
		writeError(w, http.StatusNotImplemented, "internal velox delivery store not configured")
		return
	}
	if m.deps.ExternalDestinationStore == nil {
		writeError(w, http.StatusInternalServerError, "external destination store not configured")
		return
	}

	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()

	// Step 1 — body cap via http.MaxBytesReader (8 MB envelope).
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxDeliveryBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			slog.Warn("velox deliver: body too large", "limit_bytes", maxDeliveryBodyBytes)
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("request body exceeds %d MB", maxDeliveryBodyBytes/(1024*1024)))
			return
		}
		slog.Error("velox deliver: body read failed", "err", err)
		writeError(w, http.StatusInternalServerError, "body read failed")
		return
	}
	if len(body) == 0 {
		writeError(w, http.StatusBadRequest, "empty request body")
		return
	}

	// Step 2 — decode and require the sole supported wire version.
	var veloxReq VeloxDeliverArtifactRequest
	if err := json.Unmarshal(body, &veloxReq); err != nil {
		slog.Warn("velox deliver: json unmarshal failed", "err", err)
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	status, response := m.acceptInternalDelivery(ctx, body, &veloxReq)
	writeJSON(w, status, response)
}
