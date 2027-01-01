package httpapi

import (
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Untitled572/pixiv-curator/internal/app"
	"github.com/Untitled572/pixiv-curator/internal/domain"
	"github.com/Untitled572/pixiv-curator/internal/media"
)

func RegisterImages(mux *http.ServeMux, s *app.Images, p *media.Proxy, auth *Auth) {
	forward := func(w http.ResponseWriter, r *http.Request, page domain.SelectedPage, preview bool, size string, generation uint64) {
		if p == nil {
			writeAPIError(w, http.StatusServiceUnavailable, "NOT_READY")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		var err error
		var width, height int
		original := preview && size == "original"
		large := size == "large"
		if preview && !original && !large && page.PreviewIsThumbnail {
			err = p.ForwardPreviewAtGeneration(w, r, page.PreviewURL, generation)
		} else {
			target := page.OriginalURL
			if large {
				target = domain.LargePreviewURL(page.PreviewURL, page.OriginalURL)
			} else if preview && !original {
				target = page.PreviewURL
			}
			var observe func(int, int)
			if target == page.OriginalURL && (page.Width == 0 || page.Height == 0) {
				observe = func(w, h int) { width, height = w, h }
			}
			err = p.ForwardWithDimensions(w, r, target, observe)
		}
		if err == nil {
			if r.Method == http.MethodGet {
				s.ObserveTransfer(page, width, height)
			}
			return
		}
		var upstream *media.Error
		if errors.As(err, &upstream) {
			if upstream.Started {
				panic(http.ErrAbortHandler)
			}
			if upstream.Code == "MEDIA_UNAVAILABLE" {
				_ = s.Repair(r.Context(), page.IllustID)
			}
			writeAPIError(w, http.StatusBadGateway, upstream.Code)
			return
		}
		writeAPIError(w, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE")
	}
	mux.HandleFunc("GET /random", func(w http.ResponseWriter, r *http.Request) {
		req, err := selectionQuery(r)
		if err != nil {
			apiError(w, err)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Allow", http.MethodGet)
			writeAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
			return
		}
		req.DeliveryMode = r.URL.Query().Get("delivery")
		out, err := s.Select(r.Context(), req)
		if err != nil {
			imageError(w, err)
			return
		}
		out.URL = preserveSelectionOptions(out.URL, r.URL.Query())
		out.URL = withSelectionID(out.URL, out.SelectionID)
		if r.URL.Query().Get("delivery") == "original" {
			out.URL = out.OriginalURL
		}
		switch r.URL.Query().Get("format") {
		case "image":
			forward(w, r, out.SelectedPage, false, "", 0)
		case "redirect":
			http.Redirect(w, r, out.URL, http.StatusFound)
		default:
			writeJSON(w, http.StatusOK, out)
		}
	})
	resolve := func(preview bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil {
				apiError(w, domain.ErrInvalid)
				return
			}
			format := "json"
			if preview {
				format = "stream"
			}
			var req domain.SelectionRequest
			if !preview {
				req, err = selectionQuery(r)
				if err != nil {
					apiError(w, err)
					return
				}
			}
			for key, values := range query {
				allowed := !preview || key == "format" || key == "size"
				if preview && (len(values) != 1 || !allowed) {
					apiError(w, domain.ErrInvalid)
					return
				}
			}
			if values, present := query["format"]; present {
				format = values[0]
			}
			delivery := query.Get("delivery")
			size := query.Get("size")
			if preview && size != "" && size != "thumbnail" && size != "large" && size != "original" {
				apiError(w, domain.ErrInvalid)
				return
			}
			if format != "json" && format != "redirect" && !(preview && format == "stream") && !(!preview && format == "image") {
				apiError(w, domain.ErrInvalid)
				return
			}
			if !validDelivery(query, format) {
				apiError(w, domain.ErrInvalid)
				return
			}
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				apiError(w, domain.ErrInvalid)
				return
			}
			index, err := strconv.Atoi(r.PathValue("page"))
			if err != nil {
				apiError(w, domain.ErrInvalid)
				return
			}
			original := preview && size == "original"
			large := preview && size == "large"
			var generation uint64
			if p != nil {
				generation = p.PreviewCacheGeneration()
			}
			var page domain.SelectedPage
			if preview {
				page, err = s.AdminPreviewPage(r.Context(), id, index, original)
			} else {
				page, err = s.PageWithRequest(r.Context(), id, index, req)
			}
			if err != nil {
				imageError(w, err)
				return
			}
			if format == "stream" || format == "image" {
				if !preview {
					page.SelectionID = query.Get("selection_id")
				}
				forward(w, r, page, preview, size, generation)
				return
			}
			if preview {
				previewURL := page.PreviewURL
				if original {
					previewURL = page.OriginalURL
				} else if large {
					previewURL = domain.LargePreviewURL(page.PreviewURL, page.OriginalURL)
					page.OriginalURL = ""
				} else {
					page.OriginalURL = ""
				}
				if format == "redirect" {
					http.Redirect(w, r, previewURL, http.StatusFound)
					return
				}
				writeJSON(w, http.StatusOK, struct {
					domain.SelectedPage
					URL string `json:"url"`
				}{SelectedPage: page, URL: previewURL})
				return
			}
			out := s.Result(page)
			out.URL = preserveSelectionOptions(out.URL, query)
			out.URL = withSelectionID(out.URL, query.Get("selection_id"))
			if delivery == "original" {
				out.URL = out.OriginalURL
			}
			if format == "redirect" {
				http.Redirect(w, r, out.URL, http.StatusFound)
				return
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
	mux.HandleFunc("GET /i/{id}/{page}", resolve(false))
	mux.Handle("GET /admin/api/previews/{id}/{page}", auth.Middleware(resolve(true)))
	mux.Handle("GET /admin/api/settings/preferences", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rules, v, err := s.Preferences(r.Context())
		if err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"rules": rules, "version": v})
	})))
	mux.Handle("PUT /admin/api/settings/preferences", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Rules   domain.SelectionRules `json:"rules"`
			Version int64                 `json:"version"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		if err := s.PutPreferences(r.Context(), in.Rules, in.Version); err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, 200, map[string]int64{"version": in.Version + 1})
	})))
	mux.Handle("PUT /admin/api/preferences/artworks/{id}", auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			apiError(w, domain.ErrInvalid)
			return
		}
		var in struct {
			Value string `json:"value"`
		}
		if !decodeBody(w, r, &in) {
			return
		}
		if err = s.SetPreference(r.Context(), id, in.Value); err != nil {
			apiError(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"value": in.Value})
	})))
}

func withSelectionID(target, selectionID string) string {
	if selectionID == "" {
		return target
	}
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	q.Set("selection_id", selectionID)
	u.RawQuery = q.Encode()
	return u.String()
}

// preserveSelectionOptions carries explicit filters to the same fixed identity.
func preserveSelectionOptions(target string, source url.Values) string {
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	for key, values := range source {
		if key == "format" || key == "delivery" || key == "collection" || key == "selection_id" {
			continue
		}
		q[key] = values
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// validDelivery keeps direct-origin URLs available only as an explicit opt-in.
func validDelivery(q url.Values, format string) bool {
	values, present := q["delivery"]
	if !present {
		return true
	}
	if len(values) != 1 || (values[0] != "proxy" && values[0] != "original") {
		return false
	}
	return values[0] != "original" || (format != "image" && format != "stream")
}

func selectionQuery(r *http.Request) (domain.SelectionRequest, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	out := domain.SelectionRequest{Overrides: map[string]bool{}}
	if err != nil {
		return out, domain.ErrInvalid
	}
	for k, v := range q {
		out.Overrides[k] = true
		switch k {
		case "included_tags", "excluded_tags":
		case "selection_id":
			if r.PathValue("id") == "" || len(v) != 1 || len(v[0]) != 32 {
				return out, domain.ErrInvalid
			}
			if _, err := hex.DecodeString(v[0]); err != nil {
				return out, domain.ErrInvalid
			}
		case "size":
			if r.PathValue("id") == "" || len(v) != 1 || (v[0] != "original" && v[0] != "large") {
				return out, domain.ErrInvalid
			}
		case "delivery", "format", "collection", "orientation", "orientation_fallback", "r18", "ai_type", "exclude_manga", "min_width", "min_height", "user_id", "strategy", "account_id":
			if len(v) != 1 {
				return out, domain.ErrInvalid
			}
		default:
			return out, domain.ErrInvalid
		}
	}
	if v, ok := q["format"]; ok && v[0] != "json" && v[0] != "redirect" && v[0] != "image" {
		return out, domain.ErrInvalid
	}
	if v, ok := q["collection"]; ok && v[0] != "preferred" {
		return out, domain.ErrInvalid
	}
	if !validDelivery(q, q.Get("format")) {
		return out, domain.ErrInvalid
	}
	out.Orientation = q.Get("orientation")
	out.OrientationFallback = q.Get("orientation_fallback")
	out.Strategy = q.Get("strategy")
	for _, key := range []string{"orientation", "orientation_fallback", "strategy"} {
		if values, present := q[key]; present && values[0] == "" {
			return out, domain.ErrInvalid
		}
	}
	if v, ok := q["r18"]; ok {
		switch v[0] {
		case "0":
			out.AllowedRatings = []string{"safe"}
		case "1":
			out.AllowedRatings = []string{"r18", "r18g"}
		case "unknown":
			out.AllowedRatings = []string{"unknown"}
		case "safe_or_unknown":
			out.AllowedRatings = []string{"safe", "unknown"}
		case "adult_or_unknown":
			out.AllowedRatings = []string{"r18", "r18g", "unknown"}
		case "2":
			out.AllowedRatings = []string{"safe", "r18", "r18g"}
		default:
			return out, domain.ErrInvalid
		}
	}
	if v, ok := q["ai_type"]; ok {
		switch v[0] {
		case "0":
			out.AllowedAI = []string{"non_ai"}
		case "1":
			out.AllowedAI = []string{"ai"}
		case "unknown":
			out.AllowedAI = []string{"unknown"}
		case "non_ai_or_unknown":
			out.AllowedAI = []string{"non_ai", "unknown"}
		case "ai_or_unknown":
			out.AllowedAI = []string{"ai", "unknown"}
		case "any":
			out.AllowedAI = []string{"non_ai", "ai"}
		default:
			return out, domain.ErrInvalid
		}
	}
	if v, ok := q["exclude_manga"]; ok {
		switch v[0] {
		case "0":
			out.ExcludeManga = false
		case "1":
			out.ExcludeManga = true
		default:
			return out, domain.ErrInvalid
		}
	}
	for k, target := range map[string]*int{"min_width": &out.MinWidth, "min_height": &out.MinHeight} {
		if v, ok := q[k]; ok {
			*target, err = strconv.Atoi(v[0])
			if err != nil || *target <= 0 {
				return out, domain.ErrInvalid
			}
		}
	}
	if v, ok := q["user_id"]; ok {
		out.ArtistID, err = strconv.ParseInt(v[0], 10, 64)
		if err != nil || out.ArtistID <= 0 {
			return out, domain.ErrInvalid
		}
	}
	if v, ok := q["account_id"]; ok {
		if len(v[0]) == 0 || len(v[0]) > 64 || !safeAccountID(v[0]) {
			return out, domain.ErrInvalid
		}
		out.AccountID = v[0]
	}
	for _, group := range q["included_tags"] {
		tags := strings.Split(group, "|")
		for i := range tags {
			tags[i] = strings.ToLower(strings.TrimSpace(tags[i]))
		}
		out.IncludeTags = append(out.IncludeTags, tags)
	}
	for _, tag := range q["excluded_tags"] {
		out.ExcludeTags = append(out.ExcludeTags, strings.ToLower(strings.TrimSpace(tag)))
	}
	return out, domain.ValidateRules(out.SelectionRules)
}

func safeAccountID(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func imageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrCatalogEmpty):
		writeAPIError(w, 503, "CATALOG_EMPTY")
	case errors.Is(err, domain.ErrNoMatch):
		writeAPIError(w, 404, "NO_MATCH")
	default:
		apiError(w, err)
	}
}
