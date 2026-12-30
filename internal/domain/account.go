package domain

import "context"

type Account struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	PixivID                int64  `json:"pixiv_id,string"`
	TokenFile              string `json:"-"`
	Status                 string `json:"status"`
	SyncState              string `json:"sync_state"`
	LastSyncedAt           int64  `json:"last_synced_at"`
	ErrorCode              string `json:"error_code"`
	IsDefault              bool   `json:"is_default"`
	FollowOnApprove        bool   `json:"follow_on_approve"`
	BookmarkOnLike         bool   `json:"bookmark_on_like"`
	BookmarkVisibility     string `json:"bookmark_visibility"`
	FollowedArtists        int    `json:"followed_artists"`
	PrivateFollowedArtists int    `json:"private_followed_artists"`
	PendingFollows         int    `json:"pending_follows"`
	PendingBookmarks       int    `json:"pending_bookmarks"`
}

type AccountOptionsPatch struct {
	MakeDefault        bool
	FollowOnApprove    *bool
	BookmarkOnLike     *bool
	BookmarkVisibility *string
}
type accountContextKey struct{}

func WithAccount(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, accountContextKey{}, id)
}
func ContextAccount(ctx context.Context) string {
	id, _ := ctx.Value(accountContextKey{}).(string)
	return id
}
