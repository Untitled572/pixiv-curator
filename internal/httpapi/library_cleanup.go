package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type libraryCleanupStore interface {
	LibraryCleanupReview(context.Context) (int64, []domain.LibraryCleanupItem, []string, error)
	NextLibraryCleanup(context.Context, int64) (int64, []domain.LibraryCleanupItem, []string, error)
	KeepLibraryCleanupArtist(context.Context, int64, int64) error
	RemoveLibraryArtist(context.Context, int64) error
}

// RegisterLibraryCleanup mounts the standalone authenticated cleanup endpoints.
func RegisterLibraryCleanup(mux *http.ServeMux, store libraryCleanupStore, auth *Auth) {
	if summaries, ok := store.(interface {
		LibraryArtistSummary(context.Context, int64) (domain.LibraryCleanupSummary, error)
	}); ok {
		mux.Handle("GET /admin/api/library/artists/{id}/summary", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			summary, err := summaries.LibraryArtistSummary(r.Context(), id)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, summary)
		})))
	}
	hasPrevious := func(ctx context.Context) bool {
		if checker, ok := store.(interface {
			HasPreviousLibraryCleanup(context.Context) (bool, error)
		}); ok {
			if has, err := checker.HasPreviousLibraryCleanup(ctx); err == nil {
				return has
			}
		}
		return false
	}
	triggerPrefetch := func(round int64) {
		if prefetcher, ok := store.(interface {
			TriggerLibraryCleanupPrefetch(int64)
		}); ok {
			prefetcher.TriggerLibraryCleanupPrefetch(round)
		}
	}
	mux.Handle("GET /admin/api/library/review", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		round, items, kept, err := store.LibraryCleanupReview(r.Context())
		if err != nil {
			apiError(w, err)
			return
		}
		hasPrev := hasPrevious(r.Context())
		triggerPrefetch(round)
		writeJSON(w, http.StatusOK, map[string]any{"round": round, "items": items, "kept_ids": kept, "has_previous": hasPrev})
	})))
	if previous, ok := store.(interface {
		LibraryCleanupPrevious(context.Context) (int64, []domain.LibraryCleanupItem, []string, error)
	}); ok {
		mux.Handle("GET /admin/api/library/review/previous", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q) != 0 {
				apiError(w, domain.ErrInvalid)
				return
			}
			round, items, kept, err := previous.LibraryCleanupPrevious(r.Context())
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"round": round, "items": items, "kept_ids": kept})
		})))
	}
	mux.Handle("POST /admin/api/library/review/next", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		var in struct {
			Round int64 `json:"round"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		defer cancel()
		round, items, kept, err := store.NextLibraryCleanup(ctx, in.Round)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				writeAPIError(w, http.StatusGatewayTimeout, "REVIEW_NEXT_TIMEOUT")
				return
			}
			apiError(w, err)
			return
		}
		hasPrev := hasPrevious(r.Context())
		triggerPrefetch(round)
		writeJSON(w, http.StatusOK, map[string]any{"round": round, "items": items, "kept_ids": kept, "has_previous": hasPrev})
	})))
	mux.Handle("POST /admin/api/library/artists/{id}/keep", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		var in struct {
			Round int64 `json:"round"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		if err = store.KeepLibraryCleanupArtist(r.Context(), id, in.Round); err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "kept": true})
	})))
	if unkeeping, ok := store.(interface {
		UnkeepLibraryCleanupArtist(context.Context, int64, int64) error
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/unkeep", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q) != 0 {
				apiError(w, domain.ErrInvalid)
				return
			}
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct {
				Round int64 `json:"round"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			if err = unkeeping.UnkeepLibraryCleanupArtist(r.Context(), id, in.Round); err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "kept": false})
		})))
	}
	if trimming, ok := store.(interface {
		TrimLibraryArtistPages(context.Context, int64, int64) (int64, int64, error)
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/trim", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct {
				Round int64 `json:"round"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			before, after, err := trimming.TrimLibraryArtistPages(ctx, id, in.Round)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]int64{"before": before, "after": after})
		})))
	}
	if removing, ok := store.(interface {
		RemoveLibraryArtistLastPages(context.Context, int64, int64) (int64, error)
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/remove-last-pages", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct {
				Round int64 `json:"round"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			removed, err := removing.RemoveLibraryArtistLastPages(ctx, id, in.Round)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]int64{"removed": removed})
		})))
	}
	if pruningOld, ok := store.(interface {
		RemoveLibraryArtistOldArtworks(context.Context, int64, int64) (int64, int64, int64, error)
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/remove-old-artworks", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct {
				Round int64 `json:"round"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			before, after, removedPages, err := pruningOld.RemoveLibraryArtistOldArtworks(ctx, id, in.Round)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]int64{
				"before":        before,
				"after":         after,
				"removed":       before - after,
				"removed_pages": removedPages,
			})
		})))
	}
	if removingDisliked, ok := store.(interface {
		RemoveLibraryArtistDislikedPages(context.Context, int64, int64) (int64, int64, error)
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/remove-disliked-pages", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct {
				Round int64 `json:"round"`
			}
			if !decodeBody(w, r, &in) {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			removedPages, hiddenArtworks, err := removingDisliked.RemoveLibraryArtistDislikedPages(ctx, id, in.Round)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]int64{
				"removed_pages":   removedPages,
				"hidden_artworks": hiddenArtworks,
			})
		})))
	}
	if restoring, ok := store.(interface {
		RestoreLibraryArtistPages(context.Context, int64) (string, error)
	}); ok {
		mux.Handle("POST /admin/api/library/artists/{id}/restore-pages", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil || id <= 0 || r.URL.RawQuery != "" {
				apiError(w, domain.ErrInvalid)
				return
			}
			var in struct{}
			if !decodeBody(w, r, &in) {
				return
			}
			jobID, err := restoring.RestoreLibraryArtistPages(r.Context(), id)
			if err != nil {
				apiError(w, err)
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
		})))
	}
	mux.Handle("POST /admin/api/library/artists/{id}/remove", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		var in struct {
			NotInterested bool   `json:"not_interested"`
			Round         *int64 `json:"round"`
		}
		if r.ContentLength != 0 {
			if !decodeBody(w, r, &in) {
				return
			}
		}
		if in.Round != nil && *in.Round <= 0 {
			apiError(w, domain.ErrInvalid)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if in.NotInterested || in.Round != nil {
			extended, ok := store.(interface {
				RemoveLibraryArtistWithDecision(context.Context, int64, bool, ...int64) error
			})
			if !ok {
				apiError(w, domain.ErrInvalid)
				return
			}
			if in.Round != nil {
				err = extended.RemoveLibraryArtistWithDecision(ctx, id, in.NotInterested, *in.Round)
			} else {
				err = extended.RemoveLibraryArtistWithDecision(ctx, id, in.NotInterested)
			}
		} else {
			err = store.RemoveLibraryArtist(ctx, id)
		}
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				writeAPIError(w, http.StatusGatewayTimeout, "REMOVE_TIMEOUT")
				return
			}
			apiError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "review_status": "approved", "collection_enabled": false})
	})))
}
