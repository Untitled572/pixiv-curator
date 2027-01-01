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

// QueueArtworkBookmark queues idempotent Pixiv bookmark (heart) jobs for illustID.
// It targets accounts with bookmark_on_like=1 using their configured visibility,
// or falls back to the active default account with public visibility when none are checked.
func (s *Store) QueueArtworkBookmark(ctx context.Context, illustID int64) (int, error) {
	if illustID <= 0 {
		return 0, domain.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artworks WHERE id=? AND kind<>'manga')`, illustID).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, domain.ErrNotFound
	}

	type bookmarkTarget struct {
		id         string
		visibility string
	}
	var targets []bookmarkTarget
	rows, err := tx.QueryContext(ctx, `SELECT id,bookmark_visibility FROM accounts WHERE deleted=0 AND bookmark_on_like=1 ORDER BY is_default DESC,created_at,id`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var t bookmarkTarget
		if err = rows.Scan(&t.id, &t.visibility); err != nil {
			rows.Close()
			return 0, err
		}
		if !domain.ValidFollowVisibility(t.visibility) {
			t.visibility = "public"
		}
		targets = append(targets, t)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	if len(targets) == 0 {
		var defaultID string
		err = tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE deleted=0 ORDER BY is_default DESC,created_at,id LIMIT 1`).Scan(&defaultID)
		if err == sql.ErrNoRows {
			return 0, domain.ErrConflict
		}
		if err != nil {
			return 0, err
		}
		targets = append(targets, bookmarkTarget{id: defaultID, visibility: "public"})
	}

	queued := 0
	for _, target := range targets {
		created, qerr := enqueueRemoteBookmark(ctx, tx, target.id, illustID, target.visibility)
		if qerr != nil {
			return 0, qerr
		}
		if created {
			queued++
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return queued, nil
}

// NeedsRemoteBookmark revalidates the job lease, active account, and artwork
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

	var accountActive bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id=? AND deleted=0)`, accountID).Scan(&accountActive); err != nil {
		return false, err
	}
	if !accountActive {
		return false, domain.ErrNotFound
	}

	var artworkExists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artworks WHERE id=? AND kind<>'manga')`, illustID).Scan(&artworkExists); err != nil {
		return false, err
	}
	return artworkExists, nil
}
