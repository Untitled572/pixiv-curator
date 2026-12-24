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
	if err = refreshCleanupBatchReason(ctx, tx, id); err != nil {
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
	removed, err := deleteExcludedArtistPages(ctx, tx, id, "", true)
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
		if err = refreshCleanupBatchReason(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if removed > 0 {
		s.stratifiedFeedbackTags.Store(nil)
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
	if err = refreshCleanupBatchReason(ctx, tx, id); err != nil {
		return 0, 0, 0, err
	}
	if err = refreshCleanupBatchOldSamples(ctx, tx, id); err != nil {
		return 0, 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	s.stratifiedFeedbackTags.Store(nil)
	s.RequestSelectionSnapshotRefresh()
	return total, keep, removedPages, nil
}

// RemoveLibraryArtistDislikedPages removes only the pages marked as disliked
// for the review artist. Works with remaining pages keep them via
// retained_page_indices; works with no remaining pages are hidden (visible=0).
func (s *Store) RemoveLibraryArtistDislikedPages(ctx context.Context, id, round int64) (int64, int64, error) {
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

	var hiddenArtworks int64
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*)
 FROM artworks w
 WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga'
   AND EXISTS(SELECT 1 FROM image_pages p JOIN image_feedback f ON f.illust_id=p.illust_id AND f.page_index=p.page_index AND f.value='dislike' WHERE p.illust_id=w.id)
   AND NOT EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id AND NOT EXISTS(SELECT 1 FROM image_feedback f WHERE f.illust_id=p.illust_id AND f.page_index=p.page_index AND f.value='dislike'))`, id).Scan(&hiddenArtworks)
	if err != nil {
		return 0, 0, err
	}

	_, err = tx.ExecContext(ctx, `WITH targets AS MATERIALIZED (
 SELECT w.id AS illust_id,
   COALESCE((
     SELECT json_group_array(p.page_index ORDER BY p.page_index)
     FROM image_pages p
     WHERE p.illust_id=w.id
       AND NOT EXISTS(SELECT 1 FROM image_feedback f WHERE f.illust_id=p.illust_id AND f.page_index=p.page_index AND f.value='dislike')
   ), '[]') AS keep_indices
 FROM artworks w
 WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga'
   AND EXISTS(SELECT 1 FROM image_pages p JOIN image_feedback f ON f.illust_id=p.illust_id AND f.page_index=p.page_index AND f.value='dislike' WHERE p.illust_id=w.id)
)
UPDATE artworks AS w
SET retained_page_indices=targets.keep_indices,
    visible=CASE WHEN targets.keep_indices='[]' THEN 0 ELSE w.visible END
FROM targets
WHERE w.id=targets.illust_id`, id)
	if err != nil {
		return 0, 0, err
	}

	removedPages, err := deleteExcludedArtistPages(ctx, tx, id, "", true)
	if err != nil {
		return 0, 0, err
	}
	if removedPages > 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM artwork_preferences
 WHERE value='dislike'
 AND illust_id IN (SELECT id FROM artworks WHERE artist_id=? AND kind<>'manga' AND visible=0 AND retained_page_indices='[]')`, id); err != nil {
			return 0, 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET trimmed=1 WHERE artist_id=?`, id); err != nil {
			return 0, 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artists SET trimmed_at=? WHERE id=?`, time.Now().UnixMilli(), id); err != nil {
			return 0, 0, err
		}
		if err = refreshCleanupBatchReason(ctx, tx, id); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	if removedPages > 0 {
		s.stratifiedFeedbackTags.Store(nil)
		s.RequestSelectionSnapshotRefresh()
	}
	return removedPages, hiddenArtworks, nil
}

// refreshCleanupBatchOldSamples replaces the trailing old-artwork preview slots
// in library_cleanup_batch.samples_json with up to 3 random samples from the
// next old-artwork pruning window while preserving earlier still-valid samples.
func refreshCleanupBatchOldSamples(ctx context.Context, tx *sql.Tx, artistID int64) error {
	var saved []byte
	err := tx.QueryRowContext(ctx, `SELECT samples_json FROM library_cleanup_batch WHERE artist_id=?`, artistID).Scan(&saved)
	if err == sql.ErrNoRows || len(saved) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := cleanupSavedSamples(ctx, tx, saved)
	if err != nil {
		return err
	}
	kept := make([]domain.LibraryCleanupSample, 0, cleanupSampleLimit)
	seen := make(map[string]bool, cleanupSampleLimit)
	for _, sample := range current {
		if sample.Reason == "old" || seen[sample.IllustID] {
			continue
		}
		if len(kept) >= cleanupSampleLimit-cleanupOldSampleCount {
			break
		}
		seen[sample.IllustID] = true
		kept = append(kept, sample)
	}
	nextOld, err := cleanupOldArtworkSamples(ctx, tx, artistID, min(cleanupOldSampleCount, cleanupSampleLimit-len(kept)), seen)
	if err != nil {
		return err
	}
	kept = append(kept, nextOld...)
	encoded, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET samples_json=? WHERE artist_id=?`, string(encoded), artistID)
	return err
}

// refreshCleanupBatchReason clears stale priority audit reasons on the current
// review batch when a trim/prune operation removes the triggering condition.
func refreshCleanupBatchReason(ctx context.Context, tx *sql.Tx, artistID int64) error {
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT audit_reason FROM library_cleanup_batch WHERE artist_id=?`, artistID).Scan(&reason)
	if err == sql.ErrNoRows || reason == "" || reason == "routine" {
		return nil
	}
	if err != nil {
		return err
	}
	stillValid := true
	switch reason {
	case "dislikes":
		var likes, dislikes int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(f.value='like'),0), COALESCE(SUM(f.value='dislike'),0)
 FROM image_feedback f
 JOIN artworks w ON w.id=f.illust_id
 WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga'
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed')`, artistID).Scan(&likes, &dislikes); err != nil {
			return err
		}
		stillValid = dislikes-likes > 0
	case "new_dislikes":
		var recent int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)
 FROM image_feedback f
 JOIN artworks w ON w.id=f.illust_id
 LEFT JOIN library_cleanup_skip s ON s.artist_id=w.artist_id
 WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga' AND f.value='dislike'
   AND f.updated_at>COALESCE(s.started_at,0)
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed')`, artistID).Scan(&recent); err != nil {
			return err
		}
		stillValid = recent >= 2
	case "large_catalog", cleanupPageRatioReason:
		var works, pages int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT w.id), COUNT(p.illust_id)
 FROM artworks w
 LEFT JOIN image_pages p ON p.illust_id=w.id AND p.media_state='indexed'
 WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga'`, artistID).Scan(&works, &pages); err != nil {
			return err
		}
		if reason == "large_catalog" {
			stillValid = pages >= 1000
		} else {
			stillValid = works > 0 && pages >= 50 && pages >= 2*works
		}
	case "recent_ai", "new_ai":
		var hasAI bool
		cutoff := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
		if reason == "new_ai" {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artworks w LEFT JOIN library_cleanup_skip s ON s.artist_id=w.artist_id WHERE w.artist_id=? AND w.visible=1 AND w.ai_status='ai' AND w.created_at>COALESCE(s.started_at,0))`, artistID).Scan(&hasAI); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artworks w WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga' AND w.ai_status='ai' AND w.published_at>=?)`, artistID, cutoff).Scan(&hasAI); err != nil {
				return err
			}
		}
		stillValid = hasAI
	}
	if !stillValid {
		if _, err := tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET slot_type='routine', audit_reason='routine', trigger_ai_id=NULL WHERE artist_id=?`, artistID); err != nil {
			return err
		}
	}
	return nil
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
