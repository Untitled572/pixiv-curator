package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

const artistTagsCTEs = `, recent AS MATERIALIZED (
 SELECT w.id,w.artist_id,ROW_NUMBER() OVER(PARTITION BY w.artist_id ORDER BY COALESCE(w.published_at,0) DESC,w.id DESC) AS rn
 FROM selected_artists a CROSS JOIN artworks w INDEXED BY artworks_artist ON w.artist_id=a.id WHERE w.kind<>'manga'
), automatic_counts AS (
 SELECT r.artist_id,t.normalized_name,t.display_name,COUNT(*) AS n
 FROM recent r CROSS JOIN artwork_tags at ON at.illust_id=r.id JOIN tags t ON t.id=at.tag_id
 WHERE r.rn<=100 GROUP BY r.artist_id,t.normalized_name,t.display_name
), automatic_ranked AS (
 SELECT artist_id,normalized_name,display_name,ROW_NUMBER() OVER(PARTITION BY artist_id ORDER BY n DESC,normalized_name) AS tag_rank
 FROM automatic_counts
), effective_tags AS MATERIALIZED (
 SELECT o.artist_id,TRIM(j.value) AS display_name,CAST(j.key AS INTEGER) AS tag_order
 FROM selected_artists a CROSS JOIN artist_tag_overrides o ON o.artist_id=a.id,json_each(o.tags_json) j
 UNION ALL
 SELECT ar.artist_id,ar.display_name,ar.tag_rank AS tag_order FROM automatic_ranked ar
 WHERE ar.tag_rank<=8 AND NOT EXISTS(SELECT 1 FROM artist_tag_overrides o WHERE o.artist_id=ar.artist_id)
)`

const libraryArtistFilter = ` FROM artists a WHERE a.review_status IN ('approved','blocked')
 AND (?='' OR EXISTS(SELECT 1 FROM account_artists aa JOIN accounts ac ON ac.id=aa.account_id WHERE aa.artist_id=a.id AND aa.account_id=? AND ac.deleted=0))
 AND CASE ? WHEN '' THEN 1 WHEN 'trimmed' THEN (
   a.trimmed_at IS NOT NULL OR EXISTS (
     SELECT 1 FROM artworks w WHERE w.artist_id=a.id AND w.kind<>'manga' AND w.retained_page_indices IS NOT NULL
   )
 ) ELSE a.collection_enabled=CAST(? AS INTEGER) END`

// ArtistTagPage returns the legacy keyset page, including one extra row when present.
func (s *Store) ArtistTagPage(ctx context.Context, tag, accountID string, after int64, limit int) ([]domain.Artist, error) {
	return s.ArtistTagPageFiltered(ctx, tag, accountID, "", after, limit)
}

// ArtistTagPageFiltered applies an optional collection filter ("1", "0", or "trimmed").
func (s *Store) ArtistTagPageFiltered(ctx context.Context, tag, accountID, collectionEnabled string, after int64, limit int) ([]domain.Artist, error) {
	if after < 0 || limit < 1 || limit > 200 || strings.TrimSpace(tag) != tag || strings.TrimSpace(accountID) != accountID || !validCollectionFilter(collectionEnabled) {
		return nil, domain.ErrInvalid
	}
	items, err := s.artistTagQuery(ctx, tag, accountID, collectionEnabled, after, 0, limit+1)
	return items, err
}

// ArtistTagPageStats returns a stable page plus filtered and full library counts.
func (s *Store) ArtistTagPageStats(ctx context.Context, tag, accountID string, page, pageSize int) ([]domain.Artist, int64, int64, int, string, error) {
	return s.ArtistTagPageStatsFiltered(ctx, tag, accountID, "", page, pageSize)
}

// ArtistTagPageStatsFiltered returns a filtered page while libraryTotal remains the full catalog count.
func (s *Store) ArtistTagPageStatsFiltered(ctx context.Context, tag, accountID, collectionEnabled string, page, pageSize int) ([]domain.Artist, int64, int64, int, string, error) {
	return s.ArtistLibraryPage(ctx, tag, accountID, collectionEnabled, "", "", page, pageSize)
}

// ArtistLibraryPage returns a numbered page with optional UID search and ordering.
func (s *Store) ArtistLibraryPage(ctx context.Context, tag, accountID, collectionEnabled, uid, order string, page, pageSize int) ([]domain.Artist, int64, int64, int, string, error) {
	if page < 1 || pageSize < 1 || pageSize > 200 || strings.TrimSpace(tag) != tag || strings.TrimSpace(accountID) != accountID || !validCollectionFilter(collectionEnabled) {
		return nil, 0, 0, 0, "", domain.ErrInvalid
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset/pageSize != page-1 || offset > int(^uint(0)>>1)-pageSize {
		return nil, 0, 0, 0, "", domain.ErrInvalid
	}
	sortExpr, direction := "a.id", "ASC"
	switch order {
	case "":
		if collectionEnabled == "trimmed" {
			sortExpr, direction = "COALESCE(a.trimmed_at, 0)", "DESC"
		}
	case "created_asc", "created_desc":
		sortExpr = "a.created_at"
	case "artworks_asc", "artworks_desc":
		sortExpr = "(SELECT COUNT(*) FROM artworks w WHERE w.artist_id=a.id AND w.kind<>'manga')"
	default:
		return nil, 0, 0, 0, "", domain.ErrInvalid
	}
	if strings.HasSuffix(order, "_desc") {
		direction = "DESC"
	}
	where := libraryArtistFilter
	args := []any{accountID, accountID, collectionEnabled, collectionEnabled}
	if uid != "" {
		id, err := strconv.ParseInt(uid, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != uid {
			return nil, 0, 0, 0, "", domain.ErrInvalid
		}
		where += " AND a.id=?"
		args = append(args, id)
	}
	var total, libraryTotal int64
	var items []domain.Artist
	var err error
	if err := s.adminReadDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM artists WHERE review_status IN ('approved','blocked')`).Scan(&libraryTotal); err != nil {
		return nil, 0, 0, 0, "", err
	}
	if tag == "" {
		if err := s.adminReadDB.QueryRowContext(ctx, `SELECT COUNT(*)`+where, args...).Scan(&total); err != nil {
			return nil, 0, 0, 0, "", err
		}
		items, err = s.queryLibraryArtists(ctx, "", where, args, sortExpr, direction, offset, pageSize)
	} else {
		matches, err := s.queryLibraryArtists(ctx, tag, where, args, sortExpr, direction, 0, 0)
		if err != nil {
			return nil, 0, 0, 0, "", err
		}
		total = int64(len(matches))
		if offset < len(matches) {
			end := min(offset+pageSize, len(matches))
			items = matches[offset:end]
		} else {
			items = []domain.Artist{}
		}
	}
	if err != nil {
		return nil, 0, 0, 0, "", err
	}
	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}
	next := ""
	if order == "" && page < totalPages && len(items) > 0 {
		next = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return items, total, libraryTotal, totalPages, next, nil
}

func (s *Store) artistTagQuery(ctx context.Context, tag, accountID, collectionEnabled string, after int64, offset, limit int) ([]domain.Artist, error) {
	where := libraryArtistFilter + " AND a.id>?"
	args := []any{accountID, accountID, collectionEnabled, collectionEnabled, after}
	return s.queryLibraryArtists(ctx, tag, where, args, "a.id", "ASC", offset, limit)
}

func (s *Store) queryLibraryArtists(ctx context.Context, tag, where string, args []any, sortExpr, direction string, offset, limit int) ([]domain.Artist, error) {
	paged := tag == "" && limit > 0
	orderBy := " ORDER BY a.sort_value " + direction + ",a.id ASC"
	query := `WITH selected_artists AS MATERIALIZED (
 SELECT a.id,a.name,a.account,a.avatar_url,a.review_status,a.collection_enabled,a.remote_followed,` + sortExpr + " AS sort_value" + where
	if paged {
		query += " ORDER BY sort_value " + direction + ",a.id ASC LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}
	query += ")" + artistTagsCTEs + ` SELECT a.id,a.name,a.account,a.avatar_url,a.review_status,a.collection_enabled,a.remote_followed,
 COALESCE((SELECT json_group_array(display_name) FROM (SELECT display_name FROM effective_tags e WHERE e.artist_id=a.id ORDER BY e.tag_order)), '[]')
 FROM selected_artists a` + orderBy
	rows, err := s.adminReadDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.Artist, 0, max(limit, 0))
	for rows.Next() {
		var a domain.Artist
		var rawTags string
		if err := rows.Scan(&a.ID, &a.Name, &a.Account, &a.AvatarURL, &a.ReviewStatus, &a.CollectionEnabled, &a.RemoteFollowed, &rawTags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rawTags), &a.Tags); err != nil {
			return nil, err
		}
		if a.Tags == nil {
			a.Tags = []string{}
		}
		items = append(items, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if tag != "" {
		want := strings.ToLower(tag)
		matched := items[:0]
		for _, artist := range items {
			for _, candidate := range artist.Tags {
				if strings.ToLower(candidate) == want {
					matched = append(matched, artist)
					break
				}
			}
		}
		items = matched
	}
	if !paged {
		if offset >= len(items) {
			return []domain.Artist{}, nil
		}
		end := len(items)
		if limit > 0 && end > offset+limit {
			end = offset + limit
		}
		return items[offset:end], nil
	}
	return items, nil
}

func validCollectionFilter(value string) bool {
	return value == "" || value == "0" || value == "1" || value == "trimmed"
}

// SetArtistTagOverride sets a manual value, including an explicit empty list.
func (s *Store) SetArtistTagOverride(ctx context.Context, artistID int64, tags []string) error {
	if artistID <= 0 || len(tags) > 64 {
		return domain.ErrInvalid
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM artists WHERE id=?`, artistID).Scan(&exists); err == sql.ErrNoRows {
		return domain.ErrNotFound
	} else if err != nil {
		return err
	}
	clean := make([]string, 0, len(tags))
	seen := map[string]bool{}
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		key := strings.ToLower(t)
		if t == "" || len([]rune(t)) > 80 {
			return domain.ErrInvalid
		}
		if !seen[key] {
			clean = append(clean, t)
			seen[key] = true
		}
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO artist_tag_overrides(artist_id,tags_json,updated_at) VALUES(?,?,?) ON CONFLICT(artist_id) DO UPDATE SET tags_json=excluded.tags_json,updated_at=excluded.updated_at`, artistID, string(raw), time.Now().UnixMilli())
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return domain.ErrNotFound
	}
	return nil
}

// ClearArtistTagOverride restores automatic tags.
func (s *Store) ClearArtistTagOverride(ctx context.Context, artistID int64) error {
	if artistID <= 0 {
		return domain.ErrInvalid
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM artist_tag_overrides WHERE artist_id=?`, artistID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var exists int
		if e := s.db.QueryRowContext(ctx, `SELECT 1 FROM artists WHERE id=?`, artistID).Scan(&exists); e == sql.ErrNoRows {
			return domain.ErrNotFound
		} else if e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) ArtistTags(ctx context.Context) ([]string, error) {
	return s.ArtistTagsSearch(ctx, "", 0)
}

// ArtistTagsSearch returns case-insensitive tag matches in stable order. A zero
// limit means unlimited; the query reads the normalized tag catalog directly
// and does not calculate per-artist automatic tags.
func (s *Store) ArtistTagsSearch(ctx context.Context, query string, limit int) ([]string, error) {
	if limit < 0 || limit > 100 {
		return nil, domain.ErrInvalid
	}
	needle := strings.ToLower(query)
	manualTags := map[string]string{}
	manual, err := s.adminReadDB.QueryContext(ctx, `SELECT tags_json FROM artist_tag_overrides`)
	if err != nil {
		return nil, err
	}
	for manual.Next() {
		var raw string
		if err = manual.Scan(&raw); err != nil {
			manual.Close()
			return nil, err
		}
		var tags []string
		if err = json.Unmarshal([]byte(raw), &tags); err != nil {
			manual.Close()
			return nil, err
		}
		for _, tag := range tags {
			normalized := strings.ToLower(tag)
			if needle == "" || strings.Contains(normalized, needle) {
				manualTags[normalized] = tag
			}
		}
	}
	if err = manual.Err(); err != nil {
		manual.Close()
		return nil, err
	}
	if err = manual.Close(); err != nil {
		return nil, err
	}

	sqlQuery := `SELECT normalized_name,display_name FROM tags`
	args := []any{}
	if needle != "" {
		sqlQuery += ` WHERE instr(normalized_name,?)>0`
		args = append(args, needle)
	}
	sqlQuery += ` ORDER BY normalized_name`
	if limit > 0 {
		sqlQuery += ` LIMIT ?`
		args = append(args, limit+len(manualTags))
	}
	rows, err := s.adminReadDB.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]string, len(manualTags))
	for rows.Next() {
		var normalized, display string
		if err = rows.Scan(&normalized, &display); err != nil {
			rows.Close()
			return nil, err
		}
		seen[normalized] = display
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	for normalized, display := range manualTags {
		seen[normalized] = display
	}

	out := make([]string, 0, len(seen))
	for _, tag := range seen {
		out = append(out, tag)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
