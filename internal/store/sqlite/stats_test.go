package sqlite

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestCatalogStatsEligiblePagesFollowDefaultSelectionPreferences(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 51, "approved")
	for _, spec := range []struct {
		id     int64
		rating string
	}{
		{511, "safe"}, {512, "safe"}, {513, "r18"},
	} {
		a := testArtwork(spec.id, 51)
		a.Kind = "illust"
		a.Rating = spec.rating
		a.AIStatus = "non_ai"
		if err := s.UpsertArtwork(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetImageFeedback(ctx, 512, 0, "dislike"); err != nil {
		t.Fatal(err)
	}
	assertCount := func(want int64) {
		t.Helper()
		stats, err := s.CatalogStats(ctx)
		if err != nil || stats.ImagePages != 3 || stats.EligibleImagePages != want {
			t.Fatalf("stats=%+v err=%v, want %d eligible pages out of 3", stats, err, want)
		}
	}
	assertCount(1)

	rules := domain.DefaultRules()
	rules.AllowedRatings = append(rules.AllowedRatings, "r18")
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutSetting(ctx, "preferences", raw, 0); err != nil {
		t.Fatal(err)
	}
	assertCount(2)
}

func TestCatalogStatsRefreshesOnlyChangedArtist(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 51, "approved")
	seedEligibleArtist(t, s, 52, "approved")
	seedSelectionArtwork(t, s, 511, 51, "safe", "non_ai", nil, 1)
	seedSelectionArtwork(t, s, 521, 52, "safe", "non_ai", nil, 1)
	if stats, err := s.CatalogStats(ctx); err != nil || stats.ImagePages != 2 || stats.EligibleImagePages != 2 {
		t.Fatalf("initial stats=%+v err=%v", stats, err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TEMP TRIGGER reject_unchanged_summary
BEFORE INSERT ON catalog_artist_stats WHEN NEW.artist_id=52
BEGIN SELECT RAISE(ABORT,'unchanged artist was recomputed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetImageFeedback(ctx, 511, 0, "dislike"); err != nil {
		t.Fatal(err)
	}
	if stats, err := s.CatalogStats(ctx); err != nil || stats.ImagePages != 2 || stats.EligibleImagePages != 1 {
		t.Fatalf("updated stats=%+v err=%v", stats, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE image_pages SET width=1200,height=1800 WHERE illust_id=511`); err != nil {
		t.Fatal(err)
	}
	if stats, err := s.CatalogStats(ctx); err != nil || stats.LandscapePages != 1 || stats.PortraitPages != 1 || stats.EligibleImagePages != 1 {
		t.Fatalf("dimension stats=%+v err=%v", stats, err)
	}
}

func TestRefreshCatalogStatsPreparesCleanReadPath(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 61, "approved")
	seedSelectionArtwork(t, s, 611, 61, "safe", "non_ai", nil, 1)

	if err := s.RefreshCatalogStats(ctx); err != nil {
		t.Fatalf("RefreshCatalogStats: %v", err)
	}
	dirty, err := s.catalogStatsNeedRefresh(ctx)
	if err != nil || dirty {
		t.Fatalf("catalogStatsNeedRefresh=%v err=%v, want false", dirty, err)
	}
	stats, err := s.CatalogStats(ctx)
	if err != nil || stats.ImagePages != 1 || stats.EligibleImagePages != 1 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
}

func TestCatalogStatsExcludesHiddenOldArtworksFromVisibleAndIndexedCounts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedEligibleArtist(t, s, 71, "approved")
	for id := int64(7101); id <= 7110; id++ {
		seedSelectionArtwork(t, s, id, 71, "safe", "non_ai", nil, 1)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artworks SET published_at=id WHERE artist_id=71`); err != nil {
		t.Fatal(err)
	}
	round, _, _, err := s.LibraryCleanupReview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before, after, _, err := s.RemoveLibraryArtistOldArtworks(ctx, 71, round); err != nil || before != 10 || after != 9 {
		t.Fatalf("RemoveLibraryArtistOldArtworks: before=%d after=%d err=%v", before, after, err)
	}
	stats, err := s.CatalogStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Artworks != 9 || stats.TotalArtworks != 10 || stats.IndexedPages != 9 || stats.ImagePages != 9 {
		t.Fatalf("stats=%+v, want artworks=9 total_artworks=10 indexed=9 image_pages=9", stats)
	}
}
