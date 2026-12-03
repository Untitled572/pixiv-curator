package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Untitled572/pixiv-curator/internal/domain"
)

func TestConcurrentEnqueueDeduplicatesAndClaimHasSingleWinner(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	const workers = 12
	stores := make([]*Store, workers)
	for i := range stores {
		var err error
		stores[i], err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer stores[i].Close()
	}

	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = stores[i].Enqueue(ctx, "sync_artist", "same-key", json.RawMessage(`{"artist_id":"9"}`))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
		if ids[i] != ids[0] {
			t.Fatalf("Enqueue returned distinct active IDs: %v", ids)
		}
	}

	winners := 0
	var winner domain.Job
	results := make([]claimResult, workers)
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			j, err := stores[i].Claim(ctx, time.Now())
			if err == nil {
				results[i] = claimResult{job: j}
				return
			}
			results[i] = claimResult{err: err}
		}(i)
	}
	wg.Wait()
	for i, result := range results {
		if result.err == nil {
			winners++
			winner = result.job
		} else if !errors.Is(result.err, domain.ErrNotFound) {
			t.Fatalf("Claim %d: %v", i, result.err)
		}
	}
	if winners != 1 {
		t.Fatalf("successful claim count = %d, want 1", winners)
	}
	if winner.ID != ids[0] || winner.State != "running" || winner.Attempt != 1 || winner.LeaseToken == "" {
		t.Fatalf("claimed job = %+v", winner)
	}
}

type claimResult struct {
	job domain.Job
	err error
}

func TestFinishCanceledClearsErrorCode(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Enqueue(ctx, "sync_artist", "cancel-finish", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	j, err := s.Claim(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, j, "canceled", "LEASE_EXPIRED", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Job(ctx, j.ID)
	if err != nil || got.State != "canceled" || got.ErrorCode != "" {
		t.Fatalf("finished canceled job = %+v, err=%v", got, err)
	}
}

func TestExpiredLeaseRejectsRenewAndFinish(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Enqueue(ctx, "sync_artist", "expired", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	claimedAt := time.Now()
	j, err := s.Claim(ctx, claimedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET lease_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixMilli(), j.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Renew(ctx, j, time.Now()); !errors.Is(err, domain.ErrLease) {
		t.Fatalf("Renew expired lease error = %v, want ErrLease", err)
	}
	if err := s.Finish(ctx, j, "succeeded", "", time.Now()); !errors.Is(err, domain.ErrLease) {
		t.Fatalf("Finish expired lease error = %v, want ErrLease", err)
	}
}

func TestExpiredFifthAttemptPersistsFailureWhenNothingCanBeClaimed(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "exhausted.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, "sync_artist", "exhausted", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(time.Second)
	var j domain.Job
	for attempt := 1; attempt <= 5; attempt++ {
		j, err = s.Claim(ctx, base.Add(time.Duration(attempt)*100*time.Millisecond))
		if err != nil {
			t.Fatalf("Claim attempt %d: %v", attempt, err)
		}
		if j.Attempt != attempt {
			t.Fatalf("attempt = %d, want %d", j.Attempt, attempt)
		}
		if attempt < 5 {
			if err := s.Finish(ctx, j, "retry_wait", "TEMPORARY", base.Add(time.Duration(attempt+1)*100*time.Millisecond)); err != nil {
				t.Fatalf("Finish attempt %d: %v", attempt, err)
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Claim(ctx, base.Add(5*time.Minute)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Claim after expired fifth attempt = %v, want ErrNotFound", err)
	}
	jobs, err := s.Jobs(ctx, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].State != "failed" || jobs[0].Attempt != 5 {
		t.Fatalf("persisted job after exhausted lease = %+v, want failed at attempt 5", jobs)
	}
}

func TestCancellationAndLeaseRecoverySurviveReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	pendingID, err := s.Enqueue(ctx, "sync_artist", "pending-cancel", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, pendingID); err != nil {
		t.Fatal(err)
	}
	runningID, err := s.Enqueue(ctx, "sync_artist", "running-cancel", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	claimedAt := time.Now()
	j, err := s.Claim(ctx, claimedAt)
	if err != nil {
		t.Fatal(err)
	}
	if j.ID != runningID {
		t.Fatalf("claimed ID = %q, want %q", j.ID, runningID)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET lease_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixMilli(), j.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, runningID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET error_code='LEASE_EXPIRED' WHERE id=?`, runningID); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Claim(ctx, time.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Claim after restart/cancellation error = %v, want ErrNotFound", err)
	}
	jobs, err := s.Jobs(ctx, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, job := range jobs {
		states[job.ID] = job.State
	}
	if states[pendingID] != "canceled" || states[runningID] != "canceled" {
		t.Fatalf("persisted job states = %v, want both canceled", states)
	}
	for _, job := range jobs {
		if job.ID == runningID && job.ErrorCode != "" {
			t.Fatalf("canceled job retained error_code %q", job.ErrorCode)
		}
	}
}

func TestExpiredRunningJobRecoversAndCanBeClaimedAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "recover.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Enqueue(ctx, "sync_artist", "recover", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Claim(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET lease_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recovered, err := s.Claim(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if recovered.ID != id || recovered.State != "running" || recovered.Attempt != first.Attempt+1 || recovered.LeaseToken == first.LeaseToken {
		t.Fatalf("recovered job = %+v, prior lease = %+v", recovered, first)
	}
}

func TestRetryAttemptBudgetEndsInFailed(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Enqueue(ctx, "sync_artist", "budget", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	for attempt := 1; attempt <= 5; attempt++ {
		j, err := s.Claim(ctx, now.Add(time.Duration(attempt)*time.Millisecond))
		if err != nil {
			t.Fatalf("Claim attempt %d: %v", attempt, err)
		}
		if j.Attempt != attempt {
			t.Fatalf("attempt = %d, want %d", j.Attempt, attempt)
		}
		if err := s.Finish(ctx, j, "retry_wait", "TEMPORARY", now.Add(time.Duration(attempt+1)*time.Millisecond)); err != nil {
			t.Fatalf("Finish attempt %d: %v", attempt, err)
		}
	}
	jobs, err := s.Jobs(ctx, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].State != "failed" || jobs[0].Attempt != 5 {
		t.Fatalf("job after attempt budget = %+v, want failed at attempt 5", jobs)
	}
	if _, err := s.Claim(ctx, now.Add(time.Second)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Claim after attempt budget = %v, want ErrNotFound", err)
	}
}

func TestRenewFinalizesCancellationWithoutWaitingForExpiry(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.Enqueue(ctx, "sync_following", "cancel-now", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.Claim(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	stale := job
	stale.LeaseToken = "wrong-lease"
	if err = s.Renew(ctx, stale, time.Now()); !errors.Is(err, domain.ErrLease) {
		t.Fatal("stale lease accepted")
	}
	before, err := s.Jobs(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].State != "running" || !before[0].CancelRequested {
		t.Fatal("stale worker finalized cancellation")
	}
	if err = s.Renew(ctx, job, time.Now()); !errors.Is(err, domain.ErrLease) {
		t.Fatalf("renew: %v", err)
	}
	after, err := s.Jobs(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if after[0].State != "canceled" || after[0].LeaseToken != "" || after[0].LeaseUntil != 0 {
		t.Fatal("cancellation not finalized")
	}
	if err = s.Finish(ctx, job, "succeeded", "", time.Now()); !errors.Is(err, domain.ErrLease) {
		t.Fatal("canceled worker overwrote terminal state")
	}
}

func TestJobLanesClaimIndependently(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	recID, err := s.Enqueue(ctx, "recommend_artists", "discover", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	syncID, err := s.Enqueue(ctx, "sync_artist", "collect", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	discovery := s.JobLane(true)
	collection := s.JobLane(false)
	rec, err := discovery.Claim(ctx, now)
	if err != nil || rec.ID != recID {
		t.Fatalf("discovery claim: %s, %v", rec.ID, err)
	}
	job, err := collection.Claim(ctx, now)
	if err != nil || job.ID != syncID {
		t.Fatalf("collection claim while discovery runs: %s, %v", job.ID, err)
	}
	if _, err = discovery.Claim(ctx, now.Add(91*time.Second)); err != nil {
		t.Fatalf("recover discovery lease: %v", err)
	}
	var syncLeaseUntil int64
	if err = s.db.QueryRow(`SELECT lease_until FROM jobs WHERE id=?`, syncID).Scan(&syncLeaseUntil); err != nil || syncLeaseUntil != job.LeaseUntil {
		t.Fatalf("discovery changed collection lease: %d, %v", syncLeaseUntil, err)
	}
}

func TestCleanupFinishedJobsRespectsRetentionKindAndState(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now()
	expired := now.Add(-31 * 24 * time.Hour).UnixMilli()
	recent := now.Add(-29 * 24 * time.Hour).UnixMilli()

	insert := func(id, kind, state string, updatedAt int64) {
		t.Helper()
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO jobs(id,kind,dedupe_key,payload_json,state,available_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, kind, "key:"+id, `{}`, state, updatedAt, updatedAt, updatedAt,
		)
		if err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	// Should be deleted: terminal state, eligible kind, older than 30 days.
	insert("old-hydrate", "hydrate_artwork", "succeeded", expired)
	insert("old-sync-artist", "sync_artist", "failed", expired)
	insert("old-repair", "repair_media", "canceled", expired)
	insert("old-follow", "follow_artist", "succeeded", expired)

	// Should be retained: within 30 days, active state, or protected kind.
	insert("recent-hydrate", "hydrate_artwork", "succeeded", recent)
	insert("old-pending", "hydrate_artwork", "pending", expired)
	insert("old-running", "sync_artist", "running", expired)
	insert("old-sync-following", "sync_following", "succeeded", expired)
	insert("old-recommend", "recommend_artists", "succeeded", expired)
	insert("old-refill", "recommendation_refill", "succeeded", expired)

	if err := s.CleanupFinishedJobs(ctx); err != nil {
		t.Fatalf("CleanupFinishedJobs: %v", err)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT id FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got[id] = true
	}
	for _, deleted := range []string{"old-hydrate", "old-sync-artist", "old-repair", "old-follow"} {
		if got[deleted] {
			t.Errorf("expected %s to be deleted", deleted)
		}
	}
	for _, kept := range []string{"recent-hydrate", "old-pending", "old-running", "old-sync-following", "old-recommend", "old-refill"} {
		if !got[kept] {
			t.Errorf("expected %s to be retained", kept)
		}
	}
}
