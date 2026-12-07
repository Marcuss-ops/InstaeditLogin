package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Marcuss-ops/InstaeditLogin/internal/credentials"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

type phase2RetryDeliveryFinalizer struct {
	retryBudgetDeliveryFinalizer
	markPublishingCalls int
	retryCalls          int
	mediaID             string
	retryCode           string
	retryMessage        string
}

func (f *phase2RetryDeliveryFinalizer) MarkPublishingByUploadJobID(_ context.Context, uploadJobID int64, mediaID, _ string) error {
	if uploadJobID != 55 {
		return errors.New("unexpected upload job id")
	}
	f.markPublishingCalls++
	f.mediaID = mediaID
	return nil
}

func (f *phase2RetryDeliveryFinalizer) MarkRetryWaitByUploadJobID(_ context.Context, uploadJobID int64, code, message string) error {
	if uploadJobID != 55 {
		return errors.New("unexpected upload job id")
	}
	f.retryCalls++
	f.retryCode = code
	f.retryMessage = message
	return nil
}

// TestPublishTarget_YouTubePrivacyUpdateFailureResumesSavedVideo pins the
// post-upload failure boundary: a failed Phase-2 videos.update requeues the
// existing YouTube video and never calls videos.insert again.
func TestPublishTarget_YouTubePrivacyUpdateFailureResumesSavedVideo(t *testing.T) {
	const videoID = "PHASE1_PRIVATE_VIDEO"
	jobID := int64(55)
	post := &models.Post{
		ID: 100, UploadJobID: &jobID, Title: "title", Caption: "description",
		MediaURL: "https://cdn.example.com/video.mp4", PrivacyLevel: "public",
		Status: models.PostStatusScheduled,
	}
	store := &retryBudgetPostStore{mockPostStore: &mockPostStore{
		claimFn:    func(int64) (bool, error) { return true, nil },
		findByIDFn: func(int64) (*models.Post, error) { return post, nil },
	}}
	users := &mockUserStore{findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
		return &models.PlatformAccount{ID: 10, Platform: models.PlatformYouTube, PlatformUserID: "UCexpectedYtChan"}, nil
	}}
	provider := &mockProvider{
		baseMockProvider: baseMockProvider{platform: models.PlatformYouTube},
		publishFn: func(context.Context, string, string, models.PublishPayload) (*models.PublishResult, error) {
			t.Fatal("Phase-2 retry must reuse the saved video, not call videos.insert")
			return nil, nil
		},
		validateChannelBindingFn: func(context.Context, string, string) error { return nil },
		getYouTubeVideoFn: func(context.Context, string, string) (*models.YouTubeVideoDetails, error) {
			return &models.YouTubeVideoDetails{ID: videoID, Privacy: "private", Title: "old title", Description: "old description"}, nil
		},
		updateVideoPrivacyFn: func(context.Context, string, string, string, *time.Time, string, string) error {
			return errors.New("HTTP 400 invalidValue")
		},
	}
	vault := &mockCredentialVault{renewFn: func(context.Context, int64, string, credentials.TokenRefresher) (*models.OAuthToken, error) {
		return &models.OAuthToken{AccessToken: "fresh-bearer"}, nil
	}}
	lookup := &mockYouTubeTargetPublicationLookup{findByPostTargetIDFn: func(context.Context, int64) (*models.YouTubeTargetPublication, error) {
		savedID := videoID
		return &models.YouTubeTargetPublication{ID: 700, PostTargetID: 200, YouTubeUploadStatus: "youtube_uploaded", YouTubeVideoID: &savedID}, nil
	}}
	finalizer := &phase2RetryDeliveryFinalizer{}
	worker := newTestWorker(store, users, models.PlatformYouTube, provider, vault)
	worker.SetYouTubeTargetPublicationStore(lookup)
	worker.SetExternalDeliveryPublicationFinalizer(finalizer)

	target := scheduledTarget()
	if err := worker.publishTarget(context.Background(), target); err == nil {
		t.Fatal("publishTarget: want videos.update failure")
	} else {
		t.Logf("publishTarget returned expected retryable error: %v", err)
	}
	if provider.publishCalls != 0 || provider.updateVideoPrivacyCalls != 1 {
		t.Fatalf("provider calls: videos.insert=%d videos.update=%d, want 0/1", provider.publishCalls, provider.updateVideoPrivacyCalls)
	}
	if target.Status != models.PostStatusRetrying || target.AttemptCount != 1 {
		t.Fatalf("target status/count=%q/%d, want retrying/1", target.Status, target.AttemptCount)
	}
	if finalizer.markPublishingCalls != 1 || finalizer.mediaID != videoID {
		t.Fatalf("saved checkpoint calls=%d mediaID=%q, want 1/%q", finalizer.markPublishingCalls, finalizer.mediaID, videoID)
	}
	if finalizer.retryCalls != 1 || finalizer.retryCode != "YOUTUBE_PRIVACY_UPDATE_FAILED" || finalizer.retryMessage == "" {
		t.Fatalf("retry journal calls=%d code=%q message=%q", finalizer.retryCalls, finalizer.retryCode, finalizer.retryMessage)
	}
	if lookup.markPublishedCalls != 0 {
		t.Fatalf("MarkPublished calls=%d, want 0 after failed privacy update", lookup.markPublishedCalls)
	}
}

func TestYouTubeVideoAlreadyMatchesSkipsOnlyRedundantUpdates(t *testing.T) {
	scheduledAt := time.Now().Add(time.Hour)
	cases := []struct {
		name        string
		details     *models.YouTubeVideoDetails
		privacy     string
		publishAt   *time.Time
		title       string
		description string
		want        bool
	}{
		{"private unchanged", &models.YouTubeVideoDetails{Privacy: "private", Title: "title", Description: "description"}, "private", nil, "title", "description", true},
		{"unlisted unchanged", &models.YouTubeVideoDetails{Privacy: "unlisted", Title: "title", Description: "description"}, "unlisted", nil, "title", "description", true},
		{"privacy transition required", &models.YouTubeVideoDetails{Privacy: "private", Title: "title", Description: "description"}, "public", nil, "title", "description", false},
		{"metadata update required", &models.YouTubeVideoDetails{Privacy: "private", Title: "old", Description: "description"}, "private", nil, "title", "description", false},
		{"publish schedule update required", &models.YouTubeVideoDetails{Privacy: "private", Title: "title", Description: "description"}, "private", &scheduledAt, "title", "description", false},
		{"missing evidence", nil, "private", nil, "title", "description", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := youtubeVideoAlreadyMatches(tc.details, tc.privacy, tc.publishAt, tc.title, tc.description); got != tc.want {
				t.Fatalf("youtubeVideoAlreadyMatches() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPublishTarget_YouTube_ReusesPhase1VideoID_VideosUpdate validates
// the Phase-2 publish-bypass fix (Blocco #1 followup, P1 Migration 077).
//
// CONCRETE FIX:
//  1. PublishWorker.publishTarget now queries
//     youtube_target_publications.youtube_video_id for the target
//     BEFORE dispatching publisher.Publish.
//  2. When the row exists with youtube_upload_status="youtube_uploaded"
//     AND a non-empty youtube_video_id, the worker routes through
//     services.YouTubePrivacyUpdater.UpdateVideoPrivacy
//     (videos.update) instead of publisher.Publish (videos.insert).
//  3. publisher.Publish is NEVER called on the reuse path. The
//     YouTube quota charge drops from 1600 + chunking units (videos.insert)
//     to ~50 (videos.update metadata-only call).
//  4. The post_target ends with PlatformPostID == phase1VideoID
//     (NOT a brand-new videos.insert's id) and PublishedAt set.
//
// ─────────── BEFORE THE FIX (documented for posterity) ───────────
//
// Two-phase YouTube publishing flow:
//
//	PHASE 1 (upload_worker.processPublishJob::uploadVideoAsPrivateForTarget)
//	  - Calls services.YouTubeOAuthService.UploadVideoAsPrivate
//	    (videos.insert, privacy HARDCODED to "private")
//	  - On success stamps the youtube_target_publications row via
//	    YouTubeTargetPublicationRepository.MarkYouTubeUploaded.
//	PHASE 2 (publish_worker.publishTarget) — PRE-FIX behaviour:
//	  - Called publisher.Publish UNCONDITIONALLY for YouTube; produced
//	    a fresh full-resumable videos.insert. Orphaned the Phase-1
//	    private video. The post_target ended up with PlatformPostID =
//	    <PHASE2_VID> instead of <PHASE1_VID>. Dashboard "Published
//	    Video" link pointed at the wrong upload. YouTube quota was
//	    double-charged.
//
// ─────────── WHAT THE FIX-PATH TEST ASSERTS ───────────
//
//  1. publisher.Publish was NOT called for the reused Phase-1 video.
//     (Phase 2 took the videos.update path, not the videos.insert path.)
//  2. services.YouTubePrivacyUpdater.UpdateVideoPrivacy WAS called
//     exactly once with:
//     - videoID == phase1VideoID           (the YouTube video id Phase 1 stamped)
//     - privacyStatus == "public"         (post.PrivacyLevel cascade result)
//     - publishAt == post.PublishAt        (schedule cursor passed verbatim)
//     - title/description == post fields   (snippet reuse)
//     - accessToken == "fresh-bearer"      (post-vault.Renew, not stale)
//  3. The post_target transitioned to status=published with
//     PlatformPostID == phase1VideoID and PublishedAt != nil
//     (matches the SYNC-PUBLISH branch's full target stamp shape).
//  4. The youtube_target_publications row had MarkPublished called
//     exactly once (stamp published_at on the row).
//
// ─────────── SCOPE (YOUTUBE-ONLY) ───────────
//
// This test exercises the YouTube publish path specifically. A future
// bypass on Instagram/Twitter/TikTok/etc. would NOT trip this test
// (those platforms don't have an upload-worker → publish-worker
// deduplication gap because their Phase-1 path doesn't stamp a
// per-target public-id). Add a sibling test per-platform if a similar
// bypass exists for them.
func TestPublishTarget_YouTube_ReusesPhase1VideoID_VideosUpdate(t *testing.T) {
	const (
		phase1VideoID = "PHASE1_VID" // stamped by upload_worker.MarkYouTubeUploaded
		// phase1YTPubRowID is the PK the rows-returned-by-FindByPostTargetID
		// lookup carries — MarkPublished stamps published_at on this id.
		phase1YTPubRowID int64 = 7777
	)

	// Keep the schedule in the future regardless of when the suite runs.
	// A fixed historical date made this test fail after 12:00 UTC on the
	// fixture date, even though the production coercion was correct.
	publishAt := time.Now().UTC().Add(1 * time.Hour)

	posts := &mockPostStore{
		claimFn: func(id int64) (bool, error) { return true, nil },
		findByIDFn: func(id int64) (*models.Post, error) {
			return &models.Post{
				ID:           100,
				Caption:      "yt-caption",
				Title:        "yt-title",
				MediaURL:     "https://cdn.example.com/yt-video.mp4",
				PrivacyLevel: "public",
				PublishAt:    &publishAt,
				Status:       models.PostStatusScheduled,
			}, nil
		},
	}
	users := &mockUserStore{
		findPlatformAccountFn: func(id int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{
				ID:             10,
				Platform:       "youtube",
				PlatformUserID: "UCexpectedYtChan",
			}, nil
		},
	}
	svc := &mockProvider{
		baseMockProvider: baseMockProvider{platform: "youtube"},
		// publishFn panics if invoked: the fix MUST skip
		// publisher.Publish for the reuse path. If the worker hits
		// this, the bypass is broken.
		publishFn: func(ctx context.Context, accessToken, platformUserID string, payload models.PublishPayload) (*models.PublishResult, error) {
			t.Fatalf("FIX VIOLATION: publisher.Publish was called by PublishWorker.publishTarget for a post_target whose Phase-1 youtube_target_publications row exists (video_id=%q). The Phase-2 bypass is broken; videos.insert overran the Phase-1 videos.insert and is re-charging YouTube quota.", phase1VideoID)
			return nil, nil // unreachable; t.Fatalf already killed the test
		},
		// Channel binding check returns nil so the worker proceeds
		// past the P0#3 guard and reaches the bypass block.
		validateChannelBindingFn: func(ctx context.Context, accessToken, expectedChannelID string) error {
			return nil
		},
		// UpdateVideoPrivacy returns nil — the publish-side bypass
		// mark-completion is delegated to the row-stamp (post
		// UpdateStatus). The bypass test's real assertion is
		// updateVideoPrivacyCalls == 1 (this fn was invoked).
		updateVideoPrivacyFn: func(ctx context.Context, accessToken, videoID, privacyStatus string, pa *time.Time, title, description string) error {
			return nil
		},
	}
	vault := &mockCredentialVault{
		renewFn: func(ctx context.Context, accountID int64, tokenType string, refresh credentials.TokenRefresher) (*models.OAuthToken, error) {
			return &models.OAuthToken{AccessToken: "fresh-bearer"}, nil
		},
	}
	ytPubLookup := &mockYouTubeTargetPublicationLookup{
		findByPostTargetIDFn: func(ctx context.Context, postTargetID int64) (*models.YouTubeTargetPublication, error) {
			vid := phase1VideoID
			return &models.YouTubeTargetPublication{
				ID:                  phase1YTPubRowID,
				PostTargetID:        postTargetID,
				YouTubeUploadStatus: "youtube_uploaded",
				YouTubeVideoID:      &vid,
			}, nil
		},
	}
	w := newTestWorker(posts, users, "youtube", svc, vault)
	w.SetYouTubeTargetPublicationStore(ytPubLookup)

	t.Logf("PHASE 1 PRECONDITION: youtube_target_publications row stamped with youtube_video_id=%q + youtube_upload_status=\"youtube_uploaded\" (post_target_id=200, yt_pub_id=%d)", phase1VideoID, phase1YTPubRowID)
	t.Logf("PHASE 2 TRIGGER:      PublishWorker.publishTarget should route through YouTubePrivacyUpdater.UpdateVideoPrivacy, NOT publisher.Publish")

	if err := w.publishTarget(context.Background(), scheduledTarget()); err != nil {
		t.Fatalf("publishTarget: %v", err)
	}

	// ─────────── Fix-path assertions ───────────

	// (1) publisher.Publish MUST NOT have been called (the bypass
	// replaced it with UpdateVideoPrivacy). t.Fatalf inside publishFn
	// would have killed the test already if this assertion is
	// violated — the counter check is defensive depth.
	if svc.publishCalls != 0 {
		t.Errorf("publishCalls: want 0 (Phase-2 bypass must skip publisher.Publish when Phase-1 stamped youtube_video_id exists), got %d", svc.publishCalls)
	}

	// (2) UpdateVideoPrivacy MUST have been called exactly once.
	if svc.updateVideoPrivacyCalls != 1 {
		t.Errorf("updateVideoPrivacyCalls: want 1 (Phase-2 bypass must call YouTubePrivacyUpdater.UpdateVideoPrivacy across the Phase-1 stamped video_id), got %d", svc.updateVideoPrivacyCalls)
	}

	// (3) UpdateVideoPrivacy inputs MUST match the Phase-1 stamped
	// video_id, the cascade-resolved privacy, and the post.PublishAt
	// cursor. This is the precise "did we route through the right
	// code path with the right parameters" assertion.
	if svc.capturedUpdatePrivacyVID != phase1VideoID {
		t.Errorf("UpdateVideoPrivacy videoID: want %q (Phase-1 stamped), got %q", phase1VideoID, svc.capturedUpdatePrivacyVID)
	}
	// After Commit #2 (Finding #2 videos.update coercion): for a
	// future publishAt + privacy=public input, the publish_worker bypass
	// + UpdateVideoPrivacy both pass through services.CoercePrivacyForUpdate
	// which flips privacy to "private" (YouTube's API requires
	// privacyStatus=private alongside publishAt for scheduled
	// transitions). The captured mock value reflects the post-coerce
	// arg passed INTO UpdateVideoPrivacy — so "private" (NOT the
	// pre-coerce "public") is correct here.
	if svc.capturedUpdatePrivacyStatus != "private" {
		t.Errorf("UpdateVideoPrivacy privacyStatus: want %q (CoercePrivacyForUpdate: future+public → \"private\"), got %q", "private", svc.capturedUpdatePrivacyStatus)
	}
	if svc.capturedUpdatePrivacyTitle != "yt-title" {
		t.Errorf("UpdateVideoPrivacy title: want %q, got %q", "yt-title", svc.capturedUpdatePrivacyTitle)
	}
	if svc.capturedUpdatePrivacyDescription != "yt-caption" {
		t.Errorf("UpdateVideoPrivacy description: want %q, got %q", "yt-caption", svc.capturedUpdatePrivacyDescription)
	}
	if svc.capturedUpdatePrivacyPublishAt == nil || !svc.capturedUpdatePrivacyPublishAt.Equal(publishAt) {
		t.Errorf("UpdateVideoPrivacy publishAt: want %v, got %v", publishAt, svc.capturedUpdatePrivacyPublishAt)
	}
	if svc.capturedUpdatePrivacyAccessToken != "fresh-bearer" {
		t.Errorf("UpdateVideoPrivacy accessToken: want %q (post-vault.Renew), got %q", "fresh-bearer", svc.capturedUpdatePrivacyAccessToken)
	}

	// (4) The post_target transitioned to status='published' with
	// PlatformPostID == phase1VideoID AND PublishedAt != nil. This
	// mirrors the SYNC-PUBLISH branch's full stamp shape so the
	// dashboard "Published Video" view renders correctly.
	if len(posts.updateTargets) == 0 {
		t.Fatalf("UpdateStatus was never called; expected at least one call after publishTarget")
	}
	finalTarget := posts.updateTargets[len(posts.updateTargets)-1]
	if finalTarget.Status != models.PostStatusPublished {
		t.Errorf("final target.Status: want published, got %q", finalTarget.Status)
	}
	if finalTarget.PlatformPostID != "UCexpectedYtChan:PHASE1_VID" {
		t.Errorf("final target.PlatformPostID: want %q (composite channelID:videoID shape — Finding #1 blocker fix), got %q", "UCexpectedYtChan:PHASE1_VID", finalTarget.PlatformPostID)
	}
	if finalTarget.PublishedAt == nil {
		t.Errorf("final target.PublishedAt: want non-nil (must mirror the SYNC-PUBLISH branch's full stamp shape), got nil")
	}

	// (5) The youtube_target_publications row's MarkPublished was
	// called exactly once — stamps published_at on the row that
	// the Phase-2 bypass consumed.
	if ytPubLookup.markPublishedCalls != 1 {
		t.Errorf("ytPubLookup.markPublishedCalls: want 1, got %d", ytPubLookup.markPublishedCalls)
	}
	if ytPubLookup.lastMarkPublishedID != phase1YTPubRowID {
		t.Errorf("ytPubLookup.lastMarkPublishedID: want %d (Phase-1 yt-pub row id), got %d", phase1YTPubRowID, ytPubLookup.lastMarkPublishedID)
	}
}

// TestPublishTarget_YouTubeUploadJobWaitsForMaterializedDelivery prevents a
// race between the upload delivery pool and the publish worker. Upload-job
// posts must never fall through to a second videos.insert while their
// youtube_target_publications row is still being created.
func TestPublishTarget_YouTubeUploadJobWaitsForMaterializedDelivery(t *testing.T) {
	uploadJobID := int64(9001)
	posts := &mockPostStore{
		claimFn: func(int64) (bool, error) { return true, nil },
		findByIDFn: func(int64) (*models.Post, error) {
			return &models.Post{ID: 100, Title: "queued", Caption: "caption", UploadJobID: &uploadJobID}, nil
		},
	}
	users := &mockUserStore{
		findPlatformAccountFn: func(int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{ID: 10, Platform: models.PlatformYouTube, PlatformUserID: "UCexpectedYtChan"}, nil
		},
	}
	provider := &mockProvider{
		baseMockProvider: baseMockProvider{platform: models.PlatformYouTube},
		publishFn: func(context.Context, string, string, models.PublishPayload) (*models.PublishResult, error) {
			t.Fatal("upload-job target must wait for materialized delivery, not call videos.insert")
			return nil, nil
		},
		validateChannelBindingFn: func(context.Context, string, string) error { return nil },
	}
	vault := &mockCredentialVault{
		renewFn: func(context.Context, int64, string, credentials.TokenRefresher) (*models.OAuthToken, error) {
			return &models.OAuthToken{AccessToken: "fresh-bearer"}, nil
		},
	}
	lookup := &mockYouTubeTargetPublicationLookup{
		findByPostTargetIDFn: func(context.Context, int64) (*models.YouTubeTargetPublication, error) { return nil, nil },
	}
	w := newTestWorker(posts, users, models.PlatformYouTube, provider, vault)
	w.SetYouTubeTargetPublicationStore(lookup)

	target := scheduledTarget()
	if err := w.publishTarget(context.Background(), target); err != nil {
		t.Fatalf("publishTarget: %v", err)
	}
	if target.Status != models.PostStatusWaitingProvider {
		t.Fatalf("target status: want %q, got %q", models.PostStatusWaitingProvider, target.Status)
	}
	if target.ErrorMessage != "waiting for YouTube delivery materialization" {
		t.Fatalf("target error: got %q", target.ErrorMessage)
	}
}

// TestPublishTarget_YouTube_NoPhase1Row_FallsThroughToPublish captures
// the FALL-THROUGH behaviour required for the bypass to be safe: when
// no youtube_target_publications row exists for the target (Phase 1
// has NOT run / FAILED / not yet stamped), the worker MUST continue
// to call publisher.Publish so a fresh videos.insert lands on the
// channel. Without this test, a future refactor that flips the
// default to "always UpdateVideoPrivacy" could regress to a state
// where pre-Phase-1 posts never get publicly uploaded at all.
//
// SCOPE: same YouTube channel-binding precondition; ytPubLookup
// returns (nil, nil) (the contract for the worker's FindByPostTargetID
// shape — "no row" is NOT an error).
func TestPublishTarget_YouTube_NoPhase1Row_FallsThroughToPublish(t *testing.T) {
	posts := &mockPostStore{
		claimFn: func(id int64) (bool, error) { return true, nil },
		findByIDFn: func(id int64) (*models.Post, error) {
			return &models.Post{
				ID:           100,
				Caption:      "yt-caption",
				Title:        "yt-title",
				MediaURL:     "https://cdn.example.com/yt-video.mp4",
				PrivacyLevel: "public",
				Status:       models.PostStatusScheduled,
			}, nil
		},
	}
	users := &mockUserStore{
		findPlatformAccountFn: func(id int64) (*models.PlatformAccount, error) {
			return &models.PlatformAccount{
				ID:             10,
				Platform:       "youtube",
				PlatformUserID: "UCexpectedYtChan",
			}, nil
		},
	}
	svc := &mockProvider{
		baseMockProvider: baseMockProvider{platform: "youtube"},
		publishFn: func(ctx context.Context, accessToken, platformUserID string, payload models.PublishPayload) (*models.PublishResult, error) {
			return &models.PublishResult{
				PlatformMediaID: "FRESH_VID_NO_PHASE1_ROW",
				PlatformURL:     "https://www.youtube.com/watch?v=FRESH_VID_NO_PHASE1_ROW",
			}, nil
		},
		validateChannelBindingFn: func(ctx context.Context, accessToken, expectedChannelID string) error {
			return nil
		},
	}
	vault := &mockCredentialVault{
		renewFn: func(ctx context.Context, accountID int64, tokenType string, refresh credentials.TokenRefresher) (*models.OAuthToken, error) {
			return &models.OAuthToken{AccessToken: "fresh-bearer"}, nil
		},
	}
	ytPubLookup := &mockYouTubeTargetPublicationLookup{
		// Phase 1 has not stamped anything yet — the upload worker
		// either hasn't run, FAILED, or was never scheduled for this
		// post_target. The worker MUST fall through to publisher.Publish.
		findByPostTargetIDFn: func(ctx context.Context, postTargetID int64) (*models.YouTubeTargetPublication, error) {
			return nil, nil
		},
	}
	w := newTestWorker(posts, users, "youtube", svc, vault)
	w.SetYouTubeTargetPublicationStore(ytPubLookup)

	if err := w.publishTarget(context.Background(), scheduledTarget()); err != nil {
		t.Fatalf("publishTarget: %v", err)
	}

	if svc.publishCalls != 1 {
		t.Errorf("publishCalls: want 1 (no Phase-1 row exists so worker MUST publish normally), got %d", svc.publishCalls)
	}
	if svc.updateVideoPrivacyCalls != 0 {
		t.Errorf("updateVideoPrivacyCalls: want 0 (no Phase-1 row to reuse), got %d", svc.updateVideoPrivacyCalls)
	}
	if len(posts.updateTargets) == 0 {
		t.Fatalf("UpdateStatus was never called")
	}
	if posts.updateTargets[len(posts.updateTargets)-1].PlatformPostID != "FRESH_VID_NO_PHASE1_ROW" {
		t.Errorf("final target.PlatformPostID: want %q (publisher mock return), got %q",
			"FRESH_VID_NO_PHASE1_ROW",
			posts.updateTargets[len(posts.updateTargets)-1].PlatformPostID)
	}
}
