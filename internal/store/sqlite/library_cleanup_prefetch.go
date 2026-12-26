package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type prefetchedCleanupEntry struct {
	artistID    int64
	position    int
	slotType    string
	auditReason string
	triggerAIID sql.NullInt64
	samplesJSON string
}

type cleanupNextPrefetch struct {
	forRound int64
	builtAt  time.Time
	entries  []prefetchedCleanupEntry
}

const cleanupPrefetchTTL = 5 * time.Minute

func (s *Store) stopCleanupPrefetch() {
	s.cleanupPrefetchMu.Lock()
	cancel := s.cleanupPrefetchCancel
	s.cleanupPrefetchCancel = nil
	s.cleanupPrefetchRunning = false
	s.cleanupPrefetch = nil
	s.cleanupPrefetchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.cleanupPrefetchWG.Wait()
}

func (s *Store) invalidateCleanupPrefetch() {
	s.cleanupPrefetchMu.Lock()
	cancel := s.cleanupPrefetchCancel
	s.cleanupPrefetchCancel = nil
	s.cleanupPrefetchRunning = false
	s.cleanupPrefetch = nil
	s.cleanupPrefetchMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Store) takeCleanupPrefetch(forRound int64) *cleanupNextPrefetch {
	s.cleanupPrefetchMu.Lock()
	defer s.cleanupPrefetchMu.Unlock()
	if s.cleanupPrefetch == nil || s.cleanupPrefetch.forRound != forRound {
		return nil
	}
	if time.Since(s.cleanupPrefetch.builtAt) > cleanupPrefetchTTL {
		s.cleanupPrefetch = nil
		return nil
	}
	got := s.cleanupPrefetch
	s.cleanupPrefetch = nil
	return got
}

// TriggerLibraryCleanupPrefetch asynchronously precomputes the next cleanup
// batch and its 9-sample previews on the read-only pool so clicking "Next"
// switches immediately without scanning the full catalog on the request path.
func (s *Store) TriggerLibraryCleanupPrefetch(forRound int64) {
	if forRound <= 0 || s.adminReadDB == nil {
		return
	}
	s.cleanupPrefetchMu.Lock()
	if s.cleanupPrefetch != nil && s.cleanupPrefetch.forRound == forRound && time.Since(s.cleanupPrefetch.builtAt) <= cleanupPrefetchTTL {
		s.cleanupPrefetchMu.Unlock()
		return
	}
	if s.cleanupPrefetchRunning && s.cleanupPrefetchForRound == forRound {
		s.cleanupPrefetchMu.Unlock()
		return
	}
	prevCancel := s.cleanupPrefetchCancel
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	s.cleanupPrefetchCancel = cancel
	s.cleanupPrefetchForRound = forRound
	s.cleanupPrefetchRunning = true
	s.cleanupPrefetchWG.Add(1)
	s.cleanupPrefetchMu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	go func() {
		defer s.cleanupPrefetchWG.Done()
		defer cancel()
		entries, err := s.computeCleanupPrefetch(ctx, forRound)
		s.cleanupPrefetchMu.Lock()
		defer s.cleanupPrefetchMu.Unlock()
		if s.cleanupPrefetchForRound == forRound {
			s.cleanupPrefetchRunning = false
			if err == nil && ctx.Err() == nil {
				s.cleanupPrefetch = &cleanupNextPrefetch{
					forRound: forRound,
					builtAt:  time.Now(),
					entries:  entries,
				}
			}
		}
	}()
}

func (s *Store) computeCleanupPrefetch(ctx context.Context, forRound int64) ([]prefetchedCleanupEntry, error) {
	tx, err := s.adminReadDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var round int64
	var initialized bool
	if err = tx.QueryRowContext(ctx, `SELECT round,initialized FROM library_cleanup_state WHERE id=1`).Scan(&round, &initialized); err != nil {
		return nil, err
	}
	if !initialized || round != forRound {
		return nil, domain.ErrConflict
	}

	exclude := map[int64]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT artist_id FROM library_cleanup_batch`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		exclude[id] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	nextRound := forRound + 1
	picked, err := selectCleanupBatchCandidates(ctx, tx, nextRound, time.Now().UnixMilli(), exclude)
	if err != nil {
		return nil, err
	}
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	entries := make([]prefetchedCleanupEntry, 0, len(picked))
	for _, slot := range picked {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		where, args, err := selectionWhere(rules, slot.artistID, "", nil)
		if err != nil {
			return nil, err
		}
		samples, err := buildCleanupArtistSamples(ctx, tx, slot.artistID, nextRound, slot.auditReason, slot.triggerAIID, where, args)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(samples)
		if err != nil {
			return nil, err
		}
		entries = append(entries, prefetchedCleanupEntry{
			artistID:    slot.artistID,
			position:    slot.position,
			slotType:    slot.slotType,
			auditReason: slot.auditReason,
			triggerAIID: slot.triggerAIID,
			samplesJSON: string(encoded),
		})
	}
	return entries, tx.Commit()
}

func applyPrefetchedCleanupBatch(ctx context.Context, tx *sql.Tx, round int64, prefetched *cleanupNextPrefetch) (bool, error) {
	if prefetched == nil {
		return false, nil
	}
	// If the prefetched batch is empty, confirm no new candidates appeared in the meantime.
	if len(prefetched.entries) == 0 {
		return false, nil
	}
	now := time.Now().UnixMilli()
	valid := make([]prefetchedCleanupEntry, 0, len(prefetched.entries))
	for _, e := range prefetched.entries {
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM artists ar LEFT JOIN library_cleanup_skip s ON s.artist_id=ar.id
 WHERE ar.id=? AND ar.review_status='approved' AND ar.collection_enabled=1
   AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.dedupe_key=('artist-restore:' || ar.id) AND j.state IN ('pending','running','retry_wait','paused_auth'))
   AND (
   s.pending_reason='new_dislikes' OR
   (ar.cleanup_enabled_at IS NOT NULL AND COALESCE(s.last_batch_round,0)=0 AND COALESCE(s.until_round,0)=0) OR
   (s.started_at IS NOT NULL AND s.min_at<=?) OR
   (s.started_at IS NULL AND COALESCE(s.until_round,0)<?)
 ))`, e.artistID, now, round).Scan(&ok)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		valid = append(valid, e)
	}
	for i, e := range valid {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_cleanup_batch(artist_id,position,slot_type,audit_reason,trigger_ai_id,samples_json) VALUES(?,?,?,?,?,?)`,
			e.artistID, i+1, e.slotType, e.auditReason, e.triggerAIID, e.samplesJSON); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_cleanup_skip(artist_id,until_round,last_batch_round) VALUES(?,0,?) ON CONFLICT(artist_id) DO UPDATE SET last_batch_round=excluded.last_batch_round`, e.artistID, round); err != nil {
			return false, err
		}
	}
	return true, nil
}

// HasPreviousLibraryCleanup reports whether a single previous cleanup batch is stored.
func (s *Store) HasPreviousLibraryCleanup(ctx context.Context) (bool, error) {
	var prevRound int64
	if err := s.adminReadDB.QueryRowContext(ctx, `SELECT prev_round FROM library_cleanup_state WHERE id=1`).Scan(&prevRound); err != nil {
		return false, err
	}
	return prevRound > 0, nil
}

// LibraryCleanupPrevious returns the stored previous cleanup batch, marking
// removed artists as empty slots and retaining kept artists with Kept=true.
func (s *Store) LibraryCleanupPrevious(ctx context.Context) (int64, []domain.LibraryCleanupItem, []string, error) {
	tx, err := s.adminReadDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, nil, nil, err
	}
	defer tx.Rollback()
	var prevRound int64
	if err = tx.QueryRowContext(ctx, `SELECT prev_round FROM library_cleanup_state WHERE id=1`).Scan(&prevRound); err != nil {
		return 0, nil, nil, err
	}
	if prevRound <= 0 {
		return 0, []domain.LibraryCleanupItem{}, []string{}, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.name,a.account,a.avatar_url,a.review_status,a.collection_enabled,a.remote_followed,p.kept,p.trimmed,p.slot_type,p.audit_reason,p.samples_json
 FROM library_cleanup_prev p
 JOIN artists a ON a.id=p.artist_id
 ORDER BY p.position`)
	if err != nil {
		return 0, nil, nil, err
	}
	items := []domain.LibraryCleanupItem{}
	kept := []string{}
	savedSamples := map[int64][]byte{}
	for rows.Next() {
		var item domain.LibraryCleanupItem
		var isKept bool
		var saved []byte
		if err = rows.Scan(&item.Artist.ID, &item.Artist.Name, &item.Artist.Account, &item.Artist.AvatarURL, &item.Artist.ReviewStatus, &item.Artist.CollectionEnabled, &item.Artist.RemoteFollowed, &isKept, &item.Trimmed, &item.SlotType, &item.AuditReason, &saved); err != nil {
			rows.Close()
			return 0, nil, nil, err
		}
		item.Kept = isKept
		if item.Artist.ReviewStatus != "approved" || !item.Artist.CollectionEnabled {
			item.Removed = true
		} else if isKept {
			kept = append(kept, fmt.Sprint(item.Artist.ID))
		}
		savedSamples[item.Artist.ID] = saved
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return 0, nil, nil, err
	}
	rows.Close()
	if len(items) == 0 {
		return prevRound, items, kept, tx.Commit()
	}
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return 0, nil, nil, err
	}
	for i := range items {
		item := &items[i]
		item.SampleIllustIDs = []string{}
		item.Samples = []domain.LibraryCleanupSample{}
		if item.Removed {
			continue
		}
		where, args, err := selectionWhere(rules, item.Artist.ID, "", nil)
		if err != nil {
			return 0, nil, nil, err
		}
		item.Summary, err = libraryArtistSummary(ctx, tx, item.Artist.ID, where, args)
		if err != nil {
			return 0, nil, nil, err
		}
		if saved := savedSamples[item.Artist.ID]; len(saved) > 0 {
			item.Samples, err = cleanupSavedSamples(ctx, tx, saved)
			if err != nil {
				return 0, nil, nil, err
			}
		} else {
			item.Samples, err = buildCleanupArtistSamples(ctx, tx, item.Artist.ID, prevRound, item.AuditReason, sql.NullInt64{}, where, args)
			if err != nil {
				return 0, nil, nil, err
			}
		}
		if err = markOldWindowSamples(ctx, tx, item.Artist.ID, item.Samples); err != nil {
			return 0, nil, nil, err
		}
		for _, sample := range item.Samples {
			item.SampleIllustIDs = append(item.SampleIllustIDs, sample.IllustID)
		}
	}
	return prevRound, items, kept, tx.Commit()
}

// UnkeepLibraryCleanupArtist reverts an explicit "keep" decision in either the
// current batch or the stored previous batch and clears its keep cooldown.
func (s *Store) UnkeepLibraryCleanupArtist(ctx context.Context, id, expected int64) error {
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
	r, err := tx.ExecContext(ctx, `UPDATE `+table+` SET kept=0 WHERE artist_id=? AND EXISTS(SELECT 1 FROM artists WHERE id=? AND review_status='approved' AND collection_enabled=1)`, id, id)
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
	if _, err = tx.ExecContext(ctx, `DELETE FROM library_cleanup_skip WHERE artist_id=?`, id); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.invalidateCleanupPrefetch()
	return nil
}
