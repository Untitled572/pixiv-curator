package accounts

import "context"

// BookmarkArtworkChecked routes a remote bookmark through the selected account and
// revalidates caller state after Pixiv request pacing, immediately before POST.
func (m *Manager) BookmarkArtworkChecked(ctx context.Context, illustID int64, restrict string, before func(context.Context) error) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, err := m.client(ctx)
	if err != nil {
		return err
	}
	return c.BookmarkArtworkChecked(ctx, illustID, restrict, before)
}
