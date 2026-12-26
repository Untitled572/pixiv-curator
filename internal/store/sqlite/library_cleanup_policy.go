package sqlite

import (
	"context"
	"database/sql"
	"math"
	rand "math/rand/v2"
	"slices"
	"time"
)

const (
	cleanupShortWorkReason = "mostly_two_three_pages"
	cleanupPageRatioReason = "excess_page_ratio"
)

func cleanupMultiPageReason(reason string) bool {
	return reason == cleanupShortWorkReason || reason == cleanupPageRatioReason
}

type cleanupCandidate struct {
	id       int64
	priority bool
	reason   string
	weight   float64
	last     int64
	aiID     sql.NullInt64
	pending  bool
}

type selectedCleanupSlot struct {
	artistID    int64
	position    int
	slotType    string
	auditReason string
	triggerAIID sql.NullInt64
}

func fillCleanupBatch(ctx context.Context, tx *sql.Tx, round int64) error {
	now := time.Now().UnixMilli()
	// Record initial enable time once so pending wakeups have a baseline without
	// delaying ready new artists behind a multi-day grace period.
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO library_cleanup_skip(artist_id,until_round,started_at,min_at,max_at) SELECT id,0,cleanup_enabled_at,cleanup_enabled_at,cleanup_enabled_at FROM artists WHERE review_status='approved' AND collection_enabled=1 AND cleanup_enabled_at IS NOT NULL`)
	if err != nil {
		return err
	}
	// Clear latched wakeups that are no longer valid (including legacy new_ai marks).
	_, err = tx.ExecContext(ctx, `UPDATE library_cleanup_skip SET pending_reason='', pending_ai_id=NULL
 WHERE pending_reason='new_ai' OR (
   started_at IS NOT NULL AND pending_reason='new_dislikes'
   AND (SELECT COUNT(*) FROM image_feedback f JOIN artworks w ON w.id=f.illust_id WHERE w.artist_id=library_cleanup_skip.artist_id AND w.visible=1 AND w.kind<>'manga' AND f.value='dislike' AND f.updated_at>library_cleanup_skip.started_at AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed'))<2
 )`)
	if err != nil {
		return err
	}
	// Latch new dislike evidence until the artist actually enters a batch.
	// New AI works do not interrupt cooldown.
	_, err = tx.ExecContext(ctx, `UPDATE library_cleanup_skip SET pending_reason='new_dislikes', pending_ai_id=NULL
 WHERE started_at IS NOT NULL AND pending_reason=''
   AND (SELECT COUNT(*) FROM image_feedback f JOIN artworks w ON w.id=f.illust_id WHERE w.artist_id=library_cleanup_skip.artist_id AND w.visible=1 AND w.kind<>'manga' AND f.value='dislike' AND f.updated_at>library_cleanup_skip.started_at AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed'))>=2`)
	if err != nil {
		return err
	}
	picked, err := selectCleanupBatchCandidates(ctx, tx, round, now, nil)
	if err != nil {
		return err
	}
	for _, slot := range picked {
		_, err = tx.ExecContext(ctx, `INSERT INTO library_cleanup_batch(artist_id,position,slot_type,audit_reason,trigger_ai_id) VALUES(?,?,?,?,?)`, slot.artistID, slot.position, slot.slotType, slot.auditReason, slot.triggerAIID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO library_cleanup_skip(artist_id,until_round,last_batch_round) VALUES(?,0,?) ON CONFLICT(artist_id) DO UPDATE SET last_batch_round=excluded.last_batch_round`, slot.artistID, round)
		if err != nil {
			return err
		}
	}
	return nil
}

func selectCleanupBatchCandidates(ctx context.Context, tx *sql.Tx, round, now int64, exclude map[int64]bool) ([]selectedCleanupSlot, error) {
	day := int64((24 * time.Hour) / time.Millisecond)
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	// Include both default supply and the explicit R18 branch in the same work count.
	for _, rating := range []string{"r18", "r18g"} {
		if !slices.Contains(rules.AllowedRatings, rating) {
			rules.AllowedRatings = append(rules.AllowedRatings, rating)
		}
	}
	where, args, err := selectionWhere(rules, 0, "", nil)
	if err != nil {
		return nil, err
	}
	queryArgs := append([]any{now, round}, args...)
	cutoff := now - 30*day
	queryArgs = append(queryArgs, cutoff)
	rows, err := tx.QueryContext(ctx, `WITH candidates AS MATERIALIZED (
      SELECT ar.id,ar.cleanup_enabled_at,ar.last_synced_at,COALESCE(s.last_batch_round,0) AS last_batch_round,
        COALESCE(s.pending_reason,'') AS pending_reason,s.pending_ai_id
      FROM artists ar LEFT JOIN library_cleanup_skip s ON s.artist_id=ar.id
      WHERE ar.review_status='approved' AND ar.collection_enabled=1
        AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.dedupe_key=('artist-restore:' || ar.id) AND j.state IN ('pending','running','retry_wait','paused_auth'))
        AND (
        s.pending_reason='new_dislikes' OR
        (ar.cleanup_enabled_at IS NOT NULL AND COALESCE(s.last_batch_round,0)=0 AND COALESCE(s.until_round,0)=0) OR
        (s.started_at IS NOT NULL AND s.min_at<=?) OR
        (s.started_at IS NULL AND COALESCE(s.until_round,0)<?)
      )
    ), work_stats AS (
      SELECT a.artist_id,
        COUNT(p.illust_id) AS pages,SUM(CASE WHEN p.page_index=0 THEN 1 ELSE 0 END) AS previews,
        MAX(CASE WHEN `+where+` THEN 1 ELSE 0 END) AS qualified
      FROM candidates c CROSS JOIN artworks a INDEXED BY artworks_artist ON a.artist_id=c.id JOIN artists ar ON ar.id=c.id
      LEFT JOIN image_pages p ON p.illust_id=a.id AND p.media_state='indexed'
      WHERE a.visible=1 AND a.kind<>'manga' GROUP BY a.id
    ), artwork_stats AS (
      SELECT artist_id,COUNT(*) AS total,
        SUM(pages) AS pages,SUM(previews) AS previews,SUM(qualified) AS qualified
      FROM work_stats GROUP BY artist_id
    ), feedback_stats AS (
      SELECT w.artist_id,SUM(f.value='like') AS likes,SUM(f.value='dislike') AS dislikes,
        SUM(f.value='dislike' AND f.updated_at>=?) AS recent_dislikes
      FROM image_feedback f CROSS JOIN artworks w ON f.illust_id=w.id
      WHERE w.visible=1 AND w.kind<>'manga'
        AND EXISTS(SELECT 1 FROM image_pages p WHERE p.illust_id=f.illust_id AND p.page_index=f.page_index AND p.media_state='indexed')
      GROUP BY w.artist_id
    ) SELECT c.id,c.cleanup_enabled_at,c.last_synced_at,c.last_batch_round,c.pending_reason,c.pending_ai_id,
      COALESCE(ast.total,0),COALESCE(ast.pages,0),COALESCE(ast.previews,0),COALESCE(fs.likes,0),COALESCE(fs.dislikes,0),COALESCE(fs.recent_dislikes,0),COALESCE(ast.qualified,0),
      (SELECT CASE WHEN count(*)>=10 THEN 2*sum(page_count IN (2,3))>count(*) ELSE 0 END
        FROM (SELECT w.page_count FROM artworks w INDEXED BY artworks_artist
              WHERE w.artist_id=c.id AND w.visible=1 AND w.kind='illust'
                AND w.metadata_state='complete' AND w.page_count>0
              ORDER BY w.published_at DESC,w.id DESC LIMIT 100)) AS mostly_short
      FROM candidates c LEFT JOIN artwork_stats ast ON ast.artist_id=c.id LEFT JOIN feedback_stats fs ON fs.artist_id=c.id`, queryArgs...)
	if err != nil {
		return nil, err
	}
	type base struct {
		id                                                                 int64
		enabled, synced, ai                                                sql.NullInt64
		last                                                               int64
		pending                                                            string
		total, pages, previews, likes, dislikes, recentDislikes, qualified int64
		mostlyShort                                                        bool
	}
	bases := []base{}
	for rows.Next() {
		var b base
		if err = rows.Scan(&b.id, &b.enabled, &b.synced, &b.last, &b.pending, &b.ai, &b.total, &b.pages, &b.previews, &b.likes, &b.dislikes, &b.recentDislikes, &b.qualified, &b.mostlyShort); err != nil {
			rows.Close()
			return nil, err
		}
		if exclude[b.id] {
			continue
		}
		bases = append(bases, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	candidates := []cleanupCandidate{}
	for _, b := range bases {
		total, pages, previews, likes, dislikes, recentDislikes, qualified := b.total, b.pages, b.previews, b.likes, b.dislikes, b.recentDislikes, b.qualified
		if b.enabled.Valid && !(b.synced.Valid && b.synced.Int64 >= b.enabled.Int64) && previews < 3 {
			continue
		}
		c := cleanupCandidate{id: b.id, last: b.last, weight: 1, aiID: b.ai, pending: b.pending != ""}
		if dislikes > 0 {
			c.priority = true
			c.reason = "dislikes"
			c.weight += math.Min(8, float64(dislikes)*3)
		}
		if b.mostlyShort && pages > 100 {
			c.priority = true
			c.weight += 1.5
			if c.reason == "" {
				c.reason = cleanupShortWorkReason
			}
		}
		if total > 0 && pages >= 50 && pages >= 2*total {
			c.priority = true
			if c.reason == "" {
				c.reason = cleanupPageRatioReason
				c.weight += 1.5
			}
		}
		c.weight += math.Min(4, .5*math.Log1p(float64(pages)))
		if pages >= 1000 {
			c.priority = true
			if c.reason == "" {
				c.reason = "large_catalog"
			}
		}
		if total >= 10 && float64(qualified)/float64(total) < .1 {
			c.priority = true
			c.weight += 2.5
			if c.reason == "" {
				c.reason = "low_availability"
			}
		}
		if b.enabled.Valid && now-b.enabled.Int64 >= 30*day && previews == 0 {
			c.priority = true
			c.weight += 4
			if c.reason == "" {
				c.reason = "no_preview"
			}
		}
		if b.enabled.Valid && b.last == 0 {
			c.priority = true
			c.weight += 6
			if c.reason == "" {
				c.reason = "new_artist"
			}
		}
		if b.pending != "" {
			c.priority = true
			c.reason = b.pending
			if b.pending == "new_dislikes" && dislikes <= 0 {
				c.weight += 3
			}
		}
		if likes-dislikes >= 3 && recentDislikes == 0 {
			c.weight *= .3
		}
		candidates = append(candidates, c)
	}
	// Weighted sampling without replacement: all 6 slots may be priority slots,
	// with no per-category cap; remaining slots fall back to routine artists.
	choose := func(priority bool) int {
		total := 0.0
		for _, c := range candidates {
			if (priority && c.priority) || (!priority && !c.pending) {
				if priority {
					total += c.weight
				} else {
					gap := round - c.last
					if c.last == 0 {
						gap = round
					}
					total += math.Sqrt(float64(max(int64(1), gap)))
				}
			}
		}
		if total == 0 {
			return -1
		}
		pick := rand.Float64() * total
		for i, c := range candidates {
			if (priority && !c.priority) || (!priority && c.pending) {
				continue
			}
			w := c.weight
			if !priority {
				gap := round - c.last
				if c.last == 0 {
					gap = round
				}
				w = math.Sqrt(float64(max(int64(1), gap)))
			}
			pick -= w
			if pick <= 0 {
				return i
			}
		}
		return -1
	}
	picked := make([]selectedCleanupSlot, 0, 6)
	for pos := 1; pos <= 6; pos++ {
		priority := true
		idx := choose(true)
		if idx < 0 {
			priority = false
			idx = choose(false)
		}
		if idx < 0 {
			break
		}
		c := candidates[idx]
		candidates = append(candidates[:idx], candidates[idx+1:]...)
		slot := "routine"
		reason := "routine"
		if priority {
			slot = "priority"
			reason = c.reason
		}
		picked = append(picked, selectedCleanupSlot{
			artistID:    c.id,
			position:    pos,
			slotType:    slot,
			auditReason: reason,
			triggerAIID: c.aiID,
		})
	}
	return picked, nil
}
func cleanupCooldownDays(activeArtists int64, kept bool) int64 {
	if kept {
		return max(int64(21), min(int64(90), activeArtists/18))
	}
	return max(int64(7), min(int64(30), activeArtists/45))
}

func startCleanupCooldown(ctx context.Context, tx *sql.Tx, id, round int64, kept bool) error {
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM artists WHERE review_status='approved' AND collection_enabled=1`).Scan(&count); err != nil {
		return err
	}
	baseDays := cleanupCooldownDays(count, kept)
	now := time.Now().UnixMilli()
	day := float64((24 * time.Hour) / time.Millisecond)
	jitter := 0.85 + rand.Float64()*0.30
	untilAt := now + int64(math.Round(float64(baseDays)*day*jitter))
	_, err := tx.ExecContext(ctx, `INSERT INTO library_cleanup_skip(artist_id,until_round,started_at,min_at,max_at,last_batch_round,pending_reason,pending_ai_id) VALUES(?,0,?,?,?,?, '',NULL) ON CONFLICT(artist_id) DO UPDATE SET until_round=0,started_at=excluded.started_at,min_at=excluded.min_at,max_at=excluded.max_at,pending_reason='',pending_ai_id=NULL`, id, now, untilAt, untilAt, round)
	return err
}
func coolCleanupBatch(ctx context.Context, tx *sql.Tx, round int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT b.artist_id, (b.trimmed=1 OR a.trimmed_at IS NOT NULL) FROM library_cleanup_batch b JOIN artists a ON a.id=b.artist_id WHERE b.kept=0 AND a.review_status='approved' AND a.collection_enabled=1`)
	if err != nil {
		return err
	}
	type batchCooldown struct {
		id       int64
		longCool bool
	}
	items := []batchCooldown{}
	for rows.Next() {
		var item batchCooldown
		if err = rows.Scan(&item.id, &item.longCool); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		if err = startCleanupCooldown(ctx, tx, item.id, round, item.longCool); err != nil {
			return err
		}
	}
	return nil
}
