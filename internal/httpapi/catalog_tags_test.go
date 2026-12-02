package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/app"
	"github.com/Untitled572/pixiv-curator/internal/domain"
	"github.com/Untitled572/pixiv-curator/internal/store/sqlite"
)

func newLibraryHandler(t *testing.T) (*http.ServeMux, *sqlite.Store) {
	t.Helper()
	s, err := sqlite.Open(context.Background(), t.TempDir()+"/library.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	mux := http.NewServeMux()
	RegisterLibrary(mux, s, NewAuth([]byte(adminTestToken), AuthOptions{}))
	return mux, s
}

func libraryRequest(h http.Handler, method, path, body string, authenticated bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if authenticated {
		req.Header.Set("Authorization", "Bearer "+adminTestToken)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLibraryTagRoutesAuthenticateAndRestoreOverride(t *testing.T) {
	h, s := newLibraryHandler(t)
	ctx := context.Background()
	if err := s.UpsertArtist(ctx, domain.Artist{ID: 81, Name: "artist"}, "manual", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.NewCatalog(s).DecideArtist(ctx, 81, "approve"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertArtwork(ctx, domain.Artwork{ID: 82, ArtistID: 81, MetadataState: "complete", Tags: []string{"automatic"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path, body string }{{http.MethodGet, "/admin/api/library/artists", ""}, {http.MethodGet, "/admin/api/library/tags", ""}, {http.MethodPut, "/admin/api/library/artists/81/tags", `{"tags":[]}`}, {http.MethodDelete, "/admin/api/library/artists/81/tags", ""}} {
		if rec := libraryRequest(h, tc.method, tc.path, tc.body, false); rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s %s status=%d", tc.method, tc.path, rec.Code)
		}
	}
	rec := libraryRequest(h, http.MethodPut, "/admin/api/library/artists/81/tags", `{"tags":[]}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty override status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = libraryRequest(h, http.MethodGet, "/admin/api/library/artists?limit=1", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tags":[]`) {
		t.Fatalf("empty override list status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = libraryRequest(h, http.MethodDelete, "/admin/api/library/artists/81/tags", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = libraryRequest(h, http.MethodGet, "/admin/api/library/artists?tag=automatic", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"81"`) {
		t.Fatalf("automatic tag filter status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/library/artists?limit=1&limit=2", "", true); rec.Code != 422 {
		t.Fatalf("duplicate query status=%d", rec.Code)
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/library/artists?page=1&after=81", "", true); rec.Code != 422 {
		t.Fatalf("mixed pagination status=%d", rec.Code)
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/library/artists?page=1", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"library_total":1`) || !strings.Contains(rec.Body.String(), `"total":1`) {
		t.Fatalf("page response status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/stats/overview", "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview status=%d", rec.Code)
	}
	rec = libraryRequest(h, http.MethodGet, "/admin/api/stats/overview", "", true)
	var overview map[string]int64
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &overview) != nil ||
		!reflect.DeepEqual(overview, map[string]int64{"accounts": 0, "library_artists": 1, "blocked_artists": 0, "collecting_artists": 1}) {
		t.Fatalf("overview status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/stats", "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated stats status=%d", rec.Code)
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/stats?extra=1", "", true); rec.Code != 422 {
		t.Fatalf("stats extra parameter status=%d", rec.Code)
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/stats", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"unknown_rating_artworks":1`) {
		t.Fatalf("stats status=%d body=%s", rec.Code, rec.Body.String())
	}
}

type statsSourceFunc func(context.Context) (domain.CatalogStats, error)

func (f statsSourceFunc) CatalogStats(ctx context.Context) (domain.CatalogStats, error) {
	return f(ctx)
}

func TestCatalogStatsCacheSharesRefreshAndExpires(t *testing.T) {
	var cache catalogStatsCache
	started := make(chan struct{})
	finish := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := cache.get(context.Background(), statsSourceFunc(func(context.Context) (domain.CatalogStats, error) {
			close(started)
			<-finish
			return domain.CatalogStats{ImagePages: 10}, nil
		}), 0)
		finished <- err
	}()
	<-started

	var loads int
	load := statsSourceFunc(func(context.Context) (domain.CatalogStats, error) {
		loads++
		return domain.CatalogStats{ImagePages: 20}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cache.get(ctx, load, 0)
	close(finish)
	if loadErr := <-finished; loadErr != nil {
		t.Fatal(loadErr)
	}
	if !errors.Is(err, context.Canceled) || loads != 0 {
		t.Fatalf("waiting request: err=%v loads=%d", err, loads)
	}
	if stats, err := cache.get(context.Background(), load, 0); err != nil || stats.ImagePages != 10 || loads != 0 {
		t.Fatalf("cache hit: stats=%+v err=%v loads=%d", stats, err, loads)
	}
	if stats, err := cache.get(context.Background(), load, 1); err != nil || stats.ImagePages != 20 || loads != 1 {
		t.Fatalf("preferences changed: stats=%+v err=%v loads=%d", stats, err, loads)
	}
	cache.validUntil = time.Time{}
	fail := errors.New("temporary failure")
	if _, err := cache.get(context.Background(), statsSourceFunc(func(context.Context) (domain.CatalogStats, error) {
		return domain.CatalogStats{}, fail
	}), 1); !errors.Is(err, fail) {
		t.Fatalf("cache miss error=%v, want %v", err, fail)
	}
	if stats, err := cache.get(context.Background(), load, 1); err != nil || stats.ImagePages != 20 || loads != 2 {
		t.Fatalf("cache refresh: stats=%+v err=%v loads=%d", stats, err, loads)
	}
}

func TestLibraryStatsRejectMalformedQuery(t *testing.T) {
	h, _ := newLibraryHandler(t)
	for _, path := range []string{"/admin/api/stats?%ZZ", "/admin/api/library/artists?page=1&tag=%ZZ", "/admin/api/library/tags?%ZZ"} {
		if rec := libraryRequest(h, http.MethodGet, path, "", true); rec.Code != 422 {
			t.Errorf("%s status=%d, want 422", path, rec.Code)
		}
	}
}

func TestLibraryCollectionEnabledFilter(t *testing.T) {
	h, s := newLibraryHandler(t)
	ctx := context.Background()
	for _, id := range []int64{83, 84} {
		if err := s.UpsertArtist(ctx, domain.Artist{ID: id, Name: "artist"}, "manual", "test"); err != nil {
			t.Fatal(err)
		}
		if _, err := app.NewCatalog(s).DecideArtist(ctx, id, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.NewCatalog(s).SetCollection(ctx, 83, true); err != nil {
		t.Fatal(err)
	}
	if err := app.NewCatalog(s).SetCollection(ctx, 84, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"", `"total":2`},
		{"&collection_enabled=1", `"total":1`},
		{"&collection_enabled=0", `"total":1`},
	} {
		rec := libraryRequest(h, http.MethodGet, "/admin/api/library/artists?page=1"+tc.query, "", true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("query=%q status=%d body=%s; want %s", tc.query, rec.Code, rec.Body.String(), tc.want)
		}
	}
	for _, query := range []string{"&collection_enabled=2", "&collection_enabled="} {
		if rec := libraryRequest(h, http.MethodGet, "/admin/api/library/artists?page=1"+query, "", true); rec.Code != 422 {
			t.Errorf("query=%q status=%d; want 422", query, rec.Code)
		}
	}
}

func TestLibraryTagSearchAndQueryValidation(t *testing.T) {
	h, s := newLibraryHandler(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id   int64
		tags []string
	}{{91, []string{"Alpha", "alphabet"}}, {92, []string{"蓝色海景"}}} {
		if err := s.UpsertArtist(ctx, domain.Artist{ID: tc.id, Name: "artist"}, "manual", "test"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetArtistTagOverride(ctx, tc.id, tc.tags); err != nil {
			t.Fatal(err)
		}
	}

	var response struct {
		Items []string `json:"items"`
	}
	rec := libraryRequest(h, http.MethodGet, "/admin/api/library/tags?q=alp&limit=1", "", true)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || !reflect.DeepEqual(response.Items, []string{"Alpha"}) {
		t.Fatalf("filtered limited tags status=%d body=%s items=%v", rec.Code, rec.Body.String(), response.Items)
	}
	rec = libraryRequest(h, http.MethodGet, "/admin/api/library/tags?q=%E8%93%9D%E8%89%B2&limit=5", "", true)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || !reflect.DeepEqual(response.Items, []string{"蓝色海景"}) {
		t.Fatalf("unicode tags status=%d body=%s items=%v", rec.Code, rec.Body.String(), response.Items)
	}
	for _, path := range []string{
		"/admin/api/library/tags?unknown=1",
		"/admin/api/library/tags?q=a&q=b",
		"/admin/api/library/tags?limit=1&limit=2",
		"/admin/api/library/tags?limit=0",
		"/admin/api/library/tags?limit=101",
		"/admin/api/library/tags?limit=nope",
	} {
		if rec = libraryRequest(h, http.MethodGet, path, "", true); rec.Code != 422 {
			t.Errorf("%s status=%d, want 422", path, rec.Code)
		}
	}
	if rec = libraryRequest(h, http.MethodGet, "/admin/api/library/tags", "", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":["Alpha","alphabet","蓝色海景"]`) {
		t.Fatalf("legacy full result status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLibraryUIDAndSort(t *testing.T) {
	h, s := newLibraryHandler(t)
	ctx := context.Background()
	for _, id := range []int64{21, 22, 23} {
		if err := s.UpsertArtist(ctx, domain.Artist{ID: id}, "manual", "test"); err != nil {
			t.Fatal(err)
		}
		if _, err := app.NewCatalog(s).DecideArtist(ctx, id, "approve"); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []domain.Artwork{{ID: 101, ArtistID: 22, MetadataState: "complete"}, {ID: 102, ArtistID: 22, MetadataState: "complete"}, {ID: 103, ArtistID: 23, MetadataState: "complete"}} {
		if err := s.UpsertArtwork(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{22, 23} {
		if err := s.SetArtistTagOverride(ctx, id, []string{"蓝色"}); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		query string
		want  string
	}{{"?page=1&uid=22", `"id":"22"`}, {"?page=1&sort=created_asc&limit=1", `"id":"21"`}, {"?page=1&sort=artworks_desc&limit=1", `"id":"22"`}, {"?page=2&sort=artworks_desc&limit=1", `"id":"23"`}, {"?page=1&sort=artworks_asc&limit=1", `"id":"21"`}, {"?page=1&sort=artworks_asc&tag=%E8%93%9D%E8%89%B2&limit=1", `"id":"23"`}, {"?page=1&uid=22&collection_enabled=1&tag=%E8%93%9D%E8%89%B2", `"id":"22"`}} {
		rec := libraryRequest(h, http.MethodGet, "/admin/api/library/artists"+tc.query, "", true)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s: %d %s", tc.query, rec.Code, rec.Body.String())
		}
	}
	for _, query := range []string{"?page=1&uid=abc", "?page=1&sort=bad", "?sort=artworks_desc"} {
		if rec := libraryRequest(h, http.MethodGet, "/admin/api/library/artists"+query, "", true); rec.Code != 422 {
			t.Fatalf("%s: %d", query, rec.Code)
		}
	}
}
