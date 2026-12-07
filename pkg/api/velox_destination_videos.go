package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Marcuss-ops/InstaeditLogin/internal/credentials"
	"github.com/Marcuss-ops/InstaeditLogin/internal/deliveries"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
	"github.com/Marcuss-ops/InstaeditLogin/internal/services"
)

type destinationVideoCopyrightChecker interface {
	CheckCopyright(context.Context, string, string) (*services.YouTubeCopyrightCheck, error)
}

type destinationPrivateVideoLister interface {
	ListPrivateVideos(context.Context, string, string, string) (*services.YouTubeVideoPage, error)
}

type destinationVideosResponse struct {
	WorkspaceID       int64                           `json:"workspace_id"`
	DestinationID     string                          `json:"external_destination_id"`
	PlatformAccountID int64                           `json:"platform_account_id"`
	ChannelID         string                          `json:"channel_id"`
	Items             []destinationVideoWithCopyright `json:"items"`
	NextPageToken     string                          `json:"next_page_token,omitempty"`
}

type destinationVideoWithCopyright struct {
	ID                 string                          `json:"id"`
	VideoURL           string                          `json:"video_url"`
	Title              string                          `json:"title"`
	Description        string                          `json:"description,omitempty"`
	ChannelID          string                          `json:"channel_id"`
	ThumbnailURL       string                          `json:"thumbnail_url,omitempty"`
	CategoryID         string                          `json:"category_id,omitempty"`
	PrivacyStatus      string                          `json:"privacy_status"`
	UploadStatus       string                          `json:"upload_status"`
	PublishedAt        *time.Time                      `json:"published_at,omitempty"`
	Copyright          *services.YouTubeCopyrightCheck `json:"copyright,omitempty"`
	CopyrightSource    string                          `json:"copyright_source,omitempty"`
	CopyrightCheckedAt *time.Time                      `json:"copyright_checked_at,omitempty"`
	CopyrightError     string                          `json:"copyright_error,omitempty"`
}

// handleListDestinationVideos returns private videos for one authorized,
// workspace-bound YouTube destination. OAuth credentials never leave InstaEdit.
func (m *VeloxModule) handleListDestinationVideos(w http.ResponseWriter, req *http.Request) {
	workspaceID, err := strconv.ParseInt(strings.TrimSpace(req.URL.Query().Get("workspace_id")), 10, 64)
	if err != nil || workspaceID <= 0 {
		writeError(w, http.StatusBadRequest, "workspace_id must be a positive integer")
		return
	}
	destinationID := strings.TrimSpace(chi.URLParam(req, "id"))
	if destinationID == "" {
		writeError(w, http.StatusBadRequest, "destination id is required")
		return
	}
	destination, err := m.deps.ExternalDestinationStore.GetByID(req.Context(), destinationID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "destination lookup failed")
		return
	}
	if destination == nil || !destination.Enabled || destination.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "destination not found")
		return
	}
	resolved, err := m.resolver().Resolve(req.Context(), deliveries.ResolveRequest{DestID: destinationID})
	if err != nil {
		writeError(w, http.StatusBadGateway, "destination validation failed")
		return
	}
	if resolved == nil || !resolved.Valid || len(resolved.ResolvedTargets) != 1 || resolved.Platform != models.PlatformYouTube {
		writeError(w, http.StatusForbidden, "destination is not an active YouTube channel")
		return
	}
	entry := resolved.ResolvedTargets[0]
	account, err := m.deps.UserStore.FindPlatformAccountByID(entry.PlatformAccountID)
	if err != nil || account == nil || account.Platform != models.PlatformYouTube || account.PlatformUserID != entry.ChannelID {
		writeError(w, http.StatusForbidden, "destination account is unavailable")
		return
	}
	binding, err := m.deps.WorkspaceStore.FindChannel(req.Context(), workspaceID, account.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "workspace channel lookup failed")
		return
	}
	if binding == nil || !binding.Enabled {
		writeError(w, http.StatusNotFound, "destination not found")
		return
	}
	token, err := m.deps.CredentialVault.Renew(req.Context(), account.ID, models.TokenTypeBearer, m.deps.YouTubeService.RefreshOAuthToken)
	if errors.Is(err, credentials.ErrModernGrantMissing) {
		token, err = m.deps.CredentialVault.Get(req.Context(), account.ID, models.TokenTypeLongLived)
		if errors.Is(err, credentials.ErrModernGrantMissing) {
			token, err = m.deps.CredentialVault.Get(req.Context(), account.ID, models.TokenTypeShortLived)
		}
	}
	if err != nil || token == nil || strings.TrimSpace(token.AccessToken) == "" {
		writeError(w, http.StatusUnauthorized, "destination OAuth account needs reconnection")
		return
	}
	lister, ok := m.deps.YouTubeService.(destinationPrivateVideoLister)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "YouTube private video listing is not configured")
		return
	}
	page, err := lister.ListPrivateVideos(req.Context(), token.AccessToken, account.PlatformUserID, strings.TrimSpace(req.URL.Query().Get("page_token")))
	if err != nil || page == nil {
		writeError(w, http.StatusBadGateway, "YouTube private video listing failed")
		return
	}
	checker, hasCopyright := m.deps.YouTubeService.(destinationVideoCopyrightChecker)
	items := make([]destinationVideoWithCopyright, 0, len(page.Items))
	for _, video := range page.Items {
		if strings.ToLower(strings.TrimSpace(video.Privacy)) != "private" {
			continue
		}
		item := destinationVideoWithCopyright{
			ID:            video.ID,
			VideoURL:      "https://www.youtube.com/watch?v=" + video.ID,
			Title:         video.Title,
			Description:   video.Description,
			ChannelID:     video.ChannelID,
			ThumbnailURL:  video.ThumbnailURL,
			CategoryID:    video.CategoryID,
			PrivacyStatus: video.Privacy,
			UploadStatus:  video.UploadStatus,
			PublishedAt:   video.PublishedAt,
		}
		if hasCopyright {
			check, checkErr := checker.CheckCopyright(req.Context(), token.AccessToken, video.ID)
			if checkErr != nil {
				item.CopyrightError = "copyright_status_unavailable"
			} else {
				item.Copyright = check
				item.CopyrightSource = "youtube_live"
				checkedAt := time.Now().UTC()
				item.CopyrightCheckedAt = &checkedAt
			}
		} else {
			item.CopyrightError = "copyright_check_not_configured"
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, destinationVideosResponse{
		WorkspaceID:       workspaceID,
		DestinationID:     destinationID,
		PlatformAccountID: account.ID,
		ChannelID:         account.PlatformUserID,
		Items:             items,
		NextPageToken:     page.NextPageToken,
	})
}
