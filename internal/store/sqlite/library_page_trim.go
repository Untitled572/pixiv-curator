package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

// TrimLibraryArtistPages removes pagination rows without changing discovery decisions or artwork metadata.
func (s *Store) TrimLibraryArtistPages(ctx context.Context, id, round int64) (int64, int64, error) {
	if id <= 0 || round <= 0 {
		return 0, 0, domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	var matched int
	err = tx.QueryRowContext(ctx, `SELECT 1
 FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id
 JOIN library_cleanup_state state ON state.id=1 AND state.initialized=1 AND state.round=?
 WHERE b.artist_id=? AND b.kept=0
 AND a.review_status='approved' AND a.collection_enabled=1
 AND NOT EXISTS(SELECT 1 FROM jobs WHERE dedupe_key=? AND state IN ('pending','running','retry_wait','paused_auth'))`,
		round, id, fmt.Sprintf("artist-restore:%d", id)).Scan(&matched)
	if err == sql.ErrNoRows {
		return 0, 0, domain.ErrConflict
	}
	if err != nil {
		return 0, 0, err
	}

	var total, first int64
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE p.page_index=0)
FROM artworks w JOIN image_pages p ON p.illust_id=w.id WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1`, id).Scan(&total, &first)
	if err != nil {
		return 0, 0, err
	}
	target := max(total/2, first)
	if total <= target || total < 2 {
		return total, total, nil
	}

	_, err = tx.ExecContext(ctx, `WITH ranked AS (
 SELECT p.illust_id,p.page_index,
  row_number() OVER (PARTITION BY p.page_index=0 ORDER BY CASE WHEN p.page_index>0 THEN random() END) AS rank
 FROM artworks w JOIN image_pages p ON p.illust_id=w.id WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
), keep AS (
 SELECT illust_id,page_index,(page_index=0 OR rank<=?) AS retained FROM ranked
), limits AS MATERIALIZED (
 SELECT illust_id,json_group_array(page_index ORDER BY page_index) FILTER (WHERE retained) AS page_indices
 FROM keep GROUP BY illust_id HAVING min(retained)=0
)
UPDATE artworks SET retained_page_indices=limits.page_indices FROM limits WHERE artworks.id=limits.illust_id`, id, target-first)
	if err != nil {
		return 0, 0, err
	}
	if _, err = deleteExcludedArtistPages(ctx, tx, id, "", true); err != nil {
		return 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET trimmed=1 WHERE artist_id=?`, id); err != nil {
		return 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artists SET trimmed_at=? WHERE id=?`, time.Now().UnixMilli(), id); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	s.stratifiedFeedbackTags.Store(nil)
	s.RequestSelectionSnapshotRefresh()
	return total, target, nil
}

// RemoveLibraryArtistLastPages prunes the current last retained page for each
// multi-page visible illustration of the review artist, keeping at least one page.
func (s *Store) RemoveLibraryArtistLastPages(ctx context.Context, id, round int64) (int64, error) {
	if id <= 0 || round <= 0 {
		return 0, domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var matched int
	err = tx.QueryRowContext(ctx, `SELECT 1
 FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id
 JOIN library_cleanup_state state ON state.id=1 AND state.initialized=1 AND state.round=?
 WHERE b.artist_id=? AND b.kept=0
 AND a.review_status='approved' AND a.collection_enabled=1
 AND NOT EXISTS(SELECT 1 FROM jobs WHERE dedupe_key=? AND state IN ('pending','running','retry_wait','paused_auth'))`,
		round, id, fmt.Sprintf("artist-restore:%d", id)).Scan(&matched)
	if err == sql.ErrNoRows {
		return 0, domain.ErrConflict
	}
	if err != nil {
		return 0, err
	}

	_, err = tx.ExecContext(ctx, `WITH targets AS MATERIALIZED (
 SELECT w.id AS illust_id, MAX(p.page_index) AS last_page
 FROM artworks w
 JOIN image_pages p ON p.illust_id=w.id
 WHERE w.artist_id=? AND w.visible=1 AND w.kind='illust' AND w.page_count>=2
 GROUP BY w.id
 HAVING COUNT(*)>=2
)
UPDATE artworks AS w
SET retained_page_indices=(
 SELECT json_group_array(p.page_index ORDER BY p.page_index)
 FROM image_pages p
 WHERE p.illust_id=w.id AND p.page_index<>targets.last_page
)
FROM targets
WHERE w.id=targets.illust_id`, id)
	if err != nil {
		return 0, err
	}
	removed, err := deleteExcludedArtistPages(ctx, tx, id, "", false)
	if err != nil {
		return 0, err
	}
	if removed > 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET trimmed=1 WHERE artist_id=?`, id); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artists SET trimmed_at=? WHERE id=?`, time.Now().UnixMilli(), id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if removed > 0 {
		s.RequestSelectionSnapshotRefresh()
	}
	return removed, nil
}

// RemoveLibraryArtistOldArtworks keeps the newest 90% of visible non-manga
// artworks for the review artist (at least 1) and hides/prunes the oldest 10%.
func (s *Store) RemoveLibraryArtistOldArtworks(ctx context.Context, id, round int64) (int64, int64, int64, error) {
	if id <= 0 || round <= 0 {
		return 0, 0, 0, domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()

	var matched int
	err = tx.QueryRowContext(ctx, `SELECT 1
 FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id
 JOIN library_cleanup_state state ON state.id=1 AND state.initialized=1 AND state.round=?
 WHERE b.artist_id=? AND b.kept=0
 AND a.review_status='approved' AND a.collection_enabled=1
 AND NOT EXISTS(SELECT 1 FROM jobs WHERE dedupe_key=? AND state IN ('pending','running','retry_wait','paused_auth'))`,
		round, id, fmt.Sprintf("artist-restore:%d", id)).Scan(&matched)
	if err == sql.ErrNoRows {
		return 0, 0, 0, domain.ErrConflict
	}
	if err != nil {
		return 0, 0, 0, err
	}

	var total int64
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*)
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
 AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)`, id).Scan(&total)
	if err != nil {
		return 0, 0, 0, err
	}
	if total < 2 {
		return total, total, 0, nil
	}
	keep := max(int64(1), (total*9)/10)

	_, err = tx.ExecContext(ctx, `WITH ranked AS (
 SELECT w.id,
  row_number() OVER (ORDER BY COALESCE(w.published_at,0) DESC, w.id DESC) AS rn
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
 AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)
), drop_works AS MATERIALIZED (
 SELECT id FROM ranked WHERE rn>?
)
UPDATE artworks SET retained_page_indices='[]', visible=0
WHERE id IN (SELECT id FROM drop_works)`, id, keep)
	if err != nil {
		return 0, 0, 0, err
	}
	removedPages, err := deleteExcludedArtistPages(ctx, tx, id, "", true)
	if err != nil {
		return 0, 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM artwork_preferences
 WHERE value='dislike'
 AND illust_id IN (SELECT id FROM artworks WHERE artist_id=? AND kind<>'manga' AND visible=0 AND retained_page_indices='[]')`, id); err != nil {
		return 0, 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET trimmed=1 WHERE artist_id=?`, id); err != nil {
		return 0, 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artists SET trimmed_at=? WHERE id=?`, time.Now().UnixMilli(), id); err != nil {
		return 0, 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	s.stratifiedFeedbackTags.Store(nil)
	s.RequestSelectionSnapshotRefresh()
	return total, keep, removedPages, nil
}

// History rows reference the exact page. When clearDislikes is true (trim or
// old-artwork pruning), dislike feedback on removed pages is also cleared so
// pruned pages no longer penalize the artist or selection weights.
func deleteExcludedArtistPages(ctx context.Context, tx *sql.Tx, artistID int64, lastPageScope string, clearDislikes bool) (int64, error) {
	if lastPageScope != "" {
		lastPageScope = " AND p.page_index=w.page_count-1 AND " + lastPageScope
	}
	pruned := `(illust_id,page_index) IN (
 SELECT p.illust_id,p.page_index FROM artworks w JOIN image_pages p ON p.illust_id=w.id
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.retained_page_indices IS NOT NULL
 ` + lastPageScope + `
 AND p.page_index NOT IN (SELECT value FROM json_each(w.retained_page_indices))
)`
	if clearDislikes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM image_feedback WHERE value='dislike' AND `+pruned, artistID); err != nil {
			return 0, err
		}
	}
	for _, table := range []string{"selection_history", "distribution_history"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+pruned, artistID); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM image_pages WHERE `+pruned, artistID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RestoreLibraryArtistPages removes the trim limits and queues a full artwork
// scan from the start at history priority in the same transaction.
func (s *Store) RestoreLibraryArtistPages(ctx context.Context, id int64) (string, error) {
	if id <= 0 {
		return "", domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `UPDATE artworks
SET visible=CASE WHEN retained_page_indices='[]' THEN 1 ELSE visible END,
    retained_page_indices=NULL
WHERE artist_id=? AND kind<>'manga' AND retained_page_indices IS NOT NULL
AND EXISTS(SELECT 1 FROM artists WHERE id=artworks.artist_id AND review_status='approved' AND collection_enabled=1)`, id)
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", domain.ErrConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artists SET trimmed_at=NULL WHERE id=?`, id); err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]any{"artist_id": id, "phase": "history"})
	jobID, err := enqueue(ctx, tx, "sync_artist", fmt.Sprintf("artist-restore:%d", id), payload)
	if err != nil {
		return "", err
	}
	return jobID, tx.Commit()
}
