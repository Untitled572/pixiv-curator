package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

// LibraryCleanupReview returns the persisted current batch without advancing it.
// When the batch is already initialized and all active rows have persisted
// samples, it serves from the read-only pool without waiting on the writer.
func (s *Store) LibraryCleanupReview(ctx context.Context) (int64, []domain.LibraryCleanupItem, []string, error) {
	if round, items, kept, ok, err := s.readInitializedCleanupReview(ctx); err != nil {
		return 0, nil, nil, err
	} else if ok {
		return round, items, kept, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	defer tx.Rollback()
	var round int64
	var initialized bool
	if err = tx.QueryRowContext(ctx, `SELECT round,initialized FROM library_cleanup_state WHERE id=1`).Scan(&round, &initialized); err != nil {
		return 0, nil, nil, err
	}
	if !initialized {
		if err = fillCleanupBatch(ctx, tx, round); err != nil {
			return 0, nil, nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_state SET initialized=1 WHERE id=1`); err != nil {
			return 0, nil, nil, err
		}
	}
	items, kept, err := cleanupItems(ctx, tx, round)
	if err != nil {
		return 0, nil, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, nil, err
	}
	return round, items, kept, nil
}

func (s *Store) readInitializedCleanupReview(ctx context.Context) (int64, []domain.LibraryCleanupItem, []string, bool, error) {
	tx, err := s.adminReadDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, nil, nil, false, err
	}
	defer tx.Rollback()
	var round int64
	var initialized bool
	if err = tx.QueryRowContext(ctx, `SELECT round,initialized FROM library_cleanup_state WHERE id=1`).Scan(&round, &initialized); err != nil {
		return 0, nil, nil, false, err
	}
	if !initialized {
		return 0, nil, nil, false, nil
	}
	var missingSamples int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT 1 FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id
	 WHERE a.review_status='approved' AND a.collection_enabled=1 AND b.samples_json IS NULL
	)`).Scan(&missingSamples); err != nil {
		return 0, nil, nil, false, err
	}
	if missingSamples != 0 {
		return 0, nil, nil, false, nil
	}
	items, kept, err := cleanupItems(ctx, tx, round)
	if err != nil {
		return 0, nil, nil, false, err
	}
	return round, items, kept, true, tx.Commit()
}

func cleanupItems(ctx context.Context, tx *sql.Tx, round int64) ([]domain.LibraryCleanupItem, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.name,a.account,a.avatar_url,a.review_status,a.collection_enabled,a.remote_followed,b.kept,b.trimmed,b.slot_type,b.audit_reason,b.trigger_ai_id,b.samples_json FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id WHERE a.review_status='approved' AND a.collection_enabled=1 ORDER BY b.position`)
	if err != nil {
		return nil, nil, err
	}
	items := []domain.LibraryCleanupItem{}
	kept := []string{}
	triggers := map[int64]sql.NullInt64{}
	savedSamples := map[int64][]byte{}
	for rows.Next() {
		var item domain.LibraryCleanupItem
		var isKept bool
		var trigger sql.NullInt64
		var saved []byte
		if err = rows.Scan(&item.Artist.ID, &item.Artist.Name, &item.Artist.Account, &item.Artist.AvatarURL, &item.Artist.ReviewStatus, &item.Artist.CollectionEnabled, &item.Artist.RemoteFollowed, &isKept, &item.Trimmed, &item.SlotType, &item.AuditReason, &trigger, &saved); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if isKept {
			kept = append(kept, fmt.Sprint(item.Artist.ID))
		}
		triggers[item.Artist.ID] = trigger
		savedSamples[item.Artist.ID] = saved
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	if len(items) == 0 {
		return items, kept, nil
	}
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	for i := range items {
		item := &items[i]
		where, args, e := selectionWhere(rules, item.Artist.ID, "", nil)
		if e != nil {
			return nil, nil, e
		}
		item.Summary, err = libraryArtistSummary(ctx, tx, item.Artist.ID, where, args)
		if err != nil {
			return nil, nil, err
		}
		item.SampleIllustIDs = []string{}
		item.Samples = []domain.LibraryCleanupSample{}
		if saved := savedSamples[item.Artist.ID]; saved != nil {
			item.Samples, err = cleanupSavedSamples(ctx, tx, saved)
			if err != nil {
				return nil, nil, err
			}
			if err = markOldWindowSamples(ctx, tx, item.Artist.ID, item.Samples); err != nil {
				return nil, nil, err
			}
			for _, sample := range item.Samples {
				item.SampleIllustIDs = append(item.SampleIllustIDs, sample.IllustID)
			}
			continue
		}
		item.Samples, err = buildCleanupArtistSamples(ctx, tx, item.Artist.ID, round, item.AuditReason, triggers[item.Artist.ID], where, args)
		if err != nil {
			return nil, nil, err
		}
		for _, sample := range item.Samples {
			item.SampleIllustIDs = append(item.SampleIllustIDs, sample.IllustID)
		}
		saved, err := json.Marshal(item.Samples)
		if err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE library_cleanup_batch SET samples_json=? WHERE artist_id=?`, string(saved), item.Artist.ID); err != nil {
			return nil, nil, err
		}
		if err = markOldWindowSamples(ctx, tx, item.Artist.ID, item.Samples); err != nil {
			return nil, nil, err
		}
	}
	return items, kept, nil
}

func buildCleanupArtistSamples(ctx context.Context, tx *sql.Tx, artistID, round int64, auditReason string, trigger sql.NullInt64, where string, args []any) ([]domain.LibraryCleanupSample, error) {
	samples := []domain.LibraryCleanupSample{}
	seen := map[string]bool{}
	oldSamples, err := cleanupOldArtworkSamples(ctx, tx, artistID, cleanupOldSampleCount, nil)
	if err != nil {
		return nil, err
	}
	reservedOld := make(map[string]bool, len(oldSamples))
	for _, sample := range oldSamples {
		reservedOld[sample.IllustID] = true
	}
	mainLimit := cleanupSampleLimit - len(oldSamples)
	isMultiPageReason := cleanupMultiPageReason(auditReason)
	if isMultiPageReason {
		samples, err = cleanupMultiPageSamples(ctx, tx, artistID, round, auditReason, 3)
		if err != nil {
			return nil, err
		}
		for _, sample := range samples {
			seen[sample.IllustID] = true
		}
	}
	prefix := len(samples)
	add := func(id string, page int, reason string) {
		if len(samples) >= mainLimit || seen[id] {
			return
		}
		seen[id] = true
		samples = append(samples, domain.LibraryCleanupSample{IllustID: id, PageIndex: page, Reason: reason})
	}
	if trigger.Valid {
		var id string
		err = tx.QueryRowContext(ctx, `SELECT CAST(w.id AS TEXT) FROM artworks w JOIN image_pages p ON p.illust_id=w.id AND p.page_index=0 AND p.media_state='indexed' WHERE w.id=? AND w.visible=1`, trigger.Int64).Scan(&id)
		if err == nil {
			add(id, 0, "ai")
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	// Prefer the exact disliked page; one sample per work.
	rows, err := tx.QueryContext(ctx, `SELECT CAST(w.id AS TEXT), f.page_index, w.page_count,
  (SELECT json_group_array(p2.page_index ORDER BY p2.page_index)
   FROM image_pages p2 WHERE p2.illust_id=w.id AND p2.media_state='indexed' AND p2.page_index<w.page_count)
 FROM artworks w
 JOIN image_feedback f ON f.illust_id=w.id AND f.value='dislike'
 JOIN image_pages p ON p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed'
 WHERE w.artist_id=? AND w.visible=1
 ORDER BY f.updated_at DESC,w.id DESC`, artistID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var page, pageCount int
		var rawPages []byte
		if err = rows.Scan(&id, &page, &pageCount, &rawPages); err != nil {
			rows.Close()
			return nil, err
		}
		if len(samples)-prefix < 2 && len(samples) < mainLimit && !seen[id] {
			seen[id] = true
			sample := domain.LibraryCleanupSample{IllustID: id, PageIndex: page, Reason: "dislike"}
			var indices []int
			if len(rawPages) > 0 && json.Unmarshal(rawPages, &indices) == nil && pageCount > 1 && len(indices) > 1 {
				sample.PageCount = pageCount
				sample.PageIndices = indices
			}
			samples = append(samples, sample)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(samples)-prefix < 2 && (len(samples) == prefix || samples[prefix].Reason != "ai") {
		rows, err = tx.QueryContext(ctx, `SELECT CAST(w.id AS TEXT) FROM artworks w JOIN image_pages p ON p.illust_id=w.id AND p.page_index=0 AND p.media_state='indexed' WHERE w.artist_id=? AND w.visible=1 AND w.ai_status='ai' AND w.published_at>=? ORDER BY w.published_at DESC,w.id DESC`, artistID, time.Now().Add(-30*24*time.Hour).UnixMilli())
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[id] {
				add(id, 0, "ai")
				break
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if !isMultiPageReason {
		extra, err := cleanupMultiPageSamples(ctx, tx, artistID, round, cleanupPageRatioReason, 6)
		if err != nil {
			return nil, err
		}
		added := 0
		for _, sample := range extra {
			if added >= 2 || len(samples) >= mainLimit {
				break
			}
			if seen[sample.IllustID] {
				continue
			}
			seen[sample.IllustID] = true
			samples = append(samples, sample)
			added++
		}
	}
	risk := len(samples) - prefix
	recentLimit := min(4, max(0, (mainLimit+1-prefix-risk)/2))
	rows, err = tx.QueryContext(ctx, `SELECT CAST(w.id AS TEXT) FROM artworks w JOIN image_pages p ON p.illust_id=w.id AND p.page_index=0 AND p.media_state='indexed' WHERE w.artist_id=? AND w.visible=1 ORDER BY COALESCE(w.published_at,0) DESC,w.id DESC,CASE WHEN w.kind='illust' THEN 0 ELSE 1 END LIMIT 12`, artistID)
	if err != nil {
		return nil, err
	}
	recent := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		recent = append(recent, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, id := range recent {
		if len(samples) >= prefix+risk+recentLimit {
			break
		}
		if reservedOld[id] {
			continue
		}
		add(id, 0, "")
	}
	historicalArgs := append([]any{artistID}, args...)
	rows, err = tx.QueryContext(ctx, `SELECT CAST(w.id AS TEXT) FROM artworks w JOIN image_pages preview ON preview.illust_id=w.id AND preview.page_index=0 AND preview.media_state='indexed' WHERE w.artist_id=? AND w.visible=1 ORDER BY CASE WHEN w.kind='illust' AND EXISTS (SELECT 1 FROM artists ar JOIN artworks a ON a.artist_id=ar.id JOIN image_pages p ON p.illust_id=a.id WHERE `+where+` AND a.id=w.id) THEN 0 ELSE 1 END,COALESCE(w.bookmarks,0) DESC,w.id DESC LIMIT 12`, historicalArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		if reservedOld[id] {
			continue
		}
		add(id, 0, "")
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	oldAdded := 0
	for _, sample := range oldSamples {
		if len(samples) >= cleanupSampleLimit || seen[sample.IllustID] {
			continue
		}
		seen[sample.IllustID] = true
		samples = append(samples, sample)
		oldAdded++
	}
	if oldAdded < cleanupOldSampleCount && len(samples) < cleanupSampleLimit {
		moreOld, err := cleanupOldArtworkSamples(ctx, tx, artistID, min(cleanupOldSampleCount-oldAdded, cleanupSampleLimit-len(samples)), seen)
		if err != nil {
			return nil, err
		}
		for _, sample := range moreOld {
			seen[sample.IllustID] = true
			samples = append(samples, sample)
		}
	}
	return samples, nil
}

func cleanupSavedSamples(ctx context.Context, tx *sql.Tx, saved []byte) ([]domain.LibraryCleanupSample, error) {
	var samples []domain.LibraryCleanupSample
	if err := json.Unmarshal(saved, &samples); err != nil {
		return nil, err
	}
	available := samples[:0]
	for _, sample := range samples {
		wantAllPages := sample.PageCount > 0 || sample.Reason == "dislike"
		var pageCount int
		var pages []byte
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(w.page_count),0), COALESCE(json_group_array(p.page_index ORDER BY p.page_index),'[]')
 FROM artworks w JOIN image_pages p ON p.illust_id=w.id AND p.media_state='indexed'
 WHERE w.id=? AND w.visible=1 AND p.page_index<w.page_count AND (? OR p.page_index IN (0,?))`,
			sample.IllustID, wantAllPages, sample.PageIndex).Scan(&pageCount, &pages)
		if err != nil {
			return nil, err
		}
		var indices []int
		if err := json.Unmarshal(pages, &indices); err != nil {
			return nil, err
		}
		if len(indices) == 0 {
			continue
		}
		if sample.Reason == "dislike" {
			hasExact := false
			for _, idx := range indices {
				if idx == sample.PageIndex {
					hasExact = true
					break
				}
			}
			if !hasExact {
				sample.PageIndex = indices[0]
				sample.Reason = ""
			}
			if pageCount > 1 && len(indices) > 1 {
				sample.PageCount = pageCount
				sample.PageIndices = indices
			} else {
				sample.PageCount = 0
				sample.PageIndices = nil
			}
			available = append(available, sample)
			continue
		}
		if sample.PageCount > 0 {
			sample.PageIndices = indices
		}
		// Multi-page previews show their last retained page. Ordinary samples keep
		// the exact page when available, falling back to the first page.
		page := indices[len(indices)-1]
		if sample.PageCount == 0 && page != sample.PageIndex {
			sample.Reason = ""
		}
		sample.PageIndex = page
		available = append(available, sample)
	}
	return available, nil
}

const (
	cleanupSampleLimit    = 9
	cleanupOldSampleCount = 3
)

func markOldWindowSamples(ctx context.Context, tx *sql.Tx, artistID int64, samples []domain.LibraryCleanupSample) error {
	if len(samples) == 0 {
		return nil
	}
	oldSet, err := cleanupOldArtworkWindowSet(ctx, tx, artistID)
	if err != nil {
		return err
	}
	for i := range samples {
		samples[i].InOldWindow = oldSet[samples[i].IllustID]
	}
	return nil
}

func cleanupOldArtworkWindowSet(ctx context.Context, tx *sql.Tx, artistID int64) (map[string]bool, error) {
	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)`, artistID).Scan(&total); err != nil {
		return nil, err
	}
	if total < 2 {
		return nil, nil
	}
	keep := max(int64(1), (total*9)/10)
	rows, err := tx.QueryContext(ctx, `WITH ranked AS (
 SELECT w.id,
  row_number() OVER (ORDER BY COALESCE(w.published_at,0) DESC, w.id DESC) AS rn
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)
)
SELECT CAST(r.id AS TEXT)
FROM ranked r
WHERE r.rn>?`, artistID, keep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := make(map[string]bool, max(0, int(total-keep)))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = true
	}
	return set, rows.Err()
}

func cleanupOldArtworkSamples(ctx context.Context, tx *sql.Tx, artistID int64, maxCount int, exclude map[string]bool) ([]domain.LibraryCleanupSample, error) {
	if maxCount <= 0 {
		return nil, nil
	}
	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)`, artistID).Scan(&total); err != nil {
		return nil, err
	}
	if total < 2 {
		return nil, nil
	}
	keep := max(int64(1), (total*9)/10)
	rows, err := tx.QueryContext(ctx, `WITH ranked AS (
 SELECT w.id,
  row_number() OVER (ORDER BY COALESCE(w.published_at,0) DESC, w.id DESC) AS rn
 FROM artworks w
 WHERE w.artist_id=? AND w.kind<>'manga' AND w.visible=1
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id)
)
SELECT CAST(r.id AS TEXT)
FROM ranked r
JOIN image_pages p ON p.illust_id=r.id AND p.page_index=0 AND p.media_state='indexed'
WHERE r.rn>?`, artistID, keep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, max(0, int(total-keep)))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if exclude[id] {
			continue
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	n := min(maxCount, len(ids))
	out := make([]domain.LibraryCleanupSample, 0, n)
	for _, id := range ids[:n] {
		out = append(out, domain.LibraryCleanupSample{IllustID: id, PageIndex: 0, Reason: "old"})
	}
	return out, nil
}

func cleanupMultiPageSamples(ctx context.Context, tx *sql.Tx, artistID, round int64, reason string, maxCount int) ([]domain.LibraryCleanupSample, error) {
	workFilter := `w.page_count IN (2,3)`
	args := []any{artistID}
	limit := 30
	if reason == cleanupPageRatioReason {
		workFilter = `w.id IN (
 SELECT id FROM artworks WHERE artist_id=? AND visible=1 AND kind='illust'
   AND metadata_state='complete' AND page_count>0
 ORDER BY published_at DESC,id DESC LIMIT 100)`
		args = append(args, artistID)
		limit = 100
	}
	args = append(args, limit)
	rows, err := tx.QueryContext(ctx, `SELECT CAST(w.id AS TEXT),w.page_count,
  (SELECT json_group_array(p.page_index ORDER BY p.page_index)
   FROM image_pages p WHERE p.illust_id=w.id AND p.media_state='indexed' AND p.page_index<w.page_count)
 FROM artworks w INDEXED BY artworks_artist
 WHERE w.artist_id=? AND w.visible=1 AND w.kind='illust' AND w.metadata_state='complete'
   AND `+workFilter+`
   AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=w.id AND p.media_state='indexed'
      AND p.page_index<w.page_count LIMIT 1 OFFSET 1)
 ORDER BY w.published_at DESC,w.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	samples := make([]domain.LibraryCleanupSample, 0, 30)
	for rows.Next() {
		var sample domain.LibraryCleanupSample
		var pages []byte
		if err := rows.Scan(&sample.IllustID, &sample.PageCount, &pages); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(pages, &sample.PageIndices); err != nil {
			return nil, err
		}
		sample.PageIndex = sample.PageIndices[len(sample.PageIndices)-1]
		samples = append(samples, sample)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewPCG(uint64(round), uint64(artistID)))
	rng.Shuffle(len(samples), func(i, j int) { samples[i], samples[j] = samples[j], samples[i] })
	return samples[:min(maxCount, len(samples))], nil
}

// NextLibraryCleanup advances only from the caller's current round.
func (s *Store) NextLibraryCleanup(ctx context.Context, expected int64) (int64, []domain.LibraryCleanupItem, []string, error) {
	if expected <= 0 {
		return 0, nil, nil, domain.ErrInvalid
	}
	prefetched := s.takeCleanupPrefetch(expected)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	defer tx.Rollback()
	var round int64
	var initialized bool
	if err = tx.QueryRowContext(ctx, `SELECT round,initialized FROM library_cleanup_state WHERE id=1`).Scan(&round, &initialized); err != nil {
		return 0, nil, nil, err
	}
	if !initialized || round != expected {
		return 0, nil, nil, domain.ErrConflict
	}
	// Persist only the single immediately preceding batch for "back to previous".
	if _, err = tx.ExecContext(ctx, `DELETE FROM library_cleanup_prev`); err != nil {
		return 0, nil, nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO library_cleanup_prev(artist_id,position,kept,trimmed,slot_type,audit_reason,trigger_ai_id,samples_json)
 SELECT artist_id,position,kept,trimmed,slot_type,audit_reason,trigger_ai_id,samples_json FROM library_cleanup_batch`); err != nil {
		return 0, nil, nil, err
	}
	if err = coolCleanupBatch(ctx, tx, round); err != nil {
		return 0, nil, nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM library_cleanup_batch`); err != nil {
		return 0, nil, nil, err
	}
	prevRound := round
	round++
	if _, err = tx.ExecContext(ctx, `UPDATE library_cleanup_state SET round=?,prev_round=? WHERE id=1`, round, prevRound); err != nil {
		return 0, nil, nil, err
	}
	usedPrefetch, err := applyPrefetchedCleanupBatch(ctx, tx, round, prefetched)
	if err != nil {
		return 0, nil, nil, err
	}
	if !usedPrefetch {
		if err = fillCleanupBatch(ctx, tx, round); err != nil {
			return 0, nil, nil, err
		}
	}
	items, kept, err := cleanupItems(ctx, tx, round)
	if err != nil {
		return 0, nil, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, nil, err
	}
	return round, items, kept, nil
}

// KeepLibraryCleanupArtist records an explicit decision for the current batch
// or the stored previous batch.
func (s *Store) KeepLibraryCleanupArtist(ctx context.Context, id, expected int64) error {
	if id <= 0 || expected <= 0 {
		return domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var round, prevRound int64
	if err = tx.QueryRowContext(ctx, `SELECT round,prev_round FROM library_cleanup_state WHERE id=1 AND initialized=1`).Scan(&round, &prevRound); err == sql.ErrNoRows {
		return domain.ErrConflict
	} else if err != nil {
		return err
	}
	table := ""
	switch expected {
	case round:
		table = "library_cleanup_batch"
	case prevRound:
		if prevRound > 0 {
			table = "library_cleanup_prev"
		}
	}
	if table == "" {
		return domain.ErrConflict
	}
	r, err := tx.ExecContext(ctx, `UPDATE `+table+` SET kept=1 WHERE artist_id=? AND EXISTS(SELECT 1 FROM artists WHERE id=? AND review_status='approved' AND collection_enabled=1)`, id, id)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return domain.ErrConflict
	}
	if err = startCleanupCooldown(ctx, tx, id, expected, true); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveLibraryArtist pauses collection and removes local artwork metadata.
func (s *Store) RemoveLibraryArtist(ctx context.Context, id int64) error {
	if id <= 0 {
		return domain.ErrInvalid
	}
	return s.SetCollection(ctx, id, false)
}

func (s *Store) LibraryArtistSummary(ctx context.Context, id int64) (domain.LibraryCleanupSummary, error) {
	var summary domain.LibraryCleanupSummary
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return summary, err
	}
	defer tx.Rollback()
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM artists WHERE id=?)", id).Scan(&exists); err != nil {
		return summary, err
	}
	if !exists {
		return summary, domain.ErrNotFound
	}
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return summary, err
	}
	where, args, err := selectionWhere(rules, id, "", nil)
	if err != nil {
		return summary, err
	}
	summary, err = libraryArtistSummary(ctx, tx, id, where, args)
	if err != nil {
		return summary, err
	}
	return summary, tx.Commit()
}

func libraryArtistSummary(ctx context.Context, tx *sql.Tx, id int64, where string, args []any) (domain.LibraryCleanupSummary, error) {
	var summary domain.LibraryCleanupSummary
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(rating IN ('r18','r18g')),0),COALESCE(SUM(rating<>'unknown'),0),COALESCE(SUM(ai_status='ai'),0),COALESCE(SUM(ai_status<>'unknown'),0),COALESCE(MAX(published_at),0),(EXISTS(SELECT 1 FROM artists WHERE id=? AND trimmed_at IS NOT NULL) OR EXISTS(SELECT 1 FROM artworks WHERE artist_id=? AND kind<>'manga' AND retained_page_indices IS NOT NULL)) FROM artworks WHERE artist_id=? AND visible=1`, id, id, id).Scan(&summary.Artworks, &summary.R18, &summary.KnownRating, &summary.AI, &summary.KnownAI, &summary.LatestPublished, &summary.PagesTrimmed)
	if err != nil {
		return summary, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM image_pages p JOIN artworks w ON w.id=p.illust_id WHERE w.artist_id=? AND w.visible=1 AND p.media_state='indexed'`, id).Scan(&summary.Pages)
	if err != nil {
		return summary, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(f.value='like'),0),COALESCE(SUM(f.value='dislike'),0) FROM image_feedback f JOIN artworks w ON w.id=f.illust_id WHERE w.artist_id=? AND w.visible=1 AND w.kind<>'manga' AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed')`, id).Scan(&summary.Likes, &summary.Dislikes)
	if err != nil {
		return summary, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM artists ar JOIN artworks a INDEXED BY artworks_artist ON a.artist_id=ar.id JOIN image_pages p ON p.illust_id=a.id WHERE `+where, args...).Scan(&summary.EligiblePages)
	if err != nil {
		return summary, err
	}
	return summary, nil
}
