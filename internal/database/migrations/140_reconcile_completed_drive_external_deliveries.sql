-- Reconcile legacy Velox deliveries whose Google Drive export completed but
-- whose external delivery journal was left at `downloading`.
--
-- The Drive session's completed state and remote file ID are authoritative;
-- this backfill never retries or starts an upload. Require the linked upload
-- job and post target to also be complete, and refuse conflicting IDs.

WITH completed_drive_exports AS (
    SELECT pt.id AS post_target_id,
           uj.id AS upload_job_id,
           uj.post_id,
           ds.remote_file_id,
           ds.remote_url
      FROM external_deliveries ed
      JOIN upload_jobs uj ON uj.id = ed.upload_job_id
      JOIN posts p ON p.id = uj.post_id
      JOIN post_targets pt ON pt.post_id = p.id AND pt.status = 'published'
      JOIN platform_accounts pa ON pa.id = pt.platform_account_id
      JOIN external_destinations d
        ON d.id = ed.external_destination_id
       AND d.platform_account_id = pa.id
      JOIN delivery_sessions ds
        ON ds.deliverable_type = pa.platform
       AND ds.idempotency_key = 'post_target_' || pt.id::text
     WHERE ed.source_system = 'velox'
       AND ed.status = 'downloading'
       AND uj.source_type = 'velox_artifact'
       AND uj.status = 'publish_completed'
       AND pa.platform = 'google-drive'
       AND ds.state = 'completed'
       AND NULLIF(ds.remote_file_id, '') IS NOT NULL
       AND (ed.platform_media_id IS NULL OR ed.platform_media_id = ds.remote_file_id)
       AND (NULLIF(pt.platform_post_id, '') IS NULL OR pt.platform_post_id = ds.remote_file_id)
)
UPDATE post_targets pt
   SET platform_post_id = c.remote_file_id,
       updated_at = NOW()
  FROM completed_drive_exports c
 WHERE pt.id = c.post_target_id
   AND NULLIF(pt.platform_post_id, '') IS NULL;

WITH completed_drive_exports AS (
    SELECT ed.id AS external_delivery_id,
           uj.post_id,
           ds.remote_file_id,
           ds.remote_url
      FROM external_deliveries ed
      JOIN upload_jobs uj ON uj.id = ed.upload_job_id
      JOIN posts p ON p.id = uj.post_id
      JOIN post_targets pt ON pt.post_id = p.id AND pt.status = 'published'
      JOIN platform_accounts pa ON pa.id = pt.platform_account_id
      JOIN external_destinations d
        ON d.id = ed.external_destination_id
       AND d.platform_account_id = pa.id
      JOIN delivery_sessions ds
        ON ds.deliverable_type = pa.platform
       AND ds.idempotency_key = 'post_target_' || pt.id::text
     WHERE ed.source_system = 'velox'
       AND ed.status = 'downloading'
       AND uj.source_type = 'velox_artifact'
       AND uj.status = 'publish_completed'
       AND pa.platform = 'google-drive'
       AND ds.state = 'completed'
       AND NULLIF(ds.remote_file_id, '') IS NOT NULL
       AND (ed.platform_media_id IS NULL OR ed.platform_media_id = ds.remote_file_id)
       AND pt.platform_post_id = ds.remote_file_id
)
UPDATE external_deliveries ed
   SET status = 'published',
       post_id = COALESCE(ed.post_id, c.post_id),
       platform_media_id = COALESCE(ed.platform_media_id, c.remote_file_id),
       platform_url = COALESCE(NULLIF(ed.platform_url, ''), NULLIF(c.remote_url, '')),
       last_error_code = NULL,
       last_error_message = NULL,
       completed_at = COALESCE(ed.completed_at, NOW()),
       updated_at = NOW()
  FROM completed_drive_exports c
 WHERE ed.id = c.external_delivery_id
   AND ed.status = 'downloading';
