package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type libraryTagStore interface {
	ArtistLibraryPage(context.Context, string, string, string, string, string, int, int) ([]domain.Artist, int64, int64, int, string, error)
	ArtistTagPageFiltered(context.Context, string, string, string, int64, int) ([]domain.Artist, error)
	ArtistTags(context.Context) ([]string, error)
	ArtistTagsSearch(context.Context, string, int) ([]string, error)
	SetArtistTagOverride(context.Context, int64, []string) error
	ClearArtistTagOverride(context.Context, int64) error
}

type catalogStatsStore interface {
	CatalogStats(context.Context) (domain.CatalogStats, error)
}

const catalogStatsTTL = 30 * time.Second

type catalogStatsCache struct {
	mu                 sync.Mutex
	stats              domain.CatalogStats
	preferencesVersion int64
	validUntil         time.Time
	refreshing         chan struct{}
}

func (c *catalogStatsCache) get(ctx context.Context, store catalogStatsStore, preferencesVersion int64) (domain.CatalogStats, error) {
	for {
		c.mu.Lock()
		if c.preferencesVersion == preferencesVersion && time.Now().Before(c.validUntil) {
			stats := c.stats
			c.mu.Unlock()
			return stats, nil
		}
		if pending := c.refreshing; pending != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return domain.CatalogStats{}, ctx.Err()
			case <-pending:
				continue
			}
		}
		c.refreshing = make(chan struct{})
		c.mu.Unlock()

		stats, err := store.CatalogStats(ctx)

		c.mu.Lock()
		if err == nil {
			c.stats = stats
			c.preferencesVersion = preferencesVersion
			c.validUntil = time.Now().Add(catalogStatsTTL)
		}
		close(c.refreshing)
		c.refreshing = nil
		c.mu.Unlock()
		return stats, err
	}
}

// RegisterLibrary adds the authenticated artist tag management routes.
func RegisterLibrary(mux *http.ServeMux, store libraryTagStore, auth *Auth) {
	var statsCache catalogStatsCache
	protect := func(pattern string, handler http.HandlerFunc) { mux.Handle(pattern, auth.Middleware(handler)) }
	protect("GET /admin/api/library/artists", func(w http.ResponseWriter, r *http.Request) {
		q, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil {
			apiError(w, domain.ErrInvalid)
			return
		}
		for key, values := range q {
			if key != "tag" && key != "account_id" && key != "collection_enabled" && key != "after" && key != "limit" && key != "page" && key != "uid" && key != "sort" || len(values) != 1 {
				apiError(w, domain.ErrInvalid)
				return
			}
		}
		limit := 50
		if q.Get("limit") != "" {
			n, err := strconv.Atoi(q.Get("limit"))
			if err != nil || n < 1 || n > 200 {
				apiError(w, domain.ErrInvalid)
				return
			}
			limit = n
		}
		after := int64(0)
		if q.Get("after") != "" {
			n, err := strconv.ParseInt(q.Get("after"), 10, 64)
			if err != nil || n <= 0 {
				apiError(w, domain.ErrInvalid)
				return
			}
			after = n
		}
		_, hasPage := q["page"]
		_, hasAfter := q["after"]
		if hasPage && hasAfter || !hasPage && (q.Get("uid") != "" || q.Get("sort") != "") {
			apiError(w, domain.ErrInvalid)
			return
		}
		tag, accountID, collectionEnabled := q.Get("tag"), q.Get("account_id"), q.Get("collection_enabled")
		_, hasCollectionFilter := q["collection_enabled"]
		if len(tag) > 160 || len(accountID) > 256 || strings.TrimSpace(tag) != tag || strings.TrimSpace(accountID) != accountID {
			apiError(w, domain.ErrInvalid)
			return
		}
		if hasCollectionFilter && collectionEnabled != "0" && collectionEnabled != "1" && collectionEnabled != "trimmed" {
			apiError(w, domain.ErrInvalid)
			return
		}
		if hasPage {
			page, err := strconv.Atoi(q.Get("page"))
			if err != nil || page < 1 {
				apiError(w, domain.ErrInvalid)
				return
			}
			items, total, libraryTotal, totalPages, next, err := store.ArtistLibraryPage(r.Context(), tag, accountID, collectionEnabled, q.Get("uid"), q.Get("sort"), page, limit)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "library_total": libraryTotal, "page": page, "page_size": limit, "total_pages": totalPages, "next_cursor": next})
			return
		}
		items, err := store.ArtistTagPageFiltered(r.Context(), tag, accountID, collectionEnabled, after, limit)
		if err != nil {
			apiError(w, err)
			return
		}
		next := ""
		if len(items) > limit {
			next = strconv.FormatInt(items[limit-1].ID, 10)
			items = items[:limit]
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
	})
	protect("GET /admin/api/stats/overview", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			apiError(w, domain.ErrInvalid)
			return
		}
		reader, ok := store.(interface {
			CatalogOverview(context.Context) (domain.CatalogOverview, error)
		})
		if !ok {
			apiError(w, domain.ErrNotFound)
			return
		}
		overview, err := reader.CatalogOverview(r.Context())
		if err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, overview)
	})
	protect("GET /admin/api/stats", func(w http.ResponseWriter, r *http.Request) {
		q, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil || len(q) != 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		statsStore, ok := store.(interface {
			catalogStatsStore
			Setting(context.Context, string) (json.RawMessage, int64, error)
		})
		if !ok {
			apiError(w, domain.ErrNotFound)
			return
		}
		_, version, err := statsStore.Setting(r.Context(), "preferences")
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			apiError(w, err)
			return
		}
		stats, err := statsCache.get(r.Context(), statsStore, version)
		if err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})
	protect("GET /admin/api/library/tags", func(w http.ResponseWriter, r *http.Request) {
		q, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil {
			apiError(w, domain.ErrInvalid)
			return
		}
		for key, values := range q {
			if (key != "q" && key != "limit") || len(values) != 1 {
				apiError(w, domain.ErrInvalid)
				return
			}
		}
		limit := 0
		if raw, ok := q["limit"]; ok {
			n, err := strconv.Atoi(raw[0])
			if err != nil || n < 1 || n > 100 {
				apiError(w, domain.ErrInvalid)
				return
			}
			limit = n
		}
		var items []string
		var err error
		if len(q) == 0 {
			items, err = store.ArtistTags(r.Context())
		} else {
			items, err = store.ArtistTagsSearch(r.Context(), q.Get("q"), limit)
		}
		if err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})
	protect("PUT /admin/api/library/artists/{id}/tags", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		var in struct {
			Tags []string `json:"tags"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		if in.Tags == nil {
			apiError(w, domain.ErrInvalid)
			return
		}
		if err = store.SetArtistTagOverride(r.Context(), id, in.Tags); err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tags": in.Tags, "override": true})
	})
	protect("DELETE /admin/api/library/artists/{id}/tags", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		if err = store.ClearArtistTagOverride(r.Context(), id); err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"override": false})
	})
}
