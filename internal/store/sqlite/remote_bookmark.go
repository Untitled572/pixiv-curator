package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

type remoteBookmarkPayload struct {
	AccountID string `json:"account_id"`
	IllustID  int64  `json:"illust_id"`
	Restrict  string `json:"restrict,omitempty"`
}

func validRemoteBookmark(accountID string, illustID int64, restrict string) bool {
	return accountID != "" && strings.TrimSpace(accountID) == accountID && illustID > 0 && domain.ValidFollowVisibility(restrict)
}

func remoteBookmarkKey(accountID string, illustID int64) string {
	return "bookmark:" + accountID + ":" + strconv.FormatInt(illustID, 10)
}

func enqueueRemoteBookmark(ctx context.Context, tx *sql.Tx, accountID string, illustID int64, restrict string) (bool, error) {
	if !validRemoteBookmark(accountID, illustID, restrict) {
		return false, domain.ErrInvalid
	}
	key := remoteBookmarkKey(accountID, illustID)
	payload, err := json.Marshal(remoteBookmarkPayload{AccountID: accountID, IllustID: illustID, Restrict: restrict})
	if err != nil {
		return false, err
	}
	now := time.Now().UnixMilli()
	var activeID, activeKind, activePayload string
	err = tx.QueryRowContext(ctx, `SELECT id,kind,payload_json FROM jobs WHERE dedupe_key=? AND state IN ('pending','running','retry_wait','paused_auth')`, key).Scan(&activeID, &activeKind, &activePayload)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	if err == nil {
		if activeKind != "bookmark_artwork" {
			return false, domain.ErrConflict
		}
		var active remoteBookmarkPayload
		if json.Unmarshal([]byte(activePayload), &active) == nil {
			activeRestrict := active.Restrict
			if activeRestrict == "" {
				activeRestrict = "public"
			}
			if activeRestrict == restrict {
				return false, nil
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET state='canceled',cancel_requested=1,lease_token='',lease_until=0,error_code='',updated_at=? WHERE id=?`, now, activeID); err != nil {
			return false, err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO jobs(id,kind,dedupe_key,payload_json,state,available_at,created_at,updated_at) VALUES(?,'bookmark_artwork',?,?,'pending',?,?,?)`, randomID(), key, string(payload), now, now, now)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func cancelPendingRemoteBookmarksForArtwork(ctx context.Context, tx *sql.Tx, illustID int64) error {
	var stillLiked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM image_feedback WHERE illust_id=? AND value='like')`, illustID).Scan(&stillLiked); err != nil {
		return err
	}
	if stillLiked {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested=1,state=CASE WHEN state='running' THEN state ELSE 'canceled' END,updated_at=? WHERE kind='bookmark_artwork' AND json_extract(payload_json,'$.illust_id')=? AND state IN ('pending','running','retry_wait','paused_auth')`, time.Now().UnixMilli(), illustID)
	return err
}

// NeedsRemoteBookmark revalidates the job lease, account opt-in, and active like
// immediately before calling Pixiv's remote bookmark API.
func (s *Store) NeedsRemoteBookmark(ctx context.Context, j domain.Job, accountID string, illustID int64, restrict string) (bool, error) {
	if !validRemoteBookmark(accountID, illustID, restrict) || j.Kind != "bookmark_artwork" || j.ID == "" || j.LeaseToken == "" {
		return false, domain.ErrInvalid
	}
	var payload remoteBookmarkPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		return false, domain.ErrInvalid
	}
	payloadRestrict := payload.Restrict
	if payloadRestrict == "" {
		payloadRestrict = "public"
	}
	if payload.AccountID != accountID || payload.IllustID != illustID || payloadRestrict != restrict {
		return false, domain.ErrInvalid
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var leaseValid bool
	err = tx.QueryRowContext(ctx, `SELECT kind='bookmark_artwork' AND payload_json=? AND state='running' AND lease_token=? AND lease_until>? AND cancel_requested=0 FROM jobs WHERE id=?`, string(j.Payload), j.LeaseToken, time.Now().UnixMilli(), j.ID).Scan(&leaseValid)
	if err == sql.ErrNoRows || (err == nil && !leaseValid) {
		return false, domain.ErrLease
	}
	if err != nil {
		return false, err
	}

	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT bookmark_on_like FROM accounts WHERE id=? AND deleted=0`, accountID).Scan(&enabled)
	if err == sql.ErrNoRows {
		return false, domain.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !enabled {
		return false, nil
	}

	var liked bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM image_feedback f
		JOIN artworks w ON w.id=f.illust_id
		WHERE f.illust_id=? AND f.value='like' AND w.kind<>'manga'
	)`, illustID).Scan(&liked)
	if err != nil {
		return false, err
	}
	return liked, nil
}
