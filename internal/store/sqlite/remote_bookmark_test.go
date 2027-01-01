package sqlite

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestRemoteBookmarkQueueAndRevalidation(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if err := s.SaveAccount(ctx, domain.Account{ID: "acc1", Name: "Main", PixivID: 1001, TokenFile: "a.json"}); err != nil {
		t.Fatalf("SaveAccount() error = %v", err)
	}
	seedArtist(t, s, 10)
	if err := s.UpsertArtwork(ctx, domain.Artwork{
		ID:            9001,
		ArtistID:      10,
		Title:         "Multi",
		Kind:          "illust",
		PageCount:     2,
		MetadataState: "complete",
		Pages: []domain.Page{
			{Index: 0, OriginalURL: "https://i.pximg.net/img-original/img/9001_p0.jpg", Width: 100, Height: 100},
			{Index: 1, OriginalURL: "https://i.pximg.net/img-original/img/9001_p1.jpg", Width: 100, Height: 100},
		},
	}); err != nil {
		t.Fatalf("UpsertArtwork() error = %v", err)
	}

	// Ordinary local like must NOT auto-enqueue remote bookmarks.
	if _, err := s.SetImageFeedback(ctx, 9001, 0, "like"); err != nil {
		t.Fatalf("SetImageFeedback(like) error = %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind='bookmark_artwork'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("ordinary like must not enqueue bookmark jobs, got %d err=%v", count, err)
	}

	// Explicit heart with no account opted-in falls back to default account (public).
	queued, err := s.QueueArtworkBookmark(ctx, 9001)
	if err != nil || queued != 1 {
		t.Fatalf("QueueArtworkBookmark(fallback) = %d, %v; want 1, nil", queued, err)
	}
	// Calling again is idempotent.
	queued2, err := s.QueueArtworkBookmark(ctx, 9001)
	if err != nil || queued2 != 0 {
		t.Fatalf("QueueArtworkBookmark(dedupe) = %d, %v; want 0, nil", queued2, err)
	}

	// Claim and verify default public payload.
	var job domain.Job
	for i := 0; i < 5; i++ {
		j, err := s.Claim(ctx, time.Now())
		if err != nil {
			t.Fatalf("Claim() error = %v", err)
		}
		if j.Kind == "bookmark_artwork" {
			job = j
			break
		}
		if err := s.Finish(ctx, j, "succeeded", "", time.Now()); err != nil {
			t.Fatalf("Finish() error = %v", err)
		}
	}
	if job.Kind != "bookmark_artwork" {
		t.Fatalf("did not claim bookmark_artwork job")
	}
	var payload struct {
		AccountID string `json:"account_id"`
		IllustID  int64  `json:"illust_id"`
		Restrict  string `json:"restrict"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil || payload.AccountID != "acc1" || payload.IllustID != 9001 || payload.Restrict != "public" {
		t.Fatalf("unexpected fallback payload %s err=%v", string(job.Payload), err)
	}
	needed, err := s.NeedsRemoteBookmark(ctx, job, "acc1", 9001, "public")
	if err != nil || !needed {
		t.Fatalf("NeedsRemoteBookmark() = %v, %v; want true, nil", needed, err)
	}
	if err := s.Finish(ctx, job, "succeeded", "", time.Now()); err != nil {
		t.Fatalf("Finish(bookmark) error = %v", err)
	}

	// Opt-in account with private visibility overrides default fallback.
	on := true
	priv := "private"
	if err := s.ConfigureAccountOptions(ctx, "acc1", domain.AccountOptionsPatch{BookmarkOnLike: &on, BookmarkVisibility: &priv}); err != nil {
		t.Fatalf("ConfigureAccountOptions() error = %v", err)
	}
	queued, err = s.QueueArtworkBookmark(ctx, 9001)
	if err != nil || queued != 1 {
		t.Fatalf("QueueArtworkBookmark(private) = %d, %v; want 1, nil", queued, err)
	}
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE kind='bookmark_artwork' AND state='pending'`).Scan(&raw); err != nil {
		t.Fatalf("query pending bookmark payload error = %v", err)
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.Restrict != "private" {
		t.Fatalf("expected private visibility, got %s", raw)
	}
}
