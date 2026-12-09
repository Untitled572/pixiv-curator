package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

// CatalogStats refreshes changed artists before summing persisted catalog totals.
// When all persisted rows are clean for the current rules, it serves directly from
// the read-only pool without acquiring the single writer connection.
func (s *Store) CatalogStats(ctx context.Context) (domain.CatalogStats, error) {
	if stats, ok, err := s.readCleanCatalogStats(ctx); err != nil {
		return stats, err
	} else if ok {
		return stats, nil
	}
	var stats domain.CatalogStats
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	if err := refreshCatalogArtistStats(ctx, tx); err != nil {
		return stats, err
	}
	stats, err = readCatalogStats(ctx, tx)
	if err != nil {
		return stats, err
	}
	return stats, tx.Commit()
}

// RefreshCatalogStats updates dirty or outdated artist stat rows in the background.
func (s *Store) RefreshCatalogStats(ctx context.Context) error {
	dirty, err := s.catalogStatsNeedRefresh(ctx)
	if err != nil || !dirty {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := refreshCatalogArtistStats(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) catalogStatsNeedRefresh(ctx context.Context) (bool, error) {
	tx, err := s.adminReadDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	rulesKey, err := defaultSelectionRulesKey(ctx, tx)
	if err != nil {
		return false, err
	}
	var dirty int
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT 1 FROM artists ar LEFT JOIN catalog_artist_stats st ON st.artist_id=ar.id
	 WHERE st.artist_id IS NULL OR st.dirty=1 OR st.rules<>?
	)`, rulesKey).Scan(&dirty)
	return dirty != 0, err
}

func (s *Store) readCleanCatalogStats(ctx context.Context) (domain.CatalogStats, bool, error) {
	var stats domain.CatalogStats
	tx, err := s.adminReadDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return stats, false, err
	}
	defer tx.Rollback()
	rulesKey, err := defaultSelectionRulesKey(ctx, tx)
	if err != nil {
		return stats, false, err
	}
	var dirty int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT 1 FROM artists ar LEFT JOIN catalog_artist_stats st ON st.artist_id=ar.id
	 WHERE st.artist_id IS NULL OR st.dirty=1 OR st.rules<>?
	)`, rulesKey).Scan(&dirty); err != nil {
		return stats, false, err
	}
	if dirty != 0 {
		return stats, false, nil
	}
	stats, err = readCatalogStats(ctx, tx)
	if err != nil {
		return stats, false, err
	}
	return stats, true, tx.Commit()
}

func defaultSelectionRulesKey(ctx context.Context, tx *sql.Tx) (string, error) {
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func readCatalogStats(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (domain.CatalogStats, error) {
	var stats domain.CatalogStats
	overview, err := readCatalogOverview(ctx, db)
	if err != nil {
		return stats, err
	}
	stats.Accounts = overview.Accounts
	stats.LibraryArtists = overview.LibraryArtists
	stats.BlockedArtists = overview.BlockedArtists
	stats.CollectingArtists = overview.CollectingArtists
	var knownSizes int64
	err = db.QueryRowContext(ctx, `SELECT
	 COALESCE(SUM(artworks),0),COALESCE(SUM(total_artworks),0),COALESCE(SUM(pages),0),COALESCE(SUM(adult),0),
	 COALESCE(SUM(indexed),0),COALESCE(SUM(unavailable),0),COALESCE(SUM(known_size),0),
	 COALESCE(SUM(landscape),0),COALESCE(SUM(portrait),0),
	 COALESCE(SUM(unknown_rating),0),COALESCE(SUM(unknown_ai),0),COALESCE(SUM(eligible),0)
	 FROM catalog_artist_stats`).Scan(
		&stats.Artworks, &stats.TotalArtworks, &stats.ImagePages, &stats.R18ImagePages, &stats.IndexedPages,
		&stats.UnavailablePages, &knownSizes, &stats.LandscapePages, &stats.PortraitPages,
		&stats.UnknownRatingArtworks, &stats.UnknownAIArtworks, &stats.EligibleImagePages,
	)
	if err != nil {
		return stats, err
	}
	stats.Artists = stats.LibraryArtists
	if stats.ImagePages > 0 {
		stats.R18ImageRatio = float64(stats.R18ImagePages) / float64(stats.ImagePages)
	}
	stats.SquarePages = knownSizes - stats.LandscapePages - stats.PortraitPages
	stats.UnknownOrientationPages = stats.ImagePages - knownSizes
	return stats, nil
}

func refreshCatalogArtistStats(ctx context.Context, tx *sql.Tx) error {
	rules, err := defaultSelectionRulesInTx(ctx, tx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	where, args, err := selectionWhere(rules, 0, "", nil)
	if err != nil {
		return err
	}
	rulesKey := string(raw)
	// Force the artist lookup before joining pages, including under broad eligibility rules.
	args = append([]any{rulesKey, rulesKey}, args...)
	_, err = tx.ExecContext(ctx, `WITH changed AS MATERIALIZED (
	  SELECT ar.id FROM artists ar LEFT JOIN catalog_artist_stats st ON st.artist_id=ar.id
	  WHERE st.artist_id IS NULL OR st.dirty=1 OR st.rules<>?
	 )
	 INSERT OR REPLACE INTO catalog_artist_stats(
	  artist_id,rules,dirty,artworks,pages,adult,indexed,unavailable,known_size,
	  landscape,portrait,unknown_rating,unknown_ai,eligible,total_artworks
	 )
	 SELECT c.id,?,0,
	  (SELECT COUNT(*) FROM artworks a WHERE a.artist_id=c.id AND a.kind<>'manga' AND a.visible=1),
	  COUNT(p.illust_id),
	  COUNT(p.illust_id) FILTER (WHERE a.rating IN ('r18','r18g')),
	  COUNT(*) FILTER (WHERE a.visible=1 AND p.media_state='indexed'),
	  COUNT(*) FILTER (WHERE p.media_state='unavailable'),
	  COUNT(*) FILTER (WHERE p.width>0 AND p.height>0),
	  COUNT(*) FILTER (WHERE p.width>0 AND p.height>0 AND p.width*10>p.height*11),
	  COUNT(*) FILTER (WHERE p.width>0 AND p.height>0 AND p.height*10>p.width*11),
	  (SELECT COUNT(*) FROM artworks a WHERE a.artist_id=c.id AND a.kind<>'manga' AND a.rating='unknown'),
	  (SELECT COUNT(*) FROM artworks a WHERE a.artist_id=c.id AND a.kind<>'manga' AND a.ai_status='unknown'),
	  (SELECT COUNT(*) FROM artworks a INDEXED BY artworks_artist
	   CROSS JOIN image_pages p ON p.illust_id=a.id
	   JOIN artists ar ON ar.id=c.id WHERE a.artist_id=c.id AND `+where+`),
	  (SELECT COUNT(*) FROM artworks a WHERE a.artist_id=c.id AND a.kind<>'manga')
	 FROM changed c
	 LEFT JOIN artworks a INDEXED BY artworks_artist ON a.artist_id=c.id AND a.kind<>'manga'
	 LEFT JOIN image_pages p ON p.illust_id=a.id
	 GROUP BY c.id`, args...)
	return err
}

func (s *Store) CatalogOverview(ctx context.Context) (domain.CatalogOverview, error) {
	return readCatalogOverview(ctx, s.adminReadDB)
}

func readCatalogOverview(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (domain.CatalogOverview, error) {
	var overview domain.CatalogOverview
	err := db.QueryRowContext(ctx, `SELECT
	 (SELECT COUNT(*) FROM accounts WHERE deleted=0),
	 (SELECT COUNT(*) FROM artists WHERE review_status IN ('approved','blocked')),
	 (SELECT COUNT(*) FROM artists WHERE review_status='blocked'),
	 (SELECT COUNT(*) FROM artists WHERE review_status='approved' AND collection_enabled=1)`).Scan(
		&overview.Accounts, &overview.LibraryArtists, &overview.BlockedArtists, &overview.CollectingArtists,
	)
	return overview, err
}
