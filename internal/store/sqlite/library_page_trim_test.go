package sqlite

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestTrimLibraryArtistPagesKeepsAllFirstPagesAndFencesResync(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedArtist(t, s, 1)
	if _, err := s.DecideArtist(ctx, 1, "approve"); err != nil {
		t.Fatal(err)
	}
	catalog := make([]domain.Artwork, 0, 10)
	for i := int64(1); i <= 10; i++ {
		published := i
		a := domain.Artwork{ID: 100 + i, ArtistID: 1, PageCount: 3, MetadataState: "complete", PublishedAt: &published, Tags: []string{"tag"}}
		for page := range a.PageCount {
			a.Pages = append(a.Pages, domain.Page{Index: page, OriginalURL: fmt.Sprintf("https://i.pximg.net/%d_p%d.jpg", a.ID, page)})
		}
		catalog = append(catalog, a)
		if err := s.UpsertArtwork(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE artists SET cleanup_enabled_at=NULL;
INSERT INTO image_feedback VALUES (101,0,'like',1);
INSERT INTO distribution_history(id,collection,illust_id,page_index,selected_at,request_id)
SELECT printf('trim/%d/%d',illust_id,page_index),'preferred',illust_id,page_index,1,'trim' FROM image_pages`); err != nil {
		t.Fatal(err)
	}
	round, batch, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(batch) != 1 {
		t.Fatalf("round=%d batch size=%d err=%v", round, len(batch), err)
	}
	if _, _, err = s.TrimLibraryArtistPages(ctx, 1, round+1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale round: %v", err)
	}
	before, after, err := s.TrimLibraryArtistPages(ctx, 1, round)
	if before != 30 || after != 22 || err != nil {
		t.Fatalf("before=%d after=%d err=%v", before, after, err)
	}
	before, after, err = s.TrimLibraryArtistPages(ctx, 1, round)
	if before != 22 || after != 16 || err != nil {
		t.Fatalf("second trim: before=%d after=%d err=%v", before, after, err)
	}
	before, after, err = s.TrimLibraryArtistPages(ctx, 1, round)
	if before != 16 || after != 12 || err != nil {
		t.Fatalf("third trim: before=%d after=%d err=%v", before, after, err)
	}
	before, after, err = s.TrimLibraryArtistPages(ctx, 1, round)
	if before != 12 || after != 10 || err != nil {
		t.Fatalf("fourth trim: before=%d after=%d err=%v", before, after, err)
	}
	before, after, err = s.TrimLibraryArtistPages(ctx, 1, round)
	if before != 10 || after != 10 || err != nil {
		t.Fatalf("floor trim: before=%d after=%d err=%v", before, after, err)
	}
	const storedPages = `SELECT group_concat(illust_id || '/' || page_index) FROM (SELECT illust_id,page_index FROM image_pages ORDER BY illust_id,page_index)`
	var sampled, rescanned string
	if err = s.db.QueryRow(storedPages).Scan(&sampled); err != nil {
		t.Fatal(err)
	}
	for _, a := range catalog {
		if err = s.UpsertArtwork(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.db.QueryRow(storedPages).Scan(&rescanned); err != nil || sampled != rescanned {
		t.Fatalf("retained pages changed on rescan: before %q, after %q, err=%v", sampled, rescanned, err)
	}
	_, batch, _, err = s.LibraryCleanupReview(ctx)
	if err != nil || len(batch) != 1 || !batch[0].Trimmed || batch[0].Summary.Pages != 10 || batch[0].Summary.Artworks != 10 || batch[0].Summary.Likes != 1 || !batch[0].Artist.CollectionEnabled {
		t.Fatalf("batch=%+v err=%v", batch, err)
	}
	rows, err := s.db.Query(`SELECT illust_id FROM image_pages WHERE page_index=0 ORDER BY illust_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	first := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		first = append(first, id)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []int64{101, 102, 103, 104, 105, 106, 107, 108, 109, 110}; !reflect.DeepEqual(first, want) {
		t.Fatalf("first-page works=%v want %v", first, want)
	}
	var newlyCollected, history int
	newWork := catalog[len(catalog)-1]
	newWork.ID++
	if err = s.UpsertArtwork(ctx, newWork); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM image_pages WHERE illust_id=?`, newWork.ID).Scan(&newlyCollected); err != nil || newlyCollected != newWork.PageCount {
		t.Fatalf("new work pages=%d err=%v", newlyCollected, err)
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM distribution_history WHERE request_id='trim'`).Scan(&history); err != nil || history != 10 {
		t.Fatalf("retained history rows=%d err=%v", history, err)
	}

	artists, total, _, _, _, err := s.ArtistLibraryPage(ctx, "", "", "trimmed", "", "", 1, 10)
	if err != nil || total != 1 || len(artists) != 1 || artists[0].ID != 1 || !batch[0].Summary.PagesTrimmed {
		t.Fatalf("trimmed filter: total=%d, items=%v, err=%v", total, artists, err)
	}
	jobID, err := s.RestoreLibraryArtistPages(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var kind, phase string
	if err = s.db.QueryRow(`SELECT kind,json_extract(payload_json,'$.phase') FROM jobs WHERE id=?`, jobID).Scan(&kind, &phase); err != nil || kind != "sync_artist" || phase != "history" {
		t.Fatalf("restore job: kind=%s, phase=%s, err=%v", kind, phase, err)
	}
	artists, total, _, _, _, err = s.ArtistLibraryPage(ctx, "", "", "trimmed", "", "", 1, 10)
	if err != nil || total != 0 || len(artists) != 0 {
		t.Fatalf("restored filter: total=%d, items=%v, err=%v", total, artists, err)
	}
	for _, a := range catalog {
		if err = s.UpsertArtwork(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	var restored int
	if err = s.db.QueryRow(`SELECT count(*) FROM image_pages`).Scan(&restored); err != nil || restored != 33 {
		t.Fatalf("restored pages: %d, err=%v", restored, err)
	}
}

func TestRemoveLibraryArtistOldArtworksAndTrimmedOrdering(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for _, artistID := range []int64{1, 2, 3} {
		seedEligibleArtist(t, s, artistID, "approved")
	}
	// Artist 1: 100 works for 90% old-artwork pruning (100 -> 90 -> 81).
	for i := int64(1); i <= 100; i++ {
		seedSelectionArtwork(t, s, 1000+i, 1, "safe", "non_ai", nil, 1)
	}
	// Artist 2: multi-page works for trim.
	for i := int64(1); i <= 4; i++ {
		seedSelectionArtwork(t, s, 2000+i, 2, "safe", "non_ai", nil, 3)
	}
	// Artist 3: multi-page works for remove-last-pages.
	for i := int64(1); i <= 4; i++ {
		seedSelectionArtwork(t, s, 3000+i, 3, "safe", "non_ai", nil, 2)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 3 {
		t.Fatalf("round=%d items=%d err=%v", round, len(items), err)
	}

	// 1. Artist 2: trim pages (12 -> 9).
	if before, after, err := s.TrimLibraryArtistPages(ctx, 2, round); err != nil || before != 12 || after != 9 {
		t.Fatalf("artist 2 trim: before=%d after=%d err=%v", before, after, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artists SET trimmed_at=1000 WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	// 2. Artist 3: remove last pages.
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 3, round); err != nil || removed != 4 {
		t.Fatalf("artist 3 remove last pages: removed=%d err=%v", removed, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artists SET trimmed_at=2000 WHERE id=3`); err != nil {
		t.Fatal(err)
	}
	// 3. Artist 1: remove oldest 10% twice (100 -> 90 -> 81).
	before, after, removedPages, err := s.RemoveLibraryArtistOldArtworks(ctx, 1, round)
	if err != nil || before != 100 || after != 90 || removedPages != 10 {
		t.Fatalf("first old-artwork prune: before=%d after=%d removedPages=%d err=%v", before, after, removedPages, err)
	}
	before, after, removedPages, err = s.RemoveLibraryArtistOldArtworks(ctx, 1, round)
	if err != nil || before != 90 || after != 81 || removedPages != 9 {
		t.Fatalf("second old-artwork prune: before=%d after=%d removedPages=%d err=%v", before, after, removedPages, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artists SET trimmed_at=3000 WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	// Verify oldest 19 works (1001..1019) are hidden/pruned and newest 81 (1020..1100) remain.
	var minRemaining, remainingCount int64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(id), COUNT(*) FROM artworks WHERE artist_id=1 AND visible=1`).Scan(&minRemaining, &remainingCount); err != nil || minRemaining != 1020 || remainingCount != 81 {
		t.Fatalf("remaining works: min=%d count=%d err=%v", minRemaining, remainingCount, err)
	}
	// Rescanning an evicted old work must not re-add pages or make it visible.
	seedSelectionArtwork(t, s, 1001, 1, "safe", "non_ai", nil, 1)
	var evictedPages, evictedVisible int
	if err := s.db.QueryRowContext(ctx, `SELECT visible,(SELECT COUNT(*) FROM image_pages WHERE illust_id=1001) FROM artworks WHERE id=1001`).Scan(&evictedVisible, &evictedPages); err != nil || evictedVisible != 0 || evictedPages != 0 {
		t.Fatalf("evicted work resurrected: visible=%d pages=%d err=%v", evictedVisible, evictedPages, err)
	}

	// All three operations appear under "trimmed" ordered newest-to-oldest: 1 (3000), 3 (2000), 2 (1000).
	artists, total, _, _, _, err := s.ArtistLibraryPage(ctx, "", "", "trimmed", "", "", 1, 10)
	if err != nil || total != 3 || len(artists) != 3 {
		t.Fatalf("trimmed list: total=%d len=%d err=%v", total, len(artists), err)
	}
	gotOrder := []int64{artists[0].ID, artists[1].ID, artists[2].ID}
	if want := []int64{1, 3, 2}; !reflect.DeepEqual(gotOrder, want) {
		t.Fatalf("trimmed order=%v want %v", gotOrder, want)
	}

	// Restore brings artist 1's hidden old artworks back to visible and clears trimmed_at.
	if _, err := s.RestoreLibraryArtistPages(ctx, 1); err != nil {
		t.Fatalf("restore artist 1: %v", err)
	}
	artists, total, _, _, _, err = s.ArtistLibraryPage(ctx, "", "", "trimmed", "", "", 1, 10)
	if err != nil || total != 2 || len(artists) != 2 || artists[0].ID != 3 || artists[1].ID != 2 {
		t.Fatalf("after restore trimmed list: total=%d items=%+v err=%v", total, artists, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT visible FROM artworks WHERE id=1001`).Scan(&evictedVisible); err != nil || evictedVisible != 1 {
		t.Fatalf("restored work visible=%d err=%v", evictedVisible, err)
	}
}

func TestTrimAndOldArtworkPruningClearDislikesOnRemovedPages(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")

	// Artist 1: 10 works; oldest work 101 has both page dislike and artwork_preferences dislike, newest work 110 has page dislike.
	for id := int64(101); id <= 110; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 1)
	}
	// Artist 2: 2 works with 2 pages each; secondary pages have dislike, first page has like.
	for id := int64(201); id <= 202; id++ {
		seedSelectionArtwork(t, s, id, 2, "safe", "non_ai", nil, 2)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id;
INSERT INTO image_feedback VALUES (101,0,'dislike',10),(110,0,'dislike',10),(201,0,'like',10),(201,1,'dislike',10),(202,1,'dislike',10);
INSERT INTO artwork_preferences VALUES (101,'dislike',10);`); err != nil {
		t.Fatal(err)
	}

	round, _, _, err := s.LibraryCleanupReview(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Old-artwork pruning drops work 101 and must clear its dislikes while retaining work 110's dislike.
	if before, after, _, err := s.RemoveLibraryArtistOldArtworks(ctx, 1, round); err != nil || before != 10 || after != 9 {
		t.Fatalf("RemoveLibraryArtistOldArtworks: before=%d after=%d err=%v", before, after, err)
	}
	var oldFeedback, oldPref, keptFeedback int
	if err := s.db.QueryRowContext(ctx, `SELECT
	 (SELECT COUNT(*) FROM image_feedback WHERE illust_id=101 AND value='dislike'),
	 (SELECT COUNT(*) FROM artwork_preferences WHERE illust_id=101 AND value='dislike'),
	 (SELECT COUNT(*) FROM image_feedback WHERE illust_id=110 AND value='dislike')`).Scan(&oldFeedback, &oldPref, &keptFeedback); err != nil {
		t.Fatal(err)
	}
	if oldFeedback != 0 || oldPref != 0 || keptFeedback != 1 {
		t.Fatalf("old-artwork dislikes: oldFeedback=%d oldPref=%d keptFeedback=%d", oldFeedback, oldPref, keptFeedback)
	}

	// Trim artist 2 down to first pages (4 -> 3 -> 2) and verify dislikes on removed secondary pages are cleared while first-page like stays.
	if before, after, err := s.TrimLibraryArtistPages(ctx, 2, round); err != nil || before != 4 || after != 3 {
		t.Fatalf("first TrimLibraryArtistPages: before=%d after=%d err=%v", before, after, err)
	}
	if before, after, err := s.TrimLibraryArtistPages(ctx, 2, round); err != nil || before != 3 || after != 2 {
		t.Fatalf("second TrimLibraryArtistPages: before=%d after=%d err=%v", before, after, err)
	}
	var remainingDislikes, remainingLikes int
	if err := s.db.QueryRowContext(ctx, `SELECT
	 (SELECT COUNT(*) FROM image_feedback WHERE illust_id IN (201,202) AND value='dislike'),
	 (SELECT COUNT(*) FROM image_feedback WHERE illust_id=201 AND page_index=0 AND value='like')`).Scan(&remainingDislikes, &remainingLikes); err != nil {
		t.Fatal(err)
	}
	if remainingDislikes != 0 || remainingLikes != 1 {
		t.Fatalf("trim feedback: remainingDislikes=%d remainingLikes=%d", remainingDislikes, remainingLikes)
	}
}

func TestTrimmedArtistsUseKeepCooldownOnNextBatch(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	// Artist 1: keep; Artist 2: trim; Artist 3: remove old artworks; Artist 4: remove last pages; Artist 5: untouched skip.
	for id := int64(1); id <= 5; id++ {
		seedEligibleArtist(t, s, id, "approved")
	}
	for id := int64(101); id <= 102; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 1)
	}
	for id := int64(201); id <= 202; id++ {
		seedSelectionArtwork(t, s, id, 2, "safe", "non_ai", nil, 2)
	}
	for id := int64(301); id <= 310; id++ {
		seedSelectionArtwork(t, s, id, 3, "safe", "non_ai", nil, 1)
	}
	for id := int64(401); id <= 402; id++ {
		seedSelectionArtwork(t, s, id, 4, "safe", "non_ai", nil, 2)
	}
	for id := int64(501); id <= 502; id++ {
		seedSelectionArtwork(t, s, id, 5, "safe", "non_ai", nil, 1)
	}

	round, _, _, err := s.LibraryCleanupReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.KeepLibraryCleanupArtist(ctx, 1, round); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TrimLibraryArtistPages(ctx, 2, round); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.RemoveLibraryArtistOldArtworks(ctx, 3, round); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 4, round); err != nil || removed == 0 {
		t.Fatalf("RemoveLibraryArtistLastPages: removed=%d err=%v", removed, err)
	}
	if _, _, _, err := s.NextLibraryCleanup(ctx, round); err != nil {
		t.Fatal(err)
	}

	type cooldown struct {
		untilRound int64
		minSpan    int64
		maxSpan    int64
	}
	readCooldown := func(artistID int64) cooldown {
		t.Helper()
		var until, started, minAt, maxAt int64
		if err := s.db.QueryRowContext(ctx, `SELECT until_round, started_at, min_at, max_at FROM library_cleanup_skip WHERE artist_id=?`, artistID).Scan(&until, &started, &minAt, &maxAt); err != nil {
			t.Fatalf("read cooldown for artist %d: %v", artistID, err)
		}
		return cooldown{untilRound: until, minSpan: minAt - started, maxSpan: maxAt - started}
	}

	kept := readCooldown(1)
	trimmed := readCooldown(2)
	prunedOld := readCooldown(3)
	prunedLast := readCooldown(4)
	skipped := readCooldown(5)

	dayMs := int64((24 * time.Hour) / time.Millisecond)
	inKeepBand := func(c cooldown) bool {
		return c.untilRound == 0 && c.minSpan == c.maxSpan && c.minSpan >= 17*dayMs && c.minSpan <= 25*dayMs
	}
	inSkipBand := func(c cooldown) bool {
		return c.untilRound == 0 && c.minSpan == c.maxSpan && c.minSpan >= 5*dayMs && c.minSpan <= 9*dayMs
	}
	if !inKeepBand(kept) || !inKeepBand(trimmed) || !inKeepBand(prunedOld) || !inKeepBand(prunedLast) {
		t.Fatalf("expected kept/trimmed cooldowns in keep band [17d,25d]: kept=%+v trimmed=%+v prunedOld=%+v prunedLast=%+v", kept, trimmed, prunedOld, prunedLast)
	}
	if !inSkipBand(skipped) {
		t.Fatalf("expected skipped cooldown in skip band [5d,9d]: %+v", skipped)
	}
}

func TestRemoveLibraryArtistDislikedPagesAndReasonRefresh(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")

	// Artist 1: work 101 (1 page, disliked -> hidden), work 102 (3 pages, page 1 disliked -> keeps [0,2]), work 103 (1 page, liked so likes > dislikes still triggers dislikes review).
	seedSelectionArtwork(t, s, 101, 1, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 102, 1, "safe", "non_ai", nil, 3)
	seedSelectionArtwork(t, s, 103, 1, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 104, 1, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 105, 1, "safe", "non_ai", nil, 1)
	// Artist 2: work 201 (2 pages, last page disliked -> RemoveLibraryArtistLastPages should clear dislike & downgrade audit_reason).
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", nil, 2)

	if _, err := s.db.ExecContext(ctx, `
INSERT INTO image_feedback VALUES (101,0,'dislike',10),(102,1,'dislike',10),(103,0,'like',10),(104,0,'like',10),(105,0,'like',10),(201,1,'dislike',10);
INSERT INTO artwork_preferences VALUES (101,'dislike',10);`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("LibraryCleanupReview: len=%d err=%v", len(items), err)
	}
	for _, item := range items {
		if item.AuditReason != "dislikes" {
			t.Fatalf("expected artist %d audit_reason=dislikes, got %q", item.Artist.ID, item.AuditReason)
		}
	}

	// Remove disliked pages for artist 1.
	removedPages, hiddenWorks, err := s.RemoveLibraryArtistDislikedPages(ctx, 1, round)
	if err != nil || removedPages != 2 || hiddenWorks != 1 {
		t.Fatalf("RemoveLibraryArtistDislikedPages: removedPages=%d hiddenWorks=%d err=%v", removedPages, hiddenWorks, err)
	}

	// Verify work 101 hidden, work 102 keeps pages 0 & 2, work 103 untouched, dislikes cleared.
	var vis101, vis102, vis103, pages102, dislikes1, pref101 int
	if err := s.db.QueryRowContext(ctx, `SELECT
	 (SELECT visible FROM artworks WHERE id=101),
	 (SELECT visible FROM artworks WHERE id=102),
	 (SELECT visible FROM artworks WHERE id=103),
	 (SELECT COUNT(*) FROM image_pages WHERE illust_id=102),
	 (SELECT COUNT(*) FROM image_feedback WHERE illust_id IN (101,102,103) AND value='dislike'),
	 (SELECT COUNT(*) FROM artwork_preferences WHERE illust_id=101 AND value='dislike')`).Scan(&vis101, &vis102, &vis103, &pages102, &dislikes1, &pref101); err != nil {
		t.Fatal(err)
	}
	if vis101 != 0 || vis102 != 1 || vis103 != 1 || pages102 != 2 || dislikes1 != 0 || pref101 != 0 {
		t.Fatalf("after remove-disliked: vis=(%d,%d,%d) pages102=%d dislikes1=%d pref101=%d", vis101, vis102, vis103, pages102, dislikes1, pref101)
	}

	// Remove last pages for artist 2 should also clear dislike on page 1 and downgrade audit_reason.
	removedLast, err := s.RemoveLibraryArtistLastPages(ctx, 2, round)
	if err != nil || removedLast != 1 {
		t.Fatalf("RemoveLibraryArtistLastPages: removed=%d err=%v", removedLast, err)
	}

	// Reload review batch: both artists must no longer have audit_reason='dislikes' and dislikes summary must be 0.
	_, refreshed, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed) != 2 {
		t.Fatalf("reload review: len=%d err=%v", len(refreshed), err)
	}
	for _, item := range refreshed {
		if item.AuditReason != "routine" {
			t.Fatalf("artist %d audit_reason after removing dislikes = %q, want routine", item.Artist.ID, item.AuditReason)
		}
		if item.Summary.Dislikes != 0 {
			t.Fatalf("artist %d summary.Dislikes = %d, want 0", item.Artist.ID, item.Summary.Dislikes)
		}
		if !item.Summary.PagesTrimmed {
			t.Fatalf("artist %d expected PagesTrimmed=true", item.Artist.ID)
		}
	}
}

func TestLibraryCleanupNineSamplesAndOldArtworkPreviewRefresh(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")

	// Seed 30 artworks with published_at = id (1001..1030).
	// First prune window (total=30, keep=27): oldest 3 works are 1001, 1002, 1003.
	// Second prune window (total=27, keep=24): oldest 3 works are 1004, 1005, 1006.
	for id := int64(1001); id <= 1030; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 1)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("LibraryCleanupReview: len=%d err=%v", len(items), err)
	}
	samples := items[0].Samples
	if len(samples) != 9 {
		t.Fatalf("expected 9 samples, got %d: %+v", len(samples), samples)
	}
	firstWindow := map[string]bool{"1001": true, "1002": true, "1003": true}
	for i := 6; i < 9; i++ {
		if samples[i].Reason != "old" || !samples[i].InOldWindow || !firstWindow[samples[i].IllustID] {
			t.Fatalf("sample[%d] expected old artwork in first prune window {1001..1003}, got %+v", i, samples[i])
		}
	}
	for i := 0; i < 6; i++ {
		if samples[i].InOldWindow != firstWindow[samples[i].IllustID] {
			t.Fatalf("sample[%d] InOldWindow=%v want %v: %+v", i, samples[i].InOldWindow, firstWindow[samples[i].IllustID], samples[i])
		}
	}
	// Click remove-old-artworks once: drops 1001..1003, remaining 1004..1030.
	if before, after, _, err := s.RemoveLibraryArtistOldArtworks(ctx, 1, round); err != nil || before != 30 || after != 27 {
		t.Fatalf("RemoveLibraryArtistOldArtworks: before=%d after=%d err=%v", before, after, err)
	}
	_, refreshed, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed) != 1 {
		t.Fatalf("reload after old-artwork prune: len=%d err=%v", len(refreshed), err)
	}
	nextSamples := refreshed[0].Samples
	if len(nextSamples) != 9 {
		t.Fatalf("expected 9 samples after prune, got %d: %+v", len(nextSamples), nextSamples)
	}
	secondWindow := map[string]bool{"1004": true, "1005": true, "1006": true}
	for i := 6; i < 9; i++ {
		if nextSamples[i].Reason != "old" || !nextSamples[i].InOldWindow || !secondWindow[nextSamples[i].IllustID] {
			t.Fatalf("nextSamples[%d] expected old artwork in second prune window {1004..1006}, got %+v", i, nextSamples[i])
		}
	}
	// Disliking an old-window artwork puts it in the leading slots and still marks InOldWindow=true.
	if _, err := s.SetImageFeedback(ctx, 1004, 0, "dislike"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE library_cleanup_batch SET samples_json=NULL WHERE artist_id=1`); err != nil {
		t.Fatal(err)
	}
	_, withDislikedOld, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(withDislikedOld) != 1 || len(withDislikedOld[0].Samples) == 0 {
		t.Fatalf("reload with disliked old work: %+v err=%v", withDislikedOld, err)
	}
	if got := withDislikedOld[0].Samples[0]; got.IllustID != "1004" || got.Reason != "dislike" || !got.InOldWindow {
		t.Fatalf("expected leading disliked old work to keep Reason=dislike and InOldWindow=true, got %+v", got)
	}
}
