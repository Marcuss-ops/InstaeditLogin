DROP INDEX IF EXISTS idx_yt_target_publications_copyright_pending;

CREATE INDEX idx_yt_target_publications_copyright_pending
  ON youtube_target_publications (copyright_checked_at, id)
  WHERE youtube_video_id IS NOT NULL
    AND copyright_status IN ('pending', 'processing', 'error', 'unknown');
