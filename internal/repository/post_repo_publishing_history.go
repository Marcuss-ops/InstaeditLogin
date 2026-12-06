package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

// LatestPublishedByAccount returns the most recent successful publication
// InstaEdit recorded for each channel in a workspace.
func (r *PostRepository) LatestPublishedByAccount(ctx context.Context, workspaceID int64) (map[int64]models.PublishedAccountPost, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT ON (pt.platform_account_id)
		       pt.platform_account_id,
		       COALESCE(ytp.published_at, pt.published_at),
		       COALESCE(p.title, ''),
		       COALESCE(ytp.youtube_video_id, pt.platform_post_id, '')
		FROM post_targets pt
	JOIN posts p ON p.id = pt.post_id
	LEFT JOIN youtube_target_publications ytp ON ytp.post_target_id = pt.id
	WHERE p.workspace_id = $1
	  AND pt.status = 'published'
	  AND COALESCE(ytp.published_at, pt.published_at) IS NOT NULL
	ORDER BY pt.platform_account_id,
	         COALESCE(ytp.published_at, pt.published_at) DESC,
	         pt.id DESC`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list latest published channel posts: %w", err)
	}
	defer rows.Close()

	result := make(map[int64]models.PublishedAccountPost)
	for rows.Next() {
		var accountID int64
		var publishedAt sql.NullTime
		var title string
		var videoID string
		if err := rows.Scan(&accountID, &publishedAt, &title, &videoID); err != nil {
			return nil, fmt.Errorf("scan latest published channel post: %w", err)
		}
		post := models.PublishedAccountPost{Title: title, VideoID: videoID}
		if publishedAt.Valid {
			t := publishedAt.Time
			post.PublishedAt = &t
		}
		result[accountID] = post
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate latest published channel posts: %w", err)
	}
	return result, nil
}
