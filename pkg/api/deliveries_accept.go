package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Marcuss-ops/InstaeditLogin/internal/deliveries"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/repository"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

func (m *VeloxModule) acceptInternalDelivery(ctx context.Context, body []byte, req *VeloxDeliverArtifactRequest) (int, any) {
	if req.ContractVersion != ContractVersionDelivery {
		return http.StatusUnprocessableEntity, map[string]string{"error": "unsupported contract_version"}
	}
	if req.IdempotencyKey == "" {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: idempotency_key is required"}
	}
	if len(req.IdempotencyKey) > 256 {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: idempotency_key exceeds 256 characters"}
	}
	if !sha256HexRegex.MatchString(req.Artifact.SHA256) {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: artifact.sha256 must be 64 lowercase hex characters"}
	}
	if req.Artifact.SizeBytes <= 0 {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: artifact.size_bytes must be > 0"}
	}
	if !mimeAllowlist[req.Artifact.MimeType] {
		return http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("validation: artifact.mime_type %q not supported (allowed: video/mp4, video/quicktime, video/webm, video/x-matroska)", req.Artifact.MimeType)}
	}
	if !services.IsNonEmptyJSONObject(req.Metadata) {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: metadata must be a non-empty JSON object"}
	}
	dest, err := m.deps.ExternalDestinationStore.GetByID(ctx, req.ExternalDestinationID)
	if err != nil {
		if errors.Is(err, repository.ErrExternalDestinationNotFound) {
			return http.StatusNotFound, map[string]string{"error": veloxDestinationNotFoundBody}
		}
		slog.Error("velox deliver: destination lookup failed", "external_destination_id", req.ExternalDestinationID, "err", err)
		return http.StatusInternalServerError, map[string]string{"error": "destination lookup failed"}
	}
	if dest == nil {
		return http.StatusNotFound, map[string]string{"error": veloxDestinationNotFoundBody}
	}
	// Re-resolve the destination at acceptance time. Discovery and submit
	// checks can be stale by the time the final MP4 is uploaded.
	if m.deps.WorkspaceStore != nil && m.deps.UserStore != nil {
		resolved, resolveErr := m.resolver().Resolve(ctx, deliveries.ResolveRequest{DestID: req.ExternalDestinationID})
		if resolveErr != nil || resolved == nil || !resolved.Valid {
			if resolveErr != nil {
				slog.Error("velox deliver: destination validation failed", "external_destination_id", req.ExternalDestinationID, "err", resolveErr)
			}
			return http.StatusUnprocessableEntity, map[string]string{"error": "validation: destination is not publishable"}
		}
	}
	req.Metadata = services.MergeVeloxDestinationMetadata(dest, req.Metadata)
	meta, err := models.ParseVeloxDeliveryMetadata(req.Metadata)
	if err != nil {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: " + err.Error()}
	}
	if err := meta.Validate(); err != nil {
		return http.StatusUnprocessableEntity, map[string]string{"error": "validation: " + err.Error()}
	}
	return m.persistInternalDelivery(ctx, body, req)
}
