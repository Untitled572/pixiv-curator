ALTER TABLE catalog_artist_stats ADD COLUMN total_artworks INTEGER NOT NULL DEFAULT 0;
UPDATE catalog_artist_stats SET dirty=1;

-- Shorten existing cleanup cooldown windows to the 3-14d (skip) / 14-45d (keep) policy.
UPDATE library_cleanup_skip
SET min_at = CASE
      WHEN max_at - started_at >= 100*86400000 THEN MIN(min_at, started_at + 14*86400000)
      WHEN max_at - started_at >= 30*86400000  THEN MIN(min_at, started_at + 3*86400000)
      ELSE min_at
    END,
    max_at = CASE
      WHEN max_at - started_at >= 100*86400000 THEN MIN(max_at, started_at + 45*86400000)
      WHEN max_at - started_at >= 30*86400000  THEN MIN(max_at, started_at + 14*86400000)
      ELSE max_at
    END,
    until_round = CASE
      WHEN last_batch_round > 0 AND max_at - started_at >= 100*86400000 THEN MIN(until_round, last_batch_round + 50)
      WHEN last_batch_round > 0 AND max_at - started_at >= 30*86400000  THEN MIN(until_round, last_batch_round + 15)
      ELSE until_round
    END
WHERE started_at IS NOT NULL AND min_at IS NOT NULL AND max_at IS NOT NULL;
