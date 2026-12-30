package app

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Untitled572/pixiv-curator/internal/domain"
	"github.com/Untitled572/pixiv-curator/internal/jobs"
)

type RemoteBookmarkRepository interface {
	NeedsRemoteBookmark(context.Context, domain.Job, string, int64, string) (bool, error)
}

var errBookmarkNoLongerNeeded = errors.New("bookmark intent no longer active")

type RemoteBookmarkClient interface {
	BookmarkArtwork(context.Context, int64, string) error
}

type RemoteBookmarks struct {
	store  RemoteBookmarkRepository
	client RemoteBookmarkClient
}

func NewRemoteBookmarks(store RemoteBookmarkRepository, client RemoteBookmarkClient) *RemoteBookmarks {
	return &RemoteBookmarks{store: store, client: client}
}

func (s *RemoteBookmarks) Handler(ctx context.Context, j domain.Job) error {
	var payload struct {
		AccountID string `json:"account_id"`
		IllustID  int64  `json:"illust_id"`
		Restrict  string `json:"restrict"`
	}
	if json.Unmarshal(j.Payload, &payload) != nil || payload.AccountID == "" || payload.IllustID <= 0 {
		return taskInvalid()
	}
	if payload.Restrict == "" {
		payload.Restrict = "public"
	}
	if !domain.ValidFollowVisibility(payload.Restrict) {
		return taskInvalid()
	}
	needed, err := s.store.NeedsRemoteBookmark(ctx, j, payload.AccountID, payload.IllustID, payload.Restrict)
	if errors.Is(err, domain.ErrNotFound) {
		return &jobs.JobError{Class: jobs.Failed, Code: "BOOKMARK_TARGET_UNAVAILABLE"}
	}
	if err != nil {
		return classifyBookmarkError(err)
	}
	if !needed {
		return nil
	}
	accountCtx := domain.WithAccount(ctx, payload.AccountID)
	if checked, ok := s.client.(interface {
		BookmarkArtworkChecked(context.Context, int64, string, func(context.Context) error) error
	}); ok {
		err = checked.BookmarkArtworkChecked(accountCtx, payload.IllustID, payload.Restrict, func(checkCtx context.Context) error {
			stillNeeded, checkErr := s.store.NeedsRemoteBookmark(checkCtx, j, payload.AccountID, payload.IllustID, payload.Restrict)
			if checkErr != nil {
				return checkErr
			}
			if !stillNeeded {
				return errBookmarkNoLongerNeeded
			}
			return nil
		})
	} else {
		err = s.client.BookmarkArtwork(accountCtx, payload.IllustID, payload.Restrict)
	}
	if errors.Is(err, errBookmarkNoLongerNeeded) {
		return nil
	}
	if err != nil {
		return classifyBookmarkError(err)
	}
	return nil
}

func classifyBookmarkError(err error) error {
	if errors.Is(err, domain.ErrLease) {
		return &jobs.JobError{Class: jobs.Failed, Code: "BOOKMARK_INTENT_CANCELED", Err: err}
	}
	return classify(err)
}
