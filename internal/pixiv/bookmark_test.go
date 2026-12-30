package pixiv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"testing"
)

func TestBookmarkArtworkCheckedSendsFormAndVisibility(t *testing.T) {
	var gotPath, gotAuth string
	var gotForm url.Values
	c := readyFollowClient(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(raw))
		return response(http.StatusOK, `{"error":false,"message":"ok","body":{}}`, nil), nil
	}))

	if err := c.BookmarkArtworkChecked(context.Background(), 123456, "private", nil); err != nil {
		t.Fatalf("BookmarkArtworkChecked() error = %v", err)
	}
	if gotPath != "/v2/illust/bookmark/add" || gotAuth != "Bearer fake-access" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if gotForm.Get("illust_id") != "123456" || gotForm.Get("restrict") != "private" {
		t.Fatalf("form=%v", gotForm)
	}
	if err := c.BookmarkArtworkChecked(context.Background(), 0, "public", nil); err == nil {
		t.Fatalf("expected invalid illust_id error")
	}
	if err := c.BookmarkArtworkChecked(context.Background(), 123456, "friends", nil); err == nil {
		t.Fatalf("expected invalid restrict error")
	}
}

func TestBookmarkArtworkCheckedPreflightPreventsPost(t *testing.T) {
	called := false
	c := readyFollowClient(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		return response(http.StatusOK, `{}`, nil), nil
	}))
	stopErr := errors.New("stop")
	err := c.BookmarkArtworkChecked(context.Background(), 777, "public", func(context.Context) error {
		return stopErr
	})
	if !errors.Is(err, stopErr) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}
