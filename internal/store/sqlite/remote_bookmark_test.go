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

	// Default is OFF: liking must not enqueue remote bookmarks.
	accounts, err := s.Accounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].BookmarkOnLike || accounts[0].BookmarkVisibility != "public" {
		t.Fatalf("unexpected default account bookmark options: %+v err=%v", accounts, err)
	}
	if _, err := s.SetImageFeedback(ctx, 9001, 0, "like"); err != nil {
		t.Fatalf("SetImageFeedback(like) error = %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind='bookmark_artwork'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("bookmark jobs while disabled = %d err=%v", count, err)
	}

	// Enable bookmark_on_like with private visibility.
	on := true
	priv := "private"
	if err := s.ConfigureAccountOptions(ctx, "acc1", domain.AccountOptionsPatch{BookmarkOnLike: &on, BookmarkVisibility: &priv}); err != nil {
		t.Fatalf("ConfigureAccountOptions() error = %v", err)
	}
	if _, err := s.SetImageFeedback(ctx, 9001, 0, "like"); err != nil {
		t.Fatalf("SetImageFeedback(like p0) error = %v", err)
	}
	if _, err := s.SetImageFeedback(ctx, 9001, 1, "like"); err != nil {
		t.Fatalf("SetImageFeedback(like p1) error = %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind='bookmark_artwork' AND state='pending'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected 1 deduped bookmark job, got %d err=%v", count, err)
	}

	// Unliking page 0 while page 1 is still liked keeps the pending job.
	if _, err := s.SetImageFeedback(ctx, 9001, 0, "neutral"); err != nil {
		t.Fatalf("SetImageFeedback(neutral p0) error = %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind='bookmark_artwork' AND state='pending'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected pending bookmark job to remain while p1 liked, got %d err=%v", count, err)
	}

	// Claim the bookmark job (drain sync_following first if queued).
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
	if err := json.Unmarshal(job.Payload, &payload); err != nil || payload.AccountID != "acc1" || payload.IllustID != 9001 || payload.Restrict != "private" {
		t.Fatalf("unexpected payload %s err=%v", string(job.Payload), err)
	}

	needed, err := s.NeedsRemoteBookmark(ctx, job, "acc1", 9001, "private")
	if err != nil || !needed {
		t.Fatalf("NeedsRemoteBookmark() = %v, %v; want true, nil", needed, err)
	}

	// Turning off bookmark_on_like cancels pending/running bookmark jobs.
	off := false
	if err := s.ConfigureAccountOptions(ctx, "acc1", domain.AccountOptionsPatch{BookmarkOnLike: &off}); err != nil {
		t.Fatalf("disable bookmark_on_like error = %v", err)
	}
	if _, err := s.NeedsRemoteBookmark(ctx, job, "acc1", 9001, "private"); err != domain.ErrLease {
		t.Fatalf("expected ErrLease after disabling bookmark_on_like, got %v", err)
	}
}
