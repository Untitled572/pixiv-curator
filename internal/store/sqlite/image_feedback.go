package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

// SetImageFeedback replaces the current preference for one fixed catalog page.
// Neutral removes the override; no event is accumulated.
func (s *Store) SetImageFeedback(ctx context.Context, illustID int64, pageIndex int, value string) (string, error) {
	if illustID <= 0 || pageIndex < 0 || (value != "like" && value != "dislike" && value != "neutral") {
		return "", domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var artistID int64
	if err = tx.QueryRowContext(ctx, `SELECT w.artist_id FROM image_pages p JOIN artworks w ON w.id=p.illust_id WHERE p.illust_id=? AND p.page_index=? AND w.kind<>'manga'`, illustID, pageIndex).Scan(&artistID); err != nil {
		if err == sql.ErrNoRows {
			return "", domain.ErrNotFound
		}
		return "", err
	}
	if value == "neutral" {
		_, err = tx.ExecContext(ctx, `DELETE FROM image_feedback WHERE illust_id=? AND page_index=?`, illustID, pageIndex)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO image_feedback(illust_id,page_index,value,updated_at) VALUES(?,?,?,?) ON CONFLICT(illust_id,page_index) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at WHERE image_feedback.value<>excluded.value`, illustID, pageIndex, value, time.Now().UnixMilli())
	}
	if err != nil {
		return "", err
	}
	if value != "dislike" {
		if err = refreshCleanupBatchReason(ctx, tx, artistID); err != nil {
			return "", err
		}
	}
	if value == "like" {
		type bookmarkTarget struct {
			id         string
			visibility string
		}
		var targets []bookmarkTarget
		rows, queryErr := tx.QueryContext(ctx, `SELECT id,bookmark_visibility FROM accounts WHERE deleted=0 AND bookmark_on_like=1 ORDER BY is_default DESC,created_at,id`)
		if queryErr != nil {
			return "", queryErr
		}
		for rows.Next() {
			var t bookmarkTarget
			if err = rows.Scan(&t.id, &t.visibility); err != nil {
				rows.Close()
				return "", err
			}
			targets = append(targets, t)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
		for _, target := range targets {
			if _, err = enqueueRemoteBookmark(ctx, tx, target.id, illustID, target.visibility); err != nil {
				return "", err
			}
		}
	} else {
		if err = cancelPendingRemoteBookmarksForArtwork(ctx, tx, illustID); err != nil {
			return "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	s.stratifiedFeedbackTags.Store(nil)
	return value, nil
}

// ImageFeedbackTags returns bounded signed per-tag page counts, counting each
// normalized tag once per feedback page.
func (s *Store) ImageFeedbackTags(ctx context.Context) (map[string]float64, error) {
	counts := map[string]float64{}
	rows, err := s.db.QueryContext(ctx, `SELECT t.normalized_name,SUM(CASE f.value WHEN 'like' THEN 1.0 ELSE -1.0 END) AS score
		FROM image_feedback f
		CROSS JOIN artworks w ON w.id=f.illust_id AND w.visible=1 AND w.kind<>'manga'
		JOIN artwork_tags at ON at.illust_id=f.illust_id
		JOIN tags t ON t.id=at.tag_id
		WHERE EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed')
		GROUP BY t.normalized_name ORDER BY ABS(score) DESC,t.normalized_name LIMIT 10000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		var score float64
		if err = rows.Scan(&tag, &score); err != nil {
			return nil, err
		}
		counts[strings.ToLower(strings.TrimSpace(tag))] = score
	}
	return counts, rows.Err()
}

var _ interface {
	SetImageFeedback(context.Context, int64, int, string) (string, error)
	ImageFeedbackTags(context.Context) (map[string]float64, error)
} = (*Store)(nil)
