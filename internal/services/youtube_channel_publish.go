package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

func hasExtendedSnippet(opts models.YouTubePublishOptions) bool {
	return len(opts.Tags) > 0 || opts.DefaultLanguage != "" || opts.DefaultAudioLanguage != ""
}

// updateVideoWithExtendedSnippet issues a single
// videos.update(part=snippet,status) call carrying:
//   - status.privacyStatus + (optional) status.publishAt
//   - snippet.title + snippet.description (when supplied)
//   - snippet.tags[] (when supplied)
//   - snippet.defaultLanguage + snippet.defaultAudioLanguage
//     (when supplied)
//
// YouTube charges 1600 quota units per videos.update call, so
// folding tags + default languages into the SAME call as the
// privacy change saves one round-trip vs. running a separate
// snippet-only update after the status update. The payload
// shape mirrors the existing UpdateVideoPrivacy path so a
// downstream reader that already parses that payload can accept
// the new keys without a refactor.
//
// Returns the same typed errors as UpdateVideoPrivacy
// (YouTubeAPIError, snippet-validation, etc.) so callers'
// failure-path handling stays unchanged.
func (s *YouTubeOAuthService) updateVideoWithExtendedSnippet(ctx context.Context, accessToken, videoID, privacyStatus string, publishAt *time.Time, opts models.YouTubePublishOptions) error {
	privacyStatus = strings.ToLower(strings.TrimSpace(privacyStatus))
	switch privacyStatus {
	case "public", "unlisted", "private":
		// ok
	default:
		return fmt.Errorf("youtube update video: invalid privacy status %q", privacyStatus)
	}
	if err := ValidateYouTubeSnippet(opts.Title, opts.Description); err != nil {
		return fmt.Errorf("youtube update video: %w", err)
	}

	// status object — always present.
	status := map[string]interface{}{
		"privacyStatus": privacyStatus,
	}
	if publishAt != nil && !publishAt.IsZero() {
		if privacyStatus != "private" {
			return fmt.Errorf("youtube update video: publishAt requires privacyStatus=private")
		}
		status["publishAt"] = publishAt.UTC().Format(time.RFC3339)
	}

	// snippet object — only added when at least one snippet field
	// is non-empty. Without this gate YouTube would 4xx on an
	// empty snippet.
	snippet := make(map[string]interface{})
	if opts.Title != "" {
		snippet["title"] = opts.Title
	}
	if opts.Description != "" {
		snippet["description"] = opts.Description
	}
	// YouTube requires categoryId whenever the snippet part is sent.
	// Thumbnail editing must not fail with invalidCategoryId when the
	// editor changes title/description/tags on an existing video.
	snippet["categoryId"] = "22" // People & Blogs; valid neutral default.
	if len(opts.Tags) > 0 {
		// Defensive copy so a calling test that re-uses opts
		// after the call still sees consistent state.
		tagsCopy := make([]string, len(opts.Tags))
		copy(tagsCopy, opts.Tags)
		snippet["tags"] = tagsCopy
	}
	if opts.DefaultLanguage != "" {
		snippet["defaultLanguage"] = opts.DefaultLanguage
	}
	if opts.DefaultAudioLanguage != "" {
		snippet["defaultAudioLanguage"] = opts.DefaultAudioLanguage
	}

	payload := map[string]interface{}{
		"id":     videoID,
		"status": status,
	}
	if len(snippet) > 0 {
		payload["snippet"] = snippet
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("youtube update video: marshal metadata: %w", err)
	}

	parts := "status"
	if len(snippet) > 0 {
		parts = "snippet,status"
	}
	reqURL := "https://www.googleapis.com/youtube/v3/videos?part=" + parts
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("youtube update video: create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return &YouTubeAPIError{StatusCode: 0, Category: "network", Message: fmt.Sprintf("youtube update video: request: %v", err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}

	reason := youtubeAPIErrorReason(io.LimitReader(resp.Body, 64*1024))
	reasonNote := ""
	if reason != "" {
		reasonNote = ": reason=" + reason
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return &YouTubeAPIError{StatusCode: http.StatusUnauthorized, Category: "auth", Reason: reason, Message: "youtube update video: unauthorized (status 401)" + reasonNote}
	case resp.StatusCode == http.StatusForbidden:
		return &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Reason: reason, Message: "youtube update video: forbidden (status 403)" + reasonNote}
	case resp.StatusCode == http.StatusNotFound:
		return &YouTubeAPIError{StatusCode: http.StatusNotFound, Category: "not_found", Message: "youtube update video: video not found (status 404)"}
	case resp.StatusCode == http.StatusTooManyRequests:
		return &YouTubeAPIError{StatusCode: http.StatusTooManyRequests, Category: "rate_limit", Message: "youtube update video: rate limited (status 429)"}
	case resp.StatusCode >= 500:
		return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "server_error", Message: fmt.Sprintf("youtube update video: server error (status %d)", resp.StatusCode)}
	default:
		return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "unexpected", Message: fmt.Sprintf("youtube update video: unexpected status %d", resp.StatusCode)}
	}
}

// UpsertLocalizations sets (or replaces) a single per-language
// localization on a YouTube video via videos.update(part=localizations).
// YouTube expects one language per call (the body is shaped as
// {id, localizations: {<lang>: {title, description}}}); the
// orchestrator loops over opts.Translations calling this once per
// language AFTER the snippet+status update succeeds.
//
// Retries transient failures (3x) via doWithRetry; permanent
// errors propagate. lang is validated upstream by
// YouTubePublishOptions.Validate so this method does not re-check
// the BCP-47 shape — a malformed lang is the orchestrator's bug,
// not the API call's.
func (s *YouTubeOAuthService) UpsertLocalizations(ctx context.Context, accessToken, videoID, lang string, tr models.YouTubeTranslation) error {
	if err := ValidateYouTubeSnippet(tr.Title, tr.Description); err != nil {
		return fmt.Errorf("youtube upsert localizations %s: %w", lang, err)
	}
	payload := map[string]interface{}{
		"id": videoID,
		"localizations": map[string]interface{}{
			lang: map[string]interface{}{
				"title":       tr.Title,
				"description": tr.Description,
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("youtube upsert localizations %s: marshal payload: %w", lang, err)
	}
	reqURL := "https://www.googleapis.com/youtube/v3/videos?part=localizations"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("youtube upsert localizations %s: create request: %w", lang, err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")

	return doWithRetry(ctx, 3, time.Second, func() error {
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return &YouTubeAPIError{StatusCode: 0, Category: "network", Message: fmt.Sprintf("youtube upsert localizations %s: request: %v", lang, err)}
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
			_, _ = io.Copy(io.Discard, resp.Body)
			return nil
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			return &YouTubeAPIError{StatusCode: http.StatusUnauthorized, Category: "auth", Message: fmt.Sprintf("youtube upsert localizations %s: unauthorized (status 401)", lang)}
		case resp.StatusCode == http.StatusForbidden:
			return &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Message: fmt.Sprintf("youtube upsert localizations %s: forbidden (status 403)", lang)}
		case resp.StatusCode == http.StatusNotFound:
			return &YouTubeAPIError{StatusCode: http.StatusNotFound, Category: "not_found", Message: fmt.Sprintf("youtube upsert localizations %s: video not found (status 404)", lang)}
		case resp.StatusCode == http.StatusTooManyRequests:
			return &YouTubeAPIError{StatusCode: http.StatusTooManyRequests, Category: "rate_limit", Message: fmt.Sprintf("youtube upsert localizations %s: rate limited (status 429)", lang)}
		case resp.StatusCode >= 500:
			return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "server_error", Message: fmt.Sprintf("youtube upsert localizations %s: server error (status %d)", lang, resp.StatusCode)}
		default:
			return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "unexpected", Message: fmt.Sprintf("youtube upsert localizations %s: unexpected status %d", lang, resp.StatusCode)}
		}
	})
}

func (s *YouTubeOAuthService) UpdateVideoPrivacy(ctx context.Context, accessToken, videoID, privacyStatus string, publishAt *time.Time, title, description string) error {
	if videoID == "" {
		return fmt.Errorf("youtube update video: empty video id")
	}
	privacyStatus = strings.ToLower(strings.TrimSpace(privacyStatus))
	switch privacyStatus {
	case "public", "unlisted", "private":
		// ok
	default:
		return fmt.Errorf("youtube update video: invalid privacy status %q", privacyStatus)
	}

	if err := ValidateYouTubeSnippet(title, description); err != nil {
		return fmt.Errorf("youtube update video: %w", err)
	}

	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)

	// Blocco #1 followup — Finding #2 (videos.update rejection):
	// apply CoercePrivacyForUpdate BEFORE building the status block.
	// The future-publishAt branch forces privacyStatus="private" so
	// the YouTube v3 videos.update endpoint accepts the request
	// ("publishAt requires privacyStatus=private" is its invariant).
	// The past-or-nil branch passes each value through unchanged so
	// tests pinning the legacy "privacy=public + no publishAt" shape
	// (TestUpdateVideoPrivacy_SendsSnippetAndStatus etc.) keep
	// passing.
	privacyStatus, publishAt = CoercePrivacyForUpdate(privacyStatus, publishAt, s.now())

	status := map[string]string{
		"privacyStatus": privacyStatus,
	}
	if publishAt != nil {
		status["publishAt"] = publishAt.UTC().Format(time.RFC3339)
	}

	snippet := make(map[string]string)
	if title != "" {
		snippet["title"] = title
	}
	if description != "" {
		snippet["description"] = description
	}
	// The YouTube API requires a valid categoryId whenever the snippet
	// part is sent. Keep privacy-only updates snippet-free.
	if len(snippet) > 0 {
		snippet["categoryId"] = "22" // People & Blogs; valid neutral default.
	}

	payload := map[string]interface{}{
		"id":     videoID,
		"status": status,
	}
	if len(snippet) > 0 {
		payload["snippet"] = snippet
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("youtube update video: marshal metadata: %w", err)
	}

	parts := "status"
	if len(snippet) > 0 {
		parts = "snippet,status"
	}
	reqURL := "https://www.googleapis.com/youtube/v3/videos?part=" + parts
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("youtube update video: create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return &YouTubeAPIError{StatusCode: 0, Category: "network", Message: fmt.Sprintf("youtube update video: request: %v", err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}

	reason := youtubeAPIErrorReason(io.LimitReader(resp.Body, 64*1024))
	reasonNote := ""
	if reason != "" {
		reasonNote = ": reason=" + reason
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return &YouTubeAPIError{StatusCode: http.StatusUnauthorized, Category: "auth", Reason: reason, Message: "youtube update video: unauthorized (status 401)" + reasonNote}
	case resp.StatusCode == http.StatusForbidden:
		return &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Reason: reason, Message: "youtube update video: forbidden (status 403)" + reasonNote}
	case resp.StatusCode == http.StatusNotFound:
		// Blocco #1 followup — Finding #4 (Phase-1 orphan-video
		// recovery): wrap the typed sentinel via Go 1.20+ multi-%w
		// so callers can match with errors.Is(err, ErrYouTubeVideoNotFound)
		// (worker-side fallback on 404 + video_id-match) while
		// preserving the *YouTubeAPIError diagnostic shape via
		// errors.As(err, &apiErr). The wrap carries the offending
		// video_id so the orphan-recovery branch's substring
		// classifier (defense for any non-sentinel-aware code path)
		// can confirm the 404 references OUR yt_pub row's video_id
		// rather than a stale value from a previous target.
		apiErr := &YouTubeAPIError{StatusCode: http.StatusNotFound, Category: "not_found", Reason: reason, Message: "youtube update video: video not found (status 404)" + reasonNote}
		return fmt.Errorf("%w: video_id=%s: %w", ErrYouTubeVideoNotFound, videoID, apiErr)
	case resp.StatusCode == http.StatusTooManyRequests:
		return &YouTubeAPIError{StatusCode: http.StatusTooManyRequests, Category: "rate_limit", Reason: reason, Message: "youtube update video: rate limited (status 429)" + reasonNote}
	case resp.StatusCode >= 500:
		return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "server_error", Reason: reason, Message: fmt.Sprintf("youtube update video: server error (status %d)%s", resp.StatusCode, reasonNote)}
	default:
		return &YouTubeAPIError{StatusCode: resp.StatusCode, Category: "unexpected", Reason: reason, Message: fmt.Sprintf("youtube update video: unexpected status %d%s", resp.StatusCode, reasonNote)}
	}
}

var youtubeReasonSafePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)

// youtubeAPIErrorReason extracts only Google's stable machine reason from the
// error envelope. It intentionally discards provider messages and request
// details so diagnostics cannot expose tokens or user supplied metadata.
func youtubeAPIErrorReason(body io.Reader) string {
	var payload struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if err := json.NewDecoder(body).Decode(&payload); err != nil || len(payload.Error.Errors) == 0 {
		return ""
	}
	reason := strings.TrimSpace(payload.Error.Errors[0].Reason)
	if !youtubeReasonSafePattern.MatchString(reason) {
		return ""
	}
	return reason
}

// UpdateVideoMetadata applies a PARTIAL snippet patch (title /
// description / categoryId) to an existing video via videos.update.
//
// videos.update REPLACES the snippet part: editable properties that
// are omitted from the request body are deleted (the documented
// videos.update pitfall). To avoid wiping tags / default languages on
// a title-only save, this method first reads the CURRENT canonical
// snippet (videos.list part=snippet), merges the patch over it, and
// only then issues the PUT with the full snippet.
//
// expectedChannelID, when non-empty, gates the update to videos owned
// by that channel: a read whose channelId differs is rejected BEFORE
// the quota-expensive PUT.
//
// Returns the merged snippet projection (YouTubeMetadataResult) on
// success, and the same typed errors as UpdateVideoPrivacy
// (YouTubeAPIError; ErrYouTubeVideoNotFound wrapped on 404) so
// handlers can classify failures.
func (s *YouTubeOAuthService) UpdateVideoMetadata(ctx context.Context, accessToken, videoID, expectedChannelID string, patch models.YouTubeMetadataPatch) (*models.YouTubeMetadataResult, error) {
	if videoID == "" {
		return nil, fmt.Errorf("youtube update video metadata: empty video id")
	}
	// Validate the patch BEFORE any upstream read so an invalid
	// request never burns a YouTube call.
	var patchTitle, patchDescription string
	if patch.Title != nil {
		patchTitle = *patch.Title
		if strings.TrimSpace(patchTitle) == "" {
			return nil, fmt.Errorf("youtube update video metadata: title cannot be empty")
		}
	}
	if patch.Description != nil {
		patchDescription = *patch.Description
	}
	if err := ValidateYouTubeSnippet(patchTitle, patchDescription); err != nil {
		return nil, fmt.Errorf("youtube update video metadata: %w", err)
	}

	// Normalize + validate the optional visibility change up front so
	// an invalid value never burns the (quota-expensive) read. Unlike
	// the snippet fields, privacy is never "cleared" — it is always
	// one of the three legal YouTube values or omitted (nil).
	var patchPrivacy string
	if patch.PrivacyStatus != nil {
		patchPrivacy = strings.ToLower(strings.TrimSpace(*patch.PrivacyStatus))
		switch patchPrivacy {
		case "public", "private", "unlisted":
			// ok
		default:
			return nil, fmt.Errorf("youtube update video metadata: invalid privacy status %q", patchPrivacy)
		}
	}

	// 1. Read the current canonical snippet (incl. tags, categoryId,
	// default languages) so the merge below never drops them.
	params := url.Values{}
	params.Set("part", "snippet,status")
	params.Set("id", videoID)
	reqURL := "https://www.googleapis.com/youtube/v3/videos?" + params.Encode()
	readReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("youtube update video metadata: create read request: %w", err)
	}
	readReq.Header.Set("Authorization", "Bearer "+accessToken)

	readResp, err := s.httpClient.Do(readReq)
	if err != nil {
		return nil, &YouTubeAPIError{StatusCode: 0, Category: "network", Message: fmt.Sprintf("youtube update video metadata: read request: %v", err)}
	}
	if readResp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, readResp.Body)
		readResp.Body.Close()
		switch {
		case readResp.StatusCode == http.StatusNotFound:
			apiErr := &YouTubeAPIError{StatusCode: http.StatusNotFound, Category: "not_found", Message: "youtube update video metadata: video not found (status 404)"}
			return nil, fmt.Errorf("%w: video_id=%s: %w", ErrYouTubeVideoNotFound, videoID, apiErr)
		case readResp.StatusCode == http.StatusUnauthorized:
			return nil, &YouTubeAPIError{StatusCode: http.StatusUnauthorized, Category: "auth", Message: "youtube update video metadata: unauthorized (status 401)"}
		case readResp.StatusCode == http.StatusForbidden:
			return nil, &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Message: "youtube update video metadata: forbidden (status 403)"}
		case readResp.StatusCode == http.StatusTooManyRequests:
			return nil, &YouTubeAPIError{StatusCode: http.StatusTooManyRequests, Category: "rate_limit", Message: "youtube update video metadata: rate limited (status 429)"}
		case readResp.StatusCode >= 500:
			return nil, &YouTubeAPIError{StatusCode: readResp.StatusCode, Category: "server_error", Message: fmt.Sprintf("youtube update video metadata: read server error (status %d)", readResp.StatusCode)}
		default:
			return nil, &YouTubeAPIError{StatusCode: readResp.StatusCode, Category: "unexpected", Message: fmt.Sprintf("youtube update video metadata: unexpected status %d", readResp.StatusCode)}
		}
	}

	var current youtubeVideosResponse
	if err := json.NewDecoder(readResp.Body).Decode(&current); err != nil {
		readResp.Body.Close()
		return nil, fmt.Errorf("youtube update video metadata: decode read response: %w", err)
	}
	readResp.Body.Close()
	if len(current.Items) == 0 {
		return nil, fmt.Errorf("%w: video_id=%s", ErrYouTubeVideoNotFound, videoID)
	}
	video := current.Items[0]
	if expectedChannelID != "" && video.Snippet.ChannelID != "" && video.Snippet.ChannelID != expectedChannelID {
		return nil, &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Message: "youtube update video metadata: video not owned by the expected channel"}
	}

	// 2. Merge the patch over the canonical snippet.
	title := video.Snippet.Title
	if patch.Title != nil {
		title = strings.TrimSpace(*patch.Title)
	}
	description := video.Snippet.Description
	if patch.Description != nil {
		description = *patch.Description
	}
	categoryID := video.Snippet.CategoryID
	if patch.CategoryID != nil {
		categoryID = strings.TrimSpace(*patch.CategoryID)
	}
	if err := ValidateYouTubeSnippet(title, description); err != nil {
		return nil, fmt.Errorf("youtube update video metadata: %w", err)
	}
	if title == "" {
		return nil, fmt.Errorf("youtube update video metadata: title cannot be empty")
	}
	// YouTube rejects an empty categoryId whenever the snippet part is
	// sent; a neutral valid default mirrors UpdateVideoPrivacy.
	if categoryID == "" {
		categoryID = "22" // People & Blogs
	}

	// 3. Send the FULL snippet back: omitted properties in a
	// videos.update body are deleted, so tags / default languages are
	// preserved verbatim here, not re-sent as empty.
	snippet := map[string]interface{}{
		"title":       title,
		"description": description,
		"categoryId":  categoryID,
	}
	tags := video.Snippet.Tags
	if len(tags) == 0 {
		tags = []string{}
	}
	snippet["tags"] = tags
	if video.Snippet.DefaultLanguage != "" {
		snippet["defaultLanguage"] = video.Snippet.DefaultLanguage
	}
	if video.Snippet.DefaultAudioLanguage != "" {
		snippet["defaultAudioLanguage"] = video.Snippet.DefaultAudioLanguage
	}

	// 4. Fold the optional visibility change into the SAME update.
	// Only emit a status part when the desired privacy actually differs
	// from the canonical read-back — an unchanged value keeps this a
	// pure snippet update (status untouched, a pending publishAt
	// survives). When it DOES change, send {privacyStatus} only: the
	// drawer sets the current visibility and does not manage scheduling.
	changedPrivacy := ""
	if patch.PrivacyStatus != nil && patchPrivacy != strings.ToLower(strings.TrimSpace(video.Status.PrivacyStatus)) {
		changedPrivacy = patchPrivacy
	}

	payload := map[string]interface{}{
		"id":      videoID,
		"snippet": snippet,
	}
	parts := "snippet"
	if changedPrivacy != "" {
		payload["status"] = map[string]string{"privacyStatus": changedPrivacy}
		parts = "snippet,status"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("youtube update video metadata: marshal payload: %w", err)
	}

	updateReq, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://www.googleapis.com/youtube/v3/videos?part="+parts, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("youtube update video metadata: create update request: %w", err)
	}
	updateReq.Header.Set("Authorization", "Bearer "+accessToken)
	updateReq.Header.Set("Content-Type", "application/json")

	updateResp, err := s.httpClient.Do(updateReq)
	if err != nil {
		return nil, &YouTubeAPIError{StatusCode: 0, Category: "network", Message: fmt.Sprintf("youtube update video metadata: update request: %v", err)}
	}
	defer updateResp.Body.Close()
	if updateResp.StatusCode == http.StatusOK || updateResp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, updateResp.Body)
		return &models.YouTubeMetadataResult{
			VideoID:       videoID,
			Title:         title,
			Description:   description,
			CategoryID:    categoryID,
			PrivacyStatus: changedPrivacy,
		}, nil
	}

	_, _ = io.Copy(io.Discard, updateResp.Body)
	switch {
	case updateResp.StatusCode == http.StatusUnauthorized:
		return nil, &YouTubeAPIError{StatusCode: http.StatusUnauthorized, Category: "auth", Message: "youtube update video metadata: unauthorized (status 401)"}
	case updateResp.StatusCode == http.StatusForbidden:
		return nil, &YouTubeAPIError{StatusCode: http.StatusForbidden, Category: "auth", Message: "youtube update video metadata: forbidden (status 403)"}
	case updateResp.StatusCode == http.StatusNotFound:
		apiErr := &YouTubeAPIError{StatusCode: http.StatusNotFound, Category: "not_found", Message: "youtube update video metadata: video not found (status 404)"}
		return nil, fmt.Errorf("%w: video_id=%s: %w", ErrYouTubeVideoNotFound, videoID, apiErr)
	case updateResp.StatusCode == http.StatusTooManyRequests:
		return nil, &YouTubeAPIError{StatusCode: http.StatusTooManyRequests, Category: "rate_limit", Message: "youtube update video metadata: rate limited (status 429)"}
	case updateResp.StatusCode >= 500:
		return nil, &YouTubeAPIError{StatusCode: updateResp.StatusCode, Category: "server_error", Message: fmt.Sprintf("youtube update video metadata: server error (status %d)", updateResp.StatusCode)}
	default:
		return nil, &YouTubeAPIError{StatusCode: updateResp.StatusCode, Category: "unexpected", Message: fmt.Sprintf("youtube update video metadata: unexpected status %d", updateResp.StatusCode)}
	}
}

// ValidateYouTubeSnippet is defined in validator.go (neutral shared
// position — both YouTube and NVIDIA services call it).
//
// YouTubeAPIError carries the HTTP status code and a machine-readable
// category for a YouTube Data API failure. It is returned by low-level
// YouTube service methods so callers can decide whether the error is
// transient and worth retrying.
