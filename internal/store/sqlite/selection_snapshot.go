package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

const (
	snapRatingSafe    uint8 = 1 << 0
	snapRatingR18     uint8 = 1 << 1
	snapRatingR18G    uint8 = 1 << 2
	snapRatingUnknown uint8 = 1 << 3
	snapRatingAll     uint8 = snapRatingSafe | snapRatingR18 | snapRatingR18G | snapRatingUnknown

	snapAINonAI   uint8 = 1 << 0
	snapAIAI      uint8 = 1 << 1
	snapAIUnknown uint8 = 1 << 2
	snapAIAll     uint8 = snapAINonAI | snapAIAI | snapAIUnknown

	snapOrientAny       uint8 = 1 << 0
	snapOrientLandscape uint8 = 1 << 1
	snapOrientPortrait  uint8 = 1 << 2
	snapOrientSquare    uint8 = 1 << 3
)

type snapshotPageKey struct {
	illust int64
	page   int
}

// snapshotPage stores a compact pointer-free page record (4 bytes).
type snapshotPage struct {
	index  uint16
	orient uint8
}

// snapshotFlatWork stores a compact pointer-free artwork record grouped
// contiguously by artist inside selectionSnapshot.works.
type snapshotFlatWork struct {
	id         int64
	artist     int64
	created    int64
	published  int64
	bookmarks  int64 // -1 when NULL
	views      int64 // -1 when NULL
	pageStart  uint32
	pageEnd    uint32
	pageCount  uint16
	rating     uint8
	ai         uint8
	orientMask uint8
}

type snapshotArtist struct {
	id        int64
	workStart uint32
	workEnd   uint32
}

// selectionSnapshot is immutable after publication. All records are stored in
// pointer-free contiguous slices to minimize RSS and Go GC overhead on small hosts.
type selectionSnapshot struct {
	revision int64
	builtAt  time.Time
	artists  []snapshotArtist
	works    []snapshotFlatWork
	pages    []snapshotPage
}

func encodeRatingBit(v string) uint8 {
	switch v {
	case "safe":
		return snapRatingSafe
	case "r18":
		return snapRatingR18
	case "r18g":
		return snapRatingR18G
	default:
		return snapRatingUnknown
	}
}

func encodeAIBit(v string) uint8 {
	switch v {
	case "non_ai":
		return snapAINonAI
	case "ai":
		return snapAIAI
	default:
		return snapAIUnknown
	}
}

func allowedRatingMask(allowed []string) uint8 {
	if allowed == nil {
		return snapRatingAll
	}
	var mask uint8
	for _, v := range allowed {
		mask |= encodeRatingBit(v)
	}
	return mask
}

func allowedAIMask(allowed []string) uint8 {
	if allowed == nil {
		return snapAIAll
	}
	var mask uint8
	for _, v := range allowed {
		mask |= encodeAIBit(v)
	}
	return mask
}

func orientationBit(orientation string) uint8 {
	switch orientation {
	case "landscape":
		return snapOrientLandscape
	case "portrait":
		return snapOrientPortrait
	case "square":
		return snapOrientSquare
	default:
		return snapOrientAny
	}
}

func (snap *selectionSnapshot) countPages(orientation string, artistID, illustID int64) int {
	if snap == nil {
		return 0
	}
	ob := orientationBit(orientation)
	for _, a := range snap.artists {
		if a.id != artistID {
			continue
		}
		for i := a.workStart; i < a.workEnd; i++ {
			w := &snap.works[i]
			if w.id != illustID {
				continue
			}
			if ob == snapOrientAny {
				return int(w.pageEnd - w.pageStart)
			}
			count := 0
			for p := w.pageStart; p < w.pageEnd; p++ {
				if snap.pages[p].orient == ob {
					count++
				}
			}
			return count
		}
	}
	return 0
}

// StartSelectionSnapshots starts one refresh worker bound to ctx. Calling it
// more than once is harmless. A one-slot channel coalesces bursts of updates.
func (s *Store) StartSelectionSnapshots(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	started := false
	s.selectionSnapshotOnce.Do(func() {
		started = true
		go func() {
			defer close(done)
			reader, err := sql.Open("sqlite", s.selectionSnapshotDSN)
			if err != nil {
				return
			}
			defer reader.Close()
			reader.SetMaxOpenConns(1)
			const rebuildInterval = 3 * time.Minute
			ticker := time.NewTicker(rebuildInterval)
			defer ticker.Stop()
			s.rebuildSelectionSnapshotWith(ctx, reader)
			lastBuild := time.Now()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-s.selectionSnapshotRefresh:
					if time.Since(lastBuild) < rebuildInterval {
						continue
					}
				}
				s.rebuildSelectionSnapshotWith(ctx, reader)
				lastBuild = time.Now()
			}
		}()
	})
	if !started {
		close(done)
	}
	return done
}

func (s *Store) RequestSelectionSnapshotRefresh() {
	select {
	case s.selectionSnapshotRefresh <- struct{}{}:
	default:
	}
}

func (s *Store) rebuildSelectionSnapshot(ctx context.Context) {
	s.rebuildSelectionSnapshotWith(ctx, s.db)
}

func (s *Store) rebuildSelectionSnapshotWith(ctx context.Context, reader *sql.DB) {
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return
	}
	defer tx.Rollback()
	var revision int64
	if err = tx.QueryRowContext(ctx, `SELECT revision FROM selection_catalog_revision WHERE id=1`).Scan(&revision); err != nil {
		return
	}
	if current := s.selectionSnapshot.Load(); current != nil && current.revision == revision {
		return
	}
	// Driving from artists_review -> artworks_artist -> image_pages naturally emits
	// rows grouped contiguously by artist_id and artwork id without a temp B-tree sort.
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.artist_id,p.page_index,p.width,p.height,a.created_at,COALESCE(a.published_at,0),a.bookmarks,a.views,a.rating,a.ai_status,a.page_count
 FROM artists ar
 CROSS JOIN artworks a INDEXED BY artworks_artist ON a.artist_id=ar.id
 CROSS JOIN image_pages p ON p.illust_id=a.id
 WHERE ar.review_status='approved' AND ar.collection_enabled=1 AND a.visible=1 AND a.metadata_state='complete' AND a.kind='illust' AND p.media_state='indexed'`)
	if err != nil {
		return
	}
	next := &selectionSnapshot{
		builtAt:  time.Now(),
		revision: revision,
		artists:  make([]snapshotArtist, 0, 1024),
		works:    make([]snapshotFlatWork, 0, 16384),
		pages:    make([]snapshotPage, 0, 32768),
	}
	var curArtist int64 = -1
	var curWork int64 = -1
	for rows.Next() {
		var id, artist int64
		var page, width, height, pageCount int
		var created, published int64
		var rating, ai string
		var bookmarks, views sql.NullInt64
		if err = rows.Scan(&id, &artist, &page, &width, &height, &created, &published, &bookmarks, &views, &rating, &ai, &pageCount); err != nil {
			rows.Close()
			return
		}
		if page < 0 || page > 65535 {
			continue
		}
		if artist != curArtist {
			if len(next.artists) > 0 {
				next.artists[len(next.artists)-1].workEnd = uint32(len(next.works))
			}
			next.artists = append(next.artists, snapshotArtist{
				id:        artist,
				workStart: uint32(len(next.works)),
			})
			curArtist = artist
			curWork = -1
		}
		if id != curWork {
			bm := int64(-1)
			if bookmarks.Valid {
				bm = bookmarks.Int64
			}
			vw := int64(-1)
			if views.Valid {
				vw = views.Int64
			}
			pc := uint16(0)
			if pageCount > 0 {
				if pageCount > 65535 {
					pc = 65535
				} else {
					pc = uint16(pageCount)
				}
			}
			next.works = append(next.works, snapshotFlatWork{
				id:         id,
				artist:     artist,
				created:    created,
				published:  published,
				bookmarks:  bm,
				views:      vw,
				pageStart:  uint32(len(next.pages)),
				pageEnd:    uint32(len(next.pages)),
				pageCount:  pc,
				rating:     encodeRatingBit(rating),
				ai:         encodeAIBit(ai),
				orientMask: snapOrientAny,
			})
			curWork = id
		}
		orient := uint8(0)
		if width > 0 && height > 0 {
			if int64(width)*10 > int64(height)*11 {
				orient = snapOrientLandscape
			} else if int64(height)*10 > int64(width)*11 {
				orient = snapOrientPortrait
			} else {
				orient = snapOrientSquare
			}
		}
		next.pages = append(next.pages, snapshotPage{index: uint16(page), orient: orient})
		w := &next.works[len(next.works)-1]
		w.pageEnd = uint32(len(next.pages))
		w.orientMask |= orient
	}
	if len(next.artists) > 0 {
		next.artists[len(next.artists)-1].workEnd = uint32(len(next.works))
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return
	}
	if err = rows.Close(); err != nil {
		return
	}
	if err = tx.Commit(); err != nil {
		return
	}
	s.selectionSnapshot.Store(next)
}

func (s *Store) loadUsableSnapshot(ctx context.Context, tx *sql.Tx, rules domain.SelectionRules, artistID int64, accountID string) (*selectionSnapshot, bool, bool, error) {
	snap := s.selectionSnapshot.Load()
	orientation := normalizedOrientation(rules.Orientation)
	if snap == nil || rules.OrientationFallback != "" || (orientation != "any" && orientation != "landscape" && orientation != "portrait" && orientation != "square") {
		return nil, false, false, nil
	}
	if artistID != 0 || accountID != "" || rules.MinWidth != 0 || rules.MinHeight != 0 || len(rules.IncludeTags) != 0 || len(rules.ExcludeTags) != 0 {
		return nil, false, false, nil
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM selection_catalog_revision WHERE id=1`).Scan(&revision); err != nil {
		return nil, false, false, err
	}
	stale := revision != snap.revision
	if stale {
		s.RequestSelectionSnapshotRefresh()
		if len(snap.works) < 100 || time.Since(snap.builtAt) >= 6*time.Hour {
			return nil, false, false, nil
		}
	}
	return snap, true, stale, nil
}

// snapshotEligibleWorks expands the compact snapshot into a work map for callers
// and tests that inspect the full candidate set.
func (s *Store) snapshotEligibleWorks(ctx context.Context, tx *sql.Tx, rules domain.SelectionRules, where string, args []any, artistID int64, accountID string, recentIDs []int64) (map[int64]*stratifiedWork, bool, error) {
	snap, ok, stale, err := s.loadUsableSnapshot(ctx, tx, rules, artistID, accountID)
	if err != nil || !ok {
		return nil, ok, err
	}
	return snapshotCommonWorks(ctx, tx, snap, normalizedOrientation(rules.Orientation), rules, recentIDs, stale)
}

func loadSnapshotExclusions(ctx context.Context, tx *sql.Tx, checkLiveArtists bool) (inactiveArtists map[int64]bool, disliked map[snapshotPageKey]bool, dislikedWorks map[int64]bool, excluded map[int64]bool, err error) {
	if checkLiveArtists {
		inactiveArtists = map[int64]bool{}
		rows, qerr := tx.QueryContext(ctx, `SELECT id FROM artists WHERE review_status<>'approved' OR collection_enabled=0`)
		if qerr != nil {
			return nil, nil, nil, nil, qerr
		}
		for rows.Next() {
			var id int64
			if qerr = rows.Scan(&id); qerr != nil {
				rows.Close()
				return nil, nil, nil, nil, qerr
			}
			inactiveArtists[id] = true
		}
		if qerr = rows.Err(); qerr != nil {
			rows.Close()
			return nil, nil, nil, nil, qerr
		}
		rows.Close()
	}
	disliked = map[snapshotPageKey]bool{}
	dislikedWorks = map[int64]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT illust_id,page_index FROM image_feedback WHERE value='dislike'`)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for rows.Next() {
		var id int64
		var page int
		if err = rows.Scan(&id, &page); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		disliked[snapshotPageKey{id, page}] = true
		dislikedWorks[id] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, nil, nil, nil, err
	}
	rows.Close()

	excluded = map[int64]bool{}
	rows, err = tx.QueryContext(ctx, `SELECT illust_id FROM artwork_preferences WHERE value='dislike'`)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		excluded[id] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, nil, nil, nil, err
	}
	rows.Close()
	return inactiveArtists, disliked, dislikedWorks, excluded, nil
}

func snapshotCommonWorks(ctx context.Context, tx *sql.Tx, snap *selectionSnapshot, orientation string, rules domain.SelectionRules, recentIDs []int64, checkLiveArtists bool) (map[int64]*stratifiedWork, bool, error) {
	recent := make(map[int64]bool, len(recentIDs))
	for _, id := range recentIDs {
		recent[id] = true
	}
	inactiveArtists, disliked, dislikedWorks, excluded, err := loadSnapshotExclusions(ctx, tx, checkLiveArtists)
	if err != nil {
		return nil, false, err
	}
	ratingMask := allowedRatingMask(rules.AllowedRatings)
	aiMask := allowedAIMask(rules.AllowedAI)
	ob := orientationBit(orientation)

	works := make(map[int64]*stratifiedWork, len(snap.works))
	backing := make([]stratifiedWork, 0, len(snap.works))
	for _, a := range snap.artists {
		if inactiveArtists[a.id] {
			continue
		}
		for wi := a.workStart; wi < a.workEnd; wi++ {
			fw := &snap.works[wi]
			if fw.rating&ratingMask == 0 || fw.ai&aiMask == 0 || fw.orientMask&ob == 0 {
				continue
			}
			if recent[fw.id] || excluded[fw.id] {
				continue
			}
			pages := collectSnapshotWorkPages(snap, fw, ob, dislikedWorks[fw.id], disliked)
			if len(pages) == 0 {
				continue
			}
			backing = append(backing, stratifiedWork{
				id: fw.id, artist: fw.artist, created: fw.created,
				bookmarks: sql.NullInt64{Int64: fw.bookmarks, Valid: fw.bookmarks >= 0},
				views:     sql.NullInt64{Int64: fw.views, Valid: fw.views >= 0},
				pages:     pages, multiplier: 1,
			})
			works[fw.id] = &backing[len(backing)-1]
		}
	}
	return works, true, nil
}

func collectSnapshotWorkPages(snap *selectionSnapshot, fw *snapshotFlatWork, ob uint8, hasDislike bool, disliked map[snapshotPageKey]bool) []int {
	pages := make([]int, 0, fw.pageEnd-fw.pageStart)
	for pi := fw.pageStart; pi < fw.pageEnd; pi++ {
		sp := snap.pages[pi]
		if ob != snapOrientAny && sp.orient != ob {
			continue
		}
		if hasDislike && disliked[snapshotPageKey{fw.id, int(sp.index)}] {
			continue
		}
		pages = append(pages, int(sp.index))
	}
	return pages
}
