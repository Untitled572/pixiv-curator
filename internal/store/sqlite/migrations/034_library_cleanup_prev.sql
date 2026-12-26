ALTER TABLE library_cleanup_state ADD COLUMN prev_round INTEGER NOT NULL DEFAULT 0;
CREATE TABLE library_cleanup_prev (
  artist_id INTEGER PRIMARY KEY REFERENCES artists(id),
  position INTEGER NOT NULL,
  kept INTEGER NOT NULL DEFAULT 0 CHECK(kept IN (0,1)),
  trimmed INTEGER NOT NULL DEFAULT 0 CHECK(trimmed IN (0,1)),
  slot_type TEXT NOT NULL DEFAULT 'routine',
  audit_reason TEXT NOT NULL DEFAULT '',
  trigger_ai_id INTEGER,
  samples_json TEXT CHECK(samples_json IS NULL OR json_valid(samples_json))
);
