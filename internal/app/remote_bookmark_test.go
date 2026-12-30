package app

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type fakeBookmarkRepo struct {
	needed []bool
	calls  int
}

func (r *fakeBookmarkRepo) NeedsRemoteBookmark(context.Context, domain.Job, string, int64, string) (bool, error) {
	idx := r.calls
	r.calls++
	if idx < len(r.needed) {
		return r.needed[idx], nil
	}
	return true, nil
}

type fakeBookmarkClient struct {
	calls    int
	illustID int64
	restrict string
	account  string
}

func (c *fakeBookmarkClient) BookmarkArtwork(ctx context.Context, illustID int64, restrict string) error {
	c.calls++
	c.illustID = illustID
	c.restrict = restrict
	c.account = domain.ContextAccount(ctx)
	return nil
}

func (c *fakeBookmarkClient) BookmarkArtworkChecked(ctx context.Context, illustID int64, restrict string, before func(context.Context) error) error {
	if before != nil {
		if err := before(ctx); err != nil {
			return err
		}
	}
	return c.BookmarkArtwork(ctx, illustID, restrict)
}

func TestRemoteBookmarksHandler(t *testing.T) {
	repo := &fakeBookmarkRepo{needed: []bool{true, true}}
	client := &fakeBookmarkClient{}
	h := NewRemoteBookmarks(repo, client)
	raw, _ := json.Marshal(map[string]any{"account_id": "acc1", "illust_id": 555, "restrict": "private"})
	if err := h.Handler(context.Background(), domain.Job{ID: "j1", Kind: "bookmark_artwork", LeaseToken: "l1", Payload: raw}); err != nil {
		t.Fatalf("Handler() error = %v", err)
	}
	if client.calls != 1 || client.illustID != 555 || client.restrict != "private" || client.account != "acc1" {
		t.Fatalf("unexpected client call: %+v", client)
	}

	// Preflight reports no longer needed -> skip without calling API.
	repo2 := &fakeBookmarkRepo{needed: []bool{true, false}}
	client2 := &fakeBookmarkClient{}
	h2 := NewRemoteBookmarks(repo2, client2)
	if err := h2.Handler(context.Background(), domain.Job{ID: "j2", Kind: "bookmark_artwork", LeaseToken: "l2", Payload: raw}); err != nil {
		t.Fatalf("Handler(skip) error = %v", err)
	}
	if client2.calls != 0 {
		t.Fatalf("expected 0 API calls when preflight cancels, got %d", client2.calls)
	}
}
