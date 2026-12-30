ALTER TABLE accounts ADD COLUMN bookmark_on_like INTEGER NOT NULL DEFAULT 0 CHECK(bookmark_on_like IN (0,1));
ALTER TABLE accounts ADD COLUMN bookmark_visibility TEXT NOT NULL DEFAULT 'public' CHECK(bookmark_visibility IN ('public','private'));
