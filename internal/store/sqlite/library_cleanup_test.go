package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestLibraryCleanupReviewBoundAndRemove(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for id := int64(1); id <= 7; id++ {
		seedArtist(t, s, id)
		if _, err := s.DecideArtist(ctx, id, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpsertArtwork(ctx, domain.Artwork{ID: 101, ArtistID: 1, Rating: "r18g", PageCount: 1, MetadataState: "complete", Pages: []domain.Page{{Index: 0, OriginalURL: "https://i.pximg.net/a.jpg", Width: 10, Height: 10}}}); err != nil {
		t.Fatal(err)
	}
	// Legacy enable timestamps are unknown; qualify artist 1 for the priority pool.
	if _, err := s.db.Exec(`UPDATE artists SET cleanup_enabled_at=NULL; UPDATE artworks SET ai_status='ai',published_at=? WHERE id=101`, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 6 {
		t.Fatalf("review items=%d, want 6", len(items))
	}
	foundSample := false
	for _, item := range items {
		if item.Artist.ReviewStatus != "approved" {
			t.Fatalf("included status %q", item.Artist.ReviewStatus)
		}
		if item.Artist.ID == 1 {
			foundSample = len(item.SampleIllustIDs) == 1 && item.SampleIllustIDs[0] == "101"
		}
		if len(item.SampleIllustIDs) > 6 {
			t.Fatalf("sample count=%d", len(item.SampleIllustIDs))
		}
	}
	if !foundSample {
		t.Fatal("artist with local sample was not prioritized")
	}
	if _, err = s.Enqueue(ctx, "hydrate_artwork", "cleanup-hydrate", json.RawMessage(`{"illust_id":101}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, "repair_media", "cleanup-repair", json.RawMessage(`{"illust_id":101}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enqueue(ctx, "follow_artist", "cleanup-follow", json.RawMessage(`{"artist_id":1}`)); err != nil {
		t.Fatal(err)
	}
	if err = s.RemoveLibraryArtist(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err = s.RemoveLibraryArtist(ctx, 1); err != nil {
		t.Fatalf("repeat remove: %v", err)
	}
	var state string
	var enabled bool
	if err = s.db.QueryRow(`SELECT review_status,collection_enabled FROM artists WHERE id=1`).Scan(&state, &enabled); err != nil {
		t.Fatal(err)
	}
	if state != "approved" || enabled {
		t.Fatalf("state=%q enabled=%v", state, enabled)
	}
	var active, sources int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE dedupe_key IN ('cleanup-hydrate','cleanup-repair') AND state IN ('pending','running','retry_wait','paused_auth')`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM artist_sources WHERE artist_id=1`).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if active != 0 || sources == 0 {
		t.Fatalf("active jobs=%d sources=%d", active, sources)
	}
}

func TestCatalogStatsR18ImagePageRatioIncludesUnknownDenominator(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []int64{30, 31} {
		seedArtist(t, s, id)
		if _, err := s.DecideArtist(context.Background(), id, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []domain.Artwork{
		{ID: 301, ArtistID: 30, Rating: "r18", PageCount: 2, MetadataState: "complete", Pages: []domain.Page{{Index: 0, OriginalURL: "https://i.pximg.net/a.jpg", Width: 1600, Height: 900}, {Index: 1, OriginalURL: "https://i.pximg.net/b.jpg", Width: 900, Height: 1600}}},
		{ID: 302, ArtistID: 31, Rating: "unknown", PageCount: 2, MetadataState: "complete", Pages: []domain.Page{{Index: 0, OriginalURL: "https://i.pximg.net/c.jpg", Width: 1100, Height: 1000}, {Index: 1, OriginalURL: "https://i.pximg.net/d.jpg"}}},
	} {
		if err := s.UpsertArtwork(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.CatalogStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.ImagePages != 4 || stats.R18ImagePages != 2 || stats.R18ImageRatio != 0.5 ||
		stats.LandscapePages != 1 || stats.PortraitPages != 1 || stats.SquarePages != 1 || stats.UnknownOrientationPages != 1 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestPausePurgesCatalogAndPreservesArtist(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedArtist(t, s, 991)
	if _, err := s.DecideArtist(ctx, 991, "approve"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertArtwork(ctx, domain.Artwork{ID: 992, ArtistID: 991, PageCount: 1, Pages: []domain.Page{{Index: 0, OriginalURL: "https://i.pximg.net/a.jpg", PreviewURL: "https://i.pximg.net/preview.jpg", Width: 10, Height: 10}}}); err != nil {
		t.Fatal(err)
	}
	var purged []string
	s.SetPreviewPurgeHook(func(urls []string) error { purged = urls; return nil })
	if err := s.SetCollection(ctx, 991, false); err != nil {
		t.Fatal(err)
	}
	if len(purged) != 1 || purged[0] != "https://i.pximg.net/preview.jpg" {
		t.Fatalf("purged previews: %v", purged)
	}
	var state string
	var enabled bool
	var artworks, sources int
	if err := s.db.QueryRow(`SELECT review_status,collection_enabled,(SELECT COUNT(*) FROM artworks WHERE artist_id=991),(SELECT COUNT(*) FROM artist_sources WHERE artist_id=991) FROM artists WHERE id=991`).Scan(&state, &enabled, &artworks, &sources); err != nil {
		t.Fatal(err)
	}
	if state != "approved" || enabled || artworks != 0 || sources == 0 {
		t.Fatalf("state=%s enabled=%v artworks=%d sources=%d", state, enabled, artworks, sources)
	}
	urls, err := s.LivePreviewURLs(ctx)
	if err != nil || len(urls) != 0 {
		t.Fatalf("live previews=%v err=%v", urls, err)
	}
	if err = s.SetCollection(ctx, 991, true); err != nil {
		t.Fatal(err)
	}
	var lastSynced bool
	if err = s.db.QueryRow(`SELECT last_synced_at IS NULL FROM artists WHERE id=991`).Scan(&lastSynced); err != nil || !lastSynced {
		t.Fatalf("last synced reset=%v err=%v", lastSynced, err)
	}
}

func TestCleanupBatchPersistsAndUsesAdaptiveCooldown(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cleanup.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 7; id++ {
		seedArtist(t, s, id)
		if _, err = s.DecideArtist(ctx, id, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.db.Exec(`UPDATE artists SET cleanup_enabled_at=NULL`); err != nil {
		t.Fatal(err)
	}
	round, first, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(first) != 6 {
		t.Fatalf("initial: %v %v", first, err)
	}
	id := first[0].Artist.ID
	if err = s.KeepLibraryCleanupArtist(ctx, id, round); err != nil {
		t.Fatal(err)
	}
	_, again, kept, err := s.LibraryCleanupReview(ctx)
	if err != nil || !reflect.DeepEqual(first, again) || len(kept) != 1 || kept[0] != strconv.FormatInt(id, 10) {
		t.Fatalf("reload: %v %v", kept, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, again, kept, err = s.LibraryCleanupReview(ctx)
	if err != nil || !reflect.DeepEqual(first, again) || len(kept) != 1 {
		t.Fatalf("reopen: %v %v", kept, err)
	}
	if _, _, _, err = s.NextLibraryCleanup(ctx, round); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = s.NextLibraryCleanup(ctx, round); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale next: %v", err)
	}
	var until, started, minAt, maxAt int64
	if err = s.db.QueryRow(`SELECT until_round,started_at,min_at,max_at FROM library_cleanup_skip WHERE artist_id=?`, id).Scan(&until, &started, &minAt, &maxAt); err != nil {
		t.Fatal(err)
	}
	dayMs := int64((24 * time.Hour) / time.Millisecond)
	span := minAt - started
	if until != 0 || minAt != maxAt || span < 17*dayMs || span > 25*dayMs {
		t.Fatalf("cooldown: until=%d started=%d min=%d max=%d spanDays=%.2f", until, started, minAt, maxAt, float64(span)/float64(dayMs))
	}
}

func TestLibraryCleanupAllowsSixShortWorkPriorityWithPageThreshold(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	// Artists 1..6: >100 pages and mostly 2-3 pages -> all 6 should fill the batch as priority/mostly_two_three_pages.
	// Artist 7: only 20 pages (<=100) -> should NOT trigger mostly_two_three_pages.
	// Artists 8..10: routine 1-page artists.
	for id := int64(1); id <= 10; id++ {
		seedEligibleArtist(t, s, id, "approved")
		works, pages := int64(1), 1
		if id <= 6 {
			works, pages = 51, 2
		} else if id == 7 {
			works, pages = 10, 2
		}
		for i := range works {
			seedSelectionArtwork(t, s, id*1000+i, id, "safe", "non_ai", nil, pages)
		}
	}
	_, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 6 {
		t.Fatalf("items=%d err=%v", len(items), err)
	}
	for _, item := range items {
		if item.Artist.ID > 6 || item.SlotType != "priority" || item.AuditReason != cleanupShortWorkReason {
			t.Fatalf("expected all 6 slots to be high-page short-work priority artists, got: %+v", item)
		}
	}
}

func TestLibraryCleanupShortSamplesAndRemoveLastPages(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")
	for id := int64(101); id <= 155; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 3)
	}
	seedSelectionArtwork(t, s, 160, 1, "safe", "non_ai", nil, 2)
	seedSelectionArtwork(t, s, 161, 1, "safe", "non_ai", nil, 4)
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", nil, 2)
	seedSelectionArtwork(t, s, 202, 2, "safe", "non_ai", nil, 1)
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id;
UPDATE artworks SET retained_page_indices='[0,2]' WHERE artist_id=1 AND page_count=3;
DELETE FROM image_pages WHERE illust_id BETWEEN 101 AND 155 AND page_index=1;
INSERT INTO distribution_history(id,collection,illust_id,page_index,selected_at,request_id)
VALUES ('first','preferred',101,0,1,'trim-test'),('last','preferred',101,2,1,'trim-test')`); err != nil {
		t.Fatal(err)
	}
	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 2 || items[0].Artist.ID != 1 || len(items[0].Samples) < 3 {
		t.Fatalf("round=%d items=%+v err=%v", round, items, err)
	}
	samples := items[0].Samples[:3]
	for _, sample := range samples {
		id, err := strconv.ParseInt(sample.IllustID, 10, 64)
		if err != nil || (id != 160 && (id < 127 || id > 155)) {
			t.Fatalf("sample outside latest 30 pageable short works: %+v err=%v", sample, err)
		}
		want := []int{0, 2}
		if id == 160 {
			want = []int{0, 1}
		}
		if !reflect.DeepEqual(sample.PageIndices, want) || sample.PageIndex != want[len(want)-1] {
			t.Fatalf("sample indices=%v want=%v", sample.PageIndices, want)
		}
	}
	_, refreshed, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed) == 0 || len(refreshed[0].Samples) < 3 || !reflect.DeepEqual(refreshed[0].Samples[:3], samples) {
		t.Fatalf("same round reshuffled the previews: %+v err=%v", refreshed, err)
	}
	if _, err := s.RemoveLibraryArtistLastPages(ctx, 1, round+1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale round: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE library_cleanup_batch SET audit_reason='large_catalog' WHERE artist_id=2`); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 2, round); err != nil || removed != 1 {
		t.Fatalf("ordinary review reason removed=%d err=%v, want 1", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 57 {
		t.Fatalf("removed=%d err=%v, want 57", removed, err)
	}
	// Work 161 still has 3 retained pages [0,1,2], so repeated calls keep trimming its current last page down to 1 page.
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 1 {
		t.Fatalf("second removal=%d err=%v, want 1", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 1 {
		t.Fatalf("third removal=%d err=%v, want 1", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 0 {
		t.Fatalf("fourth removal=%d err=%v, want 0", removed, err)
	}
	seedSelectionArtwork(t, s, 162, 1, "safe", "non_ai", nil, 3)
	_, refreshed, _, err = s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed) == 0 || !reflect.DeepEqual(refreshed[0].SampleIllustIDs, items[0].SampleIllustIDs) {
		t.Fatalf("the catalog changed the saved preview order: %+v err=%v", refreshed, err)
	}
	for _, sample := range refreshed[0].Samples[:3] {
		if sample.PageIndex != 0 || !reflect.DeepEqual(sample.PageIndices, []int{0}) {
			t.Fatalf("removed last page is still in the preview: %+v", sample)
		}
	}
	seedSelectionArtwork(t, s, 101, 1, "safe", "non_ai", nil, 3)
	for id, want := range map[int64]int{101: 1, 160: 1, 161: 1, 201: 1} {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM image_pages WHERE illust_id=?`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("work %d pages=%d want=%d err=%v", id, count, want, err)
		}
	}
	var retained string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM distribution_history WHERE request_id='trim-test'`).Scan(&retained); err != nil || retained != "first" {
		t.Fatalf("history=%q err=%v, want only the retained first page", retained, err)
	}
}
func TestLibraryCleanupPageRatioPreviewsLatestWorkWindow(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")

	seedSelectionArtwork(t, s, 100, 1, "safe", "non_ai", nil, 93)
	for id := int64(101); id <= 200; id++ {
		pages := 1
		if id >= 198 {
			pages = 4
		}
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, pages)
	}
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", nil, 2)
	seedSelectionArtwork(t, s, 202, 2, "safe", "non_ai", nil, 1)
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	first := items[0]
	if first.Artist.ID != 1 || first.AuditReason != cleanupPageRatioReason || len(first.Samples) < 3 || items[1].AuditReason == cleanupPageRatioReason {
		t.Fatalf("only the artist at the two-to-one threshold should qualify: %+v", items)
	}
	seen := map[string]bool{}
	for _, sample := range first.Samples[:3] {
		switch sample.IllustID {
		case "198", "199", "200":
		default:
			t.Fatalf("sample outside latest pageable works: %+v", sample)
		}
		if seen[sample.IllustID] || sample.PageIndex != 3 || !reflect.DeepEqual(sample.PageIndices, []int{0, 1, 2, 3}) {
			t.Fatalf("expected a distinct last-page preview: %+v", sample)
		}
		seen[sample.IllustID] = true
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM image_pages WHERE illust_id=100 AND page_index<92`); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 3 {
		t.Fatalf("four-page works should lose their current last page, removed=%d err=%v", removed, err)
	}
	_, refreshed, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed[0].SampleIllustIDs) < 3 || !reflect.DeepEqual(first.SampleIllustIDs[:3], refreshed[0].SampleIllustIDs[:3]) {
		t.Fatalf("previews changed works after removal: %+v err=%v", refreshed, err)
	}
	for _, sample := range refreshed[0].Samples[:3] {
		if sample.PageIndex != 2 {
			t.Fatalf("preview did not move to the last retained page: %+v", sample)
		}
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 3 {
		t.Fatalf("second removal=%d err=%v, want 3", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 3 {
		t.Fatalf("third removal=%d err=%v, want 3", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 0 {
		t.Fatalf("fourth removal=%d err=%v, want 0", removed, err)
	}
	var sparse int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM image_pages WHERE illust_id=100 AND page_index=92`).Scan(&sparse); err != nil || sparse != 1 {
		t.Fatalf("sole remaining page must be retained, count=%d err=%v", sparse, err)
	}
}

func TestLibraryCleanupNonMultiPageReasonIncludesTwoMultiPageLastPreviews(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	for id := int64(101); id <= 104; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 1)
	}
	for id := int64(201); id <= 204; id++ {
		seedSelectionArtwork(t, s, id, 1, "safe", "non_ai", nil, 4)
	}
	if _, err := s.SetImageFeedback(ctx, 101, 0, "dislike"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 1 || len(items[0].Samples) != 8 {
		t.Fatalf("round=%d items=%+v err=%v", round, items, err)
	}
	if cleanupMultiPageReason(items[0].AuditReason) {
		t.Fatalf("expected non-multipage audit reason, got %q", items[0].AuditReason)
	}
	if items[0].Samples[0].IllustID != "101" || items[0].Samples[0].Reason != "dislike" {
		t.Fatalf("expected dislike risk sample first, got %+v", items[0].Samples[0])
	}
	multiCount := 0
	for _, sample := range items[0].Samples[1:3] {
		if sample.PageCount != 4 || sample.PageIndex != 3 || !reflect.DeepEqual(sample.PageIndices, []int{0, 1, 2, 3}) {
			t.Fatalf("expected recent multipage last-page preview, got %+v", sample)
		}
		multiCount++
	}
	if multiCount != 2 {
		t.Fatalf("multiCount=%d want 2", multiCount)
	}

	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 4 {
		t.Fatalf("first removal=%d err=%v, want 4", removed, err)
	}
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 4 {
		t.Fatalf("second removal=%d err=%v, want 4", removed, err)
	}
	_, refreshed, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(refreshed) != 1 {
		t.Fatalf("refreshed=%+v err=%v", refreshed, err)
	}
	for _, sample := range refreshed[0].Samples[1:3] {
		if sample.PageIndex != 1 || !reflect.DeepEqual(sample.PageIndices, []int{0, 1}) {
			t.Fatalf("expected preview to advance after two removals, got %+v", sample)
		}
	}
}

func TestLibraryCleanupDislikedMultiPageSampleSupportsPaging(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedSelectionArtwork(t, s, 301, 1, "safe", "non_ai", nil, 5)
	seedSelectionArtwork(t, s, 302, 1, "safe", "non_ai", nil, 1)
	if _, err := s.SetImageFeedback(ctx, 301, 2, "dislike"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id`); err != nil {
		t.Fatal(err)
	}

	round, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 1 || len(items[0].Samples) < 1 {
		t.Fatalf("round=%d items=%+v err=%v", round, items, err)
	}
	first := items[0].Samples[0]
	if first.IllustID != "301" || first.Reason != "dislike" || first.PageIndex != 2 || first.PageCount != 5 || !reflect.DeepEqual(first.PageIndices, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("initial disliked multipage sample=%+v", first)
	}

	// Simulate legacy saved samples_json without page_count/page_indices and verify read-back hydrates them.
	if _, err := s.db.ExecContext(ctx, `UPDATE library_cleanup_batch SET samples_json='[{"illust_id":"301","page_index":2,"reason":"dislike"}]' WHERE artist_id=1`); err != nil {
		t.Fatal(err)
	}
	_, legacyLoaded, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(legacyLoaded) != 1 || len(legacyLoaded[0].Samples) != 1 {
		t.Fatalf("legacyLoaded=%+v err=%v", legacyLoaded, err)
	}
	got := legacyLoaded[0].Samples[0]
	if got.PageIndex != 2 || got.Reason != "dislike" || got.PageCount != 5 || !reflect.DeepEqual(got.PageIndices, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("legacy hydrated disliked sample=%+v", got)
	}

	// Removing last page shrinks page_indices while keeping the exact disliked page.
	if removed, err := s.RemoveLibraryArtistLastPages(ctx, 1, round); err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v, want 1", removed, err)
	}
	_, afterTrim, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(afterTrim) != 1 || len(afterTrim[0].Samples) != 1 {
		t.Fatalf("afterTrim=%+v err=%v", afterTrim, err)
	}
	got = afterTrim[0].Samples[0]
	if got.PageIndex != 2 || got.Reason != "dislike" || got.PageCount != 5 || !reflect.DeepEqual(got.PageIndices, []int{0, 1, 2, 3}) {
		t.Fatalf("after trim disliked sample=%+v", got)
	}
}

func TestLibraryCleanupPageRatioRequiresFiftyImages(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")
	seedSelectionArtwork(t, s, 101, 1, "safe", "non_ai", nil, 49)
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", nil, 50)

	_, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 2 || items[0].Artist.ID != 2 ||
		items[0].AuditReason != cleanupPageRatioReason || items[1].AuditReason == cleanupPageRatioReason {
		t.Fatalf("only artist with at least 50 pages should qualify, items=%+v err=%v", items, err)
	}
}

func TestLibraryCleanupPreviousBatchRemovedKeptAndUnkeep(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for id := int64(1); id <= 9; id++ {
		seedEligibleArtist(t, s, id, "approved")
		seedSelectionArtwork(t, s, id*100+1, id, "safe", "non_ai", nil, 1)
	}
	if hasPrev, err := s.HasPreviousLibraryCleanup(ctx); err != nil || hasPrev {
		t.Fatalf("initial hasPrev=%v err=%v", hasPrev, err)
	}
	round1, batch1, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(batch1) != 6 {
		t.Fatalf("batch1: len=%d err=%v", len(batch1), err)
	}
	keptID := batch1[0].Artist.ID
	removedID := batch1[1].Artist.ID
	if err := s.KeepLibraryCleanupArtist(ctx, keptID, round1); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveLibraryArtist(ctx, removedID); err != nil {
		t.Fatal(err)
	}
	// Advance to round 2 -> round 1 becomes the sole stored previous batch.
	round2, _, _, err := s.NextLibraryCleanup(ctx, round1)
	if err != nil || round2 != round1+1 {
		t.Fatalf("next: round2=%d err=%v", round2, err)
	}
	if hasPrev, err := s.HasPreviousLibraryCleanup(ctx); err != nil || !hasPrev {
		t.Fatalf("after next hasPrev=%v err=%v", hasPrev, err)
	}
	prevRound, prevItems, _, err := s.LibraryCleanupPrevious(ctx)
	if err != nil || prevRound != round1 || len(prevItems) != 6 {
		t.Fatalf("prev: round=%d len=%d err=%v", prevRound, len(prevItems), err)
	}
	if prevItems[0].Artist.ID != keptID || !prevItems[0].Kept || prevItems[0].Removed {
		t.Fatalf("expected slot 0 to be kept artist %d, got %+v", keptID, prevItems[0])
	}
	if prevItems[1].Artist.ID != removedID || !prevItems[1].Removed || len(prevItems[1].Samples) != 0 {
		t.Fatalf("expected slot 1 to be removed empty slot for %d, got %+v", removedID, prevItems[1])
	}
	// Unkeep from previous batch clears kept flag and cooldown row.
	if err := s.UnkeepLibraryCleanupArtist(ctx, keptID, prevRound); err != nil {
		t.Fatal(err)
	}
	_, prevAfterUnkeep, _, err := s.LibraryCleanupPrevious(ctx)
	if err != nil || prevAfterUnkeep[0].Kept {
		t.Fatalf("expected kept=false after unkeep, got %+v err=%v", prevAfterUnkeep[0], err)
	}
	var skipRows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_cleanup_skip WHERE artist_id=?`, keptID).Scan(&skipRows); err != nil || skipRows != 0 {
		t.Fatalf("expected cooldown cleared after unkeep, rows=%d err=%v", skipRows, err)
	}
}

func TestLibraryCleanupPrefetchConsumedByNext(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for id := int64(1); id <= 12; id++ {
		seedEligibleArtist(t, s, id, "approved")
		seedSelectionArtwork(t, s, id*100+1, id, "safe", "non_ai", nil, 1)
	}
	round1, batch1, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(batch1) != 6 {
		t.Fatalf("batch1: len=%d err=%v", len(batch1), err)
	}
	s.TriggerLibraryCleanupPrefetch(round1)
	s.cleanupPrefetchWG.Wait()
	s.cleanupPrefetchMu.Lock()
	ready := s.cleanupPrefetch
	s.cleanupPrefetchMu.Unlock()
	if ready == nil || ready.forRound != round1 || len(ready.entries) != 6 {
		t.Fatalf("expected 6 prefetched entries for round %d, got %+v", round1, ready)
	}
	wantIDs := make([]int64, len(ready.entries))
	for i, e := range ready.entries {
		wantIDs[i] = e.artistID
	}
	round2, batch2, _, err := s.NextLibraryCleanup(ctx, round1)
	if err != nil || round2 != round1+1 || len(batch2) != 6 {
		t.Fatalf("batch2: round=%d len=%d err=%v", round2, len(batch2), err)
	}
	for i, item := range batch2 {
		if item.Artist.ID != wantIDs[i] {
			t.Fatalf("batch2[%d] artist=%d want prefetched %d", i, item.Artist.ID, wantIDs[i])
		}
	}
}

func TestLibraryCleanupSkipsArtistsWithActiveRestoreJobsAndAllowsPrevTrim(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	// Artist 1: has active restore job -> must be excluded from cleanup review.
	// Artist 2: normal ready artist with 4 pages -> enters round 1, advances to round 2, and can be trimmed from previous batch.
	seedEligibleArtist(t, s, 1, "approved")
	seedEligibleArtist(t, s, 2, "approved")
	seedSelectionArtwork(t, s, 101, 1, "safe", "non_ai", nil, 2)
	seedSelectionArtwork(t, s, 201, 2, "safe", "non_ai", nil, 4)

	// Trigger an active restore job for artist 1 through the real RestoreLibraryArtistPages flow.
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET retained_page_indices='[0]' WHERE id=101`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RestoreLibraryArtistPages(ctx, 1); err != nil {
		t.Fatal(err)
	}

	round1, items, _, err := s.LibraryCleanupReview(ctx)
	if err != nil || len(items) != 1 || items[0].Artist.ID != 2 {
		t.Fatalf("expected only artist 2 (artist 1 is restoring), got %+v err=%v", items, err)
	}
	round2, _, _, err := s.NextLibraryCleanup(ctx, round1)
	if err != nil || round2 != round1+1 {
		t.Fatalf("NextLibraryCleanup: round2=%d err=%v", round2, err)
	}
	// Trim artist 2 from the previous batch (round1) should succeed instead of returning ErrConflict.
	before, after, err := s.TrimLibraryArtistPages(ctx, 2, round1)
	if err != nil || before != 4 || after != 3 {
		t.Fatalf("TrimLibraryArtistPages on previous batch: before=%d after=%d err=%v", before, after, err)
	}
}
