# Content package calendar API

`GET /api/v1/content-packages/calendar` returns scheduled content packages
for the authenticated workspace. Each item includes its saved metadata,
channel targets, schedule, and the current per-target publication projection
(upload/post status, YouTube delivery state, video ID and watch URL, thumbnail status,
requested and read-back privacy, privacy check time, retry/backoff, attempt
count, and delivery error when present).

Query parameters:

- `workspace_id` — optional when the authenticated identity already selects a
  workspace; cross-workspace access is rejected.
- `from`, `to` — optional RFC3339 timestamps; the interval is `[from, to)`.
  Defaults to seven days before now through thirty days after now. The maximum
  interval is 180 days.
- `limit` — optional, from 1 through 200; defaults to 100. `has_more: true`
  means the selected range contains additional rows; query a narrower time
  range to read them.

Example:

```http
GET /api/v1/content-packages/calendar?from=2026-12-07T00:00:00Z&to=2026-12-10T00:00:00Z
```

The result is a read projection. `content_packages` and `publish_snapshots`
hold the editable plan; `upload_jobs`, `post_targets`, and
`youtube_target_publications` remain the sources of truth for execution.
For worker-created draft cards and legacy posts, use the existing
`GET /api/v1/posts` and `GET /api/v1/content/{content_id}/pipeline` endpoints.

## Recovering an upload with a lost response

An upload whose worker lease expired before saving YouTube's returned video
ID is quarantined as `upload_result_unknown`; automatic retries do not upload
it again. After identifying the matching private video in YouTube, an
authorized owner can reconcile it:

```http
POST /api/v1/post-targets/{post_target_id}/reconcile-upload
Content-Type: application/json

{"youtube_video_id":"VIDEO_ID"}
```

The API refreshes the account's OAuth token, reads the video from YouTube,
checks that it belongs to the target channel and is still private, then
atomically records the ID and advances the delivery to `youtube_uploaded`.
It rejects a video ID already attached to another delivery. This action only
records a verified upload; it never starts a new upload. The calendar then
shows the saved video ID and subsequent processing/publication state.
