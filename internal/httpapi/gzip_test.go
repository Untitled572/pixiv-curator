package httpapi

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithGzipCompressesTextAndSkipsBinary(t *testing.T) {
	handler := NewHandlerWithRoutes("test", func(mux *http.ServeMux) {
		mux.HandleFunc("GET /html", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Repeat("<p>pixiv-curator</p>", 100))
		})
		mux.HandleFunc("GET /img", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10})
		})
	})

	t.Run("compresses html when client accepts gzip", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/html", nil)
		req.Header.Set("Accept-Encoding", "gzip, deflate")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding=%q, want gzip", got)
		}
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer zr.Close()
		plain, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("read gunzip: %v", err)
		}
		if string(plain) != strings.Repeat("<p>pixiv-curator</p>", 100) {
			t.Fatalf("unexpected decoded payload len=%d", len(plain))
		}
	})

	t.Run("leaves json uncompressed when client omits gzip", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding=%q, want empty", got)
		}
		if !strings.Contains(rec.Body.String(), `"ok"`) {
			t.Fatalf("body=%q", rec.Body.String())
		}
	})

	t.Run("skips image content types", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/img", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding=%q, want empty for image/jpeg", got)
		}
		if rec.Body.Len() != 6 {
			t.Fatalf("body len=%d, want 6", rec.Body.Len())
		}
	})

	t.Run("respects q=0 rejection", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding=%q, want empty when q=0", got)
		}
	})
}
