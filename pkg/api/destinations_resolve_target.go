package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/Marcuss-ops/InstaeditLogin/internal/deliveries"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/repository"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
	"github.com/Marcuss-ops/InstaeditLogin/internal/veloxcontract"
)

type VeloxResolveTargetRequest struct {
	WorkspaceID int64                     `json:"workspace_id"`
	Platform    string                    `json:"platform"`
	Target      VeloxResolveTargetPayload `json:"target"`
}

type VeloxResolveTargetPayload struct {
	Type              string `json:"type"`
	PlatformAccountID int64  `json:"platform_account_id,omitempty"`
	ChannelID         string `json:"channel_id,omitempty"`
	ChannelName       string `json:"channel_name,omitempty"`
	GroupID           int64  `json:"group_id,omitempty"`
}

type VeloxResolveTargetResponse struct {
	Valid           bool                       `json:"valid"`
	DestinationID   string                     `json:"destination_id,omitempty"`
	ResolvedTargets []VeloxResolvedTargetEntry `json:"resolved_targets"`
	ResolvedGroups  []VeloxResolvedGroup       `json:"resolved_groups,omitempty"`
	ErrorCode       string                     `json:"error_code,omitempty"`
	Message         string                     `json:"message,omitempty"`
}

// Catalog-only fields are pointers with omitempty so existing channel/group
// validation responses preserve their previous wire shape.
type VeloxResolvedTargetEntry struct {
	PlatformAccountID       int64                              `json:"platform_account_id"`
	Platform                string                             `json:"platform"`
	ChannelID               string                             `json:"channel_id"`
	ChannelName             string                             `json:"channel_name,omitempty"`
	ExternalDestinationID   string                             `json:"external_destination_id,omitempty"`
	Status                  string                             `json:"status"`
	Enabled                 bool                               `json:"enabled"`
	AccountActive           *bool                              `json:"account_active,omitempty"`
	WorkspaceBindingEnabled *bool                              `json:"workspace_binding_enabled,omitempty"`
	CanPost                 *bool                              `json:"can_post,omitempty"`
	BlockReason             string                             `json:"block_reason,omitempty"`
	Capabilities            *deliveries.PublishingCapabilities `json:"capabilities,omitempty"`
	TargetErrorCode         string                             `json:"target_error_code,omitempty"`
}

type VeloxResolvedGroupMember struct {
	WorkspaceID             int64                             `json:"workspace_id"`
	PlatformAccountID       int64                             `json:"platform_account_id"`
	ExternalDestinationID   string                            `json:"external_destination_id"`
	Enabled                 bool                              `json:"enabled"`
	CanPost                 bool                              `json:"can_post"`
	AccountActive           bool                              `json:"account_active"`
	WorkspaceBindingEnabled bool                              `json:"workspace_binding_enabled"`
	Capabilities            deliveries.PublishingCapabilities `json:"capabilities"`
}

type VeloxResolvedGroup struct {
	WorkspaceID            int64                      `json:"workspace_id"`
	GroupID                int64                      `json:"group_id"`
	Name                   string                     `json:"name"`
	ParentGroupID          *int64                     `json:"parent_group_id,omitempty"`
	MemberCount            int                        `json:"member_count"`
	PublishableMemberCount int                        `json:"publishable_member_count"`
	Status                 string                     `json:"status"`
	CanPost                bool                       `json:"can_post"`
	BlockReason            string                     `json:"block_reason,omitempty"`
	Members                []VeloxResolvedGroupMember `json:"members"`
}

func (m *VeloxModule) handleResolveTargetInternalDestination(w http.ResponseWriter, req *http.Request) {
	if m.deps.WorkspaceStore == nil {
		writeError(w, http.StatusInternalServerError, "workspace store not configured")
		return
	}
	if m.deps.UserStore == nil {
		writeError(w, http.StatusInternalServerError, "user store not configured")
		return
	}
	if m.deps.GroupStore == nil {
		writeError(w, http.StatusNotImplemented, "resolve-target requires GroupStore (velox module wiring)")
		return
	}

	var payload VeloxResolveTargetRequest
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		slog.Warn("velox resolve-target: invalid JSON", "err", err, "remote_addr", req.RemoteAddr)
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if err := validateResolveTargetRequest(&payload); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation: "+err.Error())
		return
	}

	if payload.Target.Type == "catalog" {
		entries, err := m.resolver().ListWorkspaceTargets(req.Context(), payload.WorkspaceID, payload.Platform)
		if err != nil {
			slog.Error("velox target catalog: resolver failed", "workspace_id", payload.WorkspaceID, "err", err)
			writeError(w, http.StatusInternalServerError, "target catalog resolution failed")
			return
		}
		if err := m.ensureCatalogDestinations(req, payload.WorkspaceID, entries); err != nil {
			slog.Error("velox target catalog: automatic destination provisioning failed", "workspace_id", payload.WorkspaceID, "err", err)
			writeError(w, http.StatusInternalServerError, "target catalog destination provisioning failed")
			return
		}
		// Re-read the live catalog so newly provisioned opaque destination IDs
		// and current OAuth/binding status are returned in this same response.
		entries, err = m.resolver().ListWorkspaceTargets(req.Context(), payload.WorkspaceID, payload.Platform)
		if err != nil {
			slog.Error("velox target catalog: refreshed resolver failed", "workspace_id", payload.WorkspaceID, "err", err)
			writeError(w, http.StatusInternalServerError, "target catalog refresh failed")
			return
		}
		groups, err := convertCatalogGroups(m.deps.GroupStore, payload.WorkspaceID, payload.Platform, entries)
		if err != nil {
			slog.Error("velox target catalog: group list failed", "workspace_id", payload.WorkspaceID, "err", err)
			writeError(w, http.StatusInternalServerError, "target catalog group resolution failed")
			return
		}
		writeJSON(w, http.StatusOK, VeloxResolveTargetResponse{
			Valid:           true,
			DestinationID:   "instaedit_" + payload.Platform,
			ResolvedTargets: convertCatalogEntries(entries),
			ResolvedGroups:  groups,
		})
		return
	}

	result, err := m.resolver().Resolve(req.Context(), deliveries.ResolveRequest{
		WorkspaceID: payload.WorkspaceID,
		Platform:    payload.Platform,
		Target: deliveries.TargetDescriptor{
			Type:              payload.Target.Type,
			PlatformAccountID: payload.Target.PlatformAccountID,
			ChannelID:         payload.Target.ChannelID,
			ChannelName:       payload.Target.ChannelName,
			GroupID:           payload.Target.GroupID,
		},
	})
	if err != nil {
		slog.Error("velox resolve-target: resolver failed", "workspace_id", payload.WorkspaceID, "err", err)
		writeError(w, http.StatusInternalServerError, "target resolution failed")
		return
	}
	if !result.Valid {
		status := http.StatusUnprocessableEntity
		if result.ErrorCode == deliveries.ErrCodeChannelNameAmbiguous {
			status = http.StatusConflict
		}
		writeJSON(w, status, VeloxResolveTargetResponse{
			Valid:           false,
			ResolvedTargets: convertResolvedEntries(result.ResolvedTargets),
			ErrorCode:       result.ErrorCode,
			Message:         result.Message,
		})
		return
	}
	writeJSON(w, http.StatusOK, VeloxResolveTargetResponse{
		Valid:           true,
		DestinationID:   result.DestinationID,
		ResolvedTargets: convertResolvedEntries(result.ResolvedTargets),
	})
}

// ensureCatalogDestinations makes every active, enabled YouTube channel in a
// workspace immediately publishable through Velox. The catalog endpoint is
// workspace-scoped by the service credential; it only creates a destination
// when no Velox destination row exists, preserving an operator-disabled row.
func (m *VeloxModule) ensureCatalogDestinations(req *http.Request, workspaceID int64, entries []deliveries.CatalogTargetEntry) error {
	if m == nil || m.deps.ExternalDestinationStore == nil || workspaceID <= 0 {
		return errors.New("destination store or workspace is unavailable")
	}
	destinations, err := m.deps.ExternalDestinationStore.ListByWorkspace(req.Context(), workspaceID, false)
	if err != nil {
		return fmt.Errorf("list existing destinations: %w", err)
	}
	configured := make(map[int64]struct{}, len(destinations))
	for _, destination := range destinations {
		if destination.SourceSystem == veloxIntegrationSourceSystem && destination.PlatformAccountID > 0 {
			configured[destination.PlatformAccountID] = struct{}{}
		}
	}
	for _, entry := range entries {
		if entry.Platform != models.PlatformYouTube || entry.Status != models.AccountStatusActive || !entry.Enabled || strings.TrimSpace(entry.ChannelID) == "" {
			continue
		}
		if _, exists := configured[entry.PlatformAccountID]; exists {
			continue
		}
		destinationID, err := services.GenerateVeloxDestinationID()
		if err != nil {
			return fmt.Errorf("mint destination for account %d: %w", entry.PlatformAccountID, err)
		}
		err = m.deps.ExternalDestinationStore.Create(req.Context(), &models.ExternalDestination{
			ID: destinationID, SourceSystem: veloxIntegrationSourceSystem,
			WorkspaceID: workspaceID, PlatformAccountID: entry.PlatformAccountID,
			Enabled: true, DefaultMetadata: json.RawMessage(`{}`),
		})
		if err != nil && !errors.Is(err, repository.ErrExternalDestinationAlreadyExists) {
			return fmt.Errorf("create destination for account %d: %w", entry.PlatformAccountID, err)
		}
		configured[entry.PlatformAccountID] = struct{}{}
	}
	return nil
}

func convertCatalogEntries(in []deliveries.CatalogTargetEntry) []VeloxResolvedTargetEntry {
	if len(in) == 0 {
		return []VeloxResolvedTargetEntry{}
	}
	out := make([]VeloxResolvedTargetEntry, len(in))
	for i, catalogEntry := range in {
		entry := convertResolvedEntry(catalogEntry.ResolvedTargetEntry)
		accountActive := strings.EqualFold(strings.TrimSpace(entry.Status), string(models.AccountStatusActive))
		bindingEnabled := entry.Enabled
		entry.AccountActive = &accountActive
		entry.WorkspaceBindingEnabled = &bindingEnabled
		capabilities := deliveries.CapabilitiesForTarget(catalogEntry.ResolvedTargetEntry)
		canPost := capabilities.UploadVideo && capabilities.Publish
		entry.CanPost = &canPost
		entry.Capabilities = &capabilities
		entry.ExternalDestinationID = catalogEntry.ExternalDestinationID
		entry.BlockReason = resolvedTargetBlockReason(catalogEntry.ResolvedTargetEntry)
		if catalogEntry.ExternalDestinationID == "" && entry.BlockReason == "channel is not available for publishing" {
			entry.BlockReason = "channel has no enabled Velox publishing destination"
		}
		out[i] = entry
	}
	return out
}

func convertCatalogGroups(groupStore GroupStore, workspaceID int64, platform string, entries []deliveries.CatalogTargetEntry) ([]VeloxResolvedGroup, error) {
	if groupStore == nil {
		return []VeloxResolvedGroup{}, nil
	}
	rows, err := groupStore.ListByWorkspaceWithAccounts(workspaceID)
	if err != nil {
		return nil, err
	}
	byAccount := make(map[int64]deliveries.CatalogTargetEntry, len(entries))
	for _, entry := range entries {
		byAccount[entry.PlatformAccountID] = entry
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	out := make([]VeloxResolvedGroup, 0, len(rows))
	for _, row := range rows {
		accountIDs := append([]int64(nil), row.AccountIDs...)
		sort.Slice(accountIDs, func(i, j int) bool { return accountIDs[i] < accountIDs[j] })
		group := VeloxResolvedGroup{
			WorkspaceID:   workspaceID,
			GroupID:       row.ID,
			Name:          row.Name,
			ParentGroupID: row.ParentGroupID,
			MemberCount:   len(accountIDs),
			Status:        "blocked",
			Members:       make([]VeloxResolvedGroupMember, 0, len(accountIDs)),
		}
		for _, accountID := range accountIDs {
			entry, exists := byAccount[accountID]
			if !exists || entry.Platform != platform {
				continue
			}
			active := strings.EqualFold(strings.TrimSpace(entry.Status), string(models.AccountStatusActive))
			canPost := active && entry.Enabled && entry.TargetErrorCode == "" && entry.ExternalDestinationID != ""
			capabilities := deliveries.PublishingCapabilities{}
			if canPost && platform == models.PlatformYouTube {
				capabilities = deliveries.PublishingCapabilities{UploadVideo: true, SetThumbnail: true, Publish: true, Schedule: true}
			}
			group.Members = append(group.Members, VeloxResolvedGroupMember{
				WorkspaceID:             workspaceID,
				PlatformAccountID:       accountID,
				ExternalDestinationID:   entry.ExternalDestinationID,
				Enabled:                 entry.Enabled,
				CanPost:                 canPost,
				AccountActive:           active,
				WorkspaceBindingEnabled: entry.Enabled,
				Capabilities:            capabilities,
			})
			if canPost {
				group.PublishableMemberCount++
			}
		}
		group.CanPost = group.MemberCount > 0 && len(group.Members) == group.MemberCount && group.PublishableMemberCount == group.MemberCount
		if group.CanPost {
			group.Status = "active"
		} else {
			group.BlockReason = "one or more group channels are unavailable for publishing"
		}
		out = append(out, group)
	}
	return out, nil
}

func convertResolvedEntries(in []deliveries.ResolvedTargetEntry) []VeloxResolvedTargetEntry {
	if len(in) == 0 {
		return []VeloxResolvedTargetEntry{}
	}
	out := make([]VeloxResolvedTargetEntry, len(in))
	for i, entry := range in {
		out[i] = convertResolvedEntry(entry)
	}
	return out
}

func convertResolvedEntry(entry deliveries.ResolvedTargetEntry) VeloxResolvedTargetEntry {
	return VeloxResolvedTargetEntry{
		PlatformAccountID: entry.PlatformAccountID,
		Platform:          entry.Platform,
		ChannelID:         entry.ChannelID,
		ChannelName:       entry.ChannelName,
		Status:            entry.Status,
		Enabled:           entry.Enabled,
		TargetErrorCode:   entry.TargetErrorCode,
	}
}

func resolvedTargetBlockReason(entry deliveries.ResolvedTargetEntry) string {
	switch entry.TargetErrorCode {
	case deliveries.ErrCodeBlockedAuth:
		return "channel authentication requires attention"
	case deliveries.ErrCodeTargetNotAvailable:
		if !entry.Enabled {
			return "channel is disabled in this workspace"
		}
		return "channel is not available for publishing"
	default:
		return ""
	}
}

func validateResolveTargetRequest(payload *VeloxResolveTargetRequest) error {
	if payload == nil {
		return errors.New("request body is required")
	}
	if payload.WorkspaceID <= 0 {
		return errors.New("workspace_id must be a positive integer")
	}
	if payload.Platform == "" {
		return errors.New("platform must be a non-empty string (e.g. \"youtube\")")
	}
	if payload.Platform != models.PlatformYouTube {
		return fmt.Errorf("platform %q is not supported by resolve-target (today: %q)", payload.Platform, models.PlatformYouTube)
	}

	target := payload.Target
	switch target.Type {
	case "catalog":
		if target.PlatformAccountID != 0 || target.ChannelID != "" || target.GroupID != 0 {
			return errors.New("target.type=catalog cannot specify channel or group identifiers")
		}
	default:
		// The structural channel/group rules are owned by the shared
		// veloxcontract validator (single source of truth — previously
		// duplicated here and in the canonical envelope with diverging
		// semantics). A channel_name-only target resolves against this
		// workspace's bound accounts; duplicate names are rejected as
		// ambiguous. Sentinel errors are
		// mapped back to this endpoint's legacy wire messages so the
		// response text is byte-identical to the pre-consolidation
		// contract.
		err := veloxcontract.ValidateTargetShape(veloxcontract.PublicationTarget{
			Type:              target.Type,
			PlatformAccountID: target.PlatformAccountID,
			ChannelID:         target.ChannelID,
			ChannelName:       target.ChannelName,
			GroupID:           target.GroupID,
		}, true)
		if err != nil {
			switch {
			case errors.Is(err, veloxcontract.ErrTargetChannelRequiresIdentifier):
				return errors.New("target.type=channel requires platform_account_id, channel_id or channel_name")
			case errors.Is(err, veloxcontract.ErrTargetChannelHasGroupFields):
				return errors.New("target.type=channel cannot specify group_id")
			case errors.Is(err, veloxcontract.ErrTargetGroupRequiresIdentifier):
				return errors.New("target.type=group requires group_id > 0")
			case errors.Is(err, veloxcontract.ErrTargetGroupHasChannelFields):
				return errors.New("target.type=group cannot specify platform_account_id or channel_id")
			default:
				return fmt.Errorf("target.type %q is not supported (today: channel, group or catalog)", target.Type)
			}
		}
	}
	return nil
}
