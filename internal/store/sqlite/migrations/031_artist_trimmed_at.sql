ALTER TABLE artists ADD COLUMN trimmed_at INTEGER;
CREATE INDEX artists_trimmed_at ON artists(trimmed_at DESC, id ASC) WHERE trimmed_at IS NOT NULL;
UPDATE artists
SET trimmed_at = COALESCE(
 (SELECT MAX(w.updated_at) FROM artworks w WHERE w.artist_id=artists.id AND w.kind<>'manga' AND w.retained_page_indices IS NOT NULL),
 updated_at
)
WHERE EXISTS (
 SELECT 1 FROM artworks w WHERE w.artist_id=artists.id AND w.kind<>'manga' AND w.retained_page_indices IS NOT NULL
);
