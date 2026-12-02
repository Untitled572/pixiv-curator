CREATE TABLE catalog_artist_stats (
 artist_id INTEGER PRIMARY KEY REFERENCES artists(id) ON DELETE CASCADE,
 rules TEXT NOT NULL,
 dirty INTEGER NOT NULL,
 artworks INTEGER NOT NULL, pages INTEGER NOT NULL, adult INTEGER NOT NULL,
 indexed INTEGER NOT NULL, unavailable INTEGER NOT NULL, known_size INTEGER NOT NULL,
 landscape INTEGER NOT NULL, portrait INTEGER NOT NULL,
 unknown_rating INTEGER NOT NULL, unknown_ai INTEGER NOT NULL, eligible INTEGER NOT NULL
);
CREATE TRIGGER catalog_stats_artists_update AFTER UPDATE OF review_status,collection_enabled ON artists
WHEN OLD.review_status IS NOT NEW.review_status OR OLD.collection_enabled IS NOT NEW.collection_enabled
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (NEW.id);
END;
CREATE TRIGGER catalog_stats_artworks_insert AFTER INSERT ON artworks
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT NEW.artist_id);
END;
CREATE TRIGGER catalog_stats_artworks_delete AFTER DELETE ON artworks
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT OLD.artist_id);
END;
CREATE TRIGGER catalog_stats_artworks_update AFTER UPDATE OF artist_id,kind,rating,ai_status,metadata_state,visible ON artworks
WHEN OLD.artist_id IS NOT NEW.artist_id OR OLD.kind IS NOT NEW.kind OR OLD.rating IS NOT NEW.rating OR OLD.ai_status IS NOT NEW.ai_status OR OLD.metadata_state IS NOT NEW.metadata_state OR OLD.visible IS NOT NEW.visible
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT OLD.artist_id UNION SELECT NEW.artist_id);
END;
CREATE TRIGGER catalog_stats_image_pages_insert AFTER INSERT ON image_pages
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_image_pages_delete AFTER DELETE ON image_pages
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id);
END;
CREATE TRIGGER catalog_stats_image_pages_update AFTER UPDATE OF illust_id,page_index,width,height,media_state ON image_pages
WHEN OLD.illust_id IS NOT NEW.illust_id OR OLD.page_index IS NOT NEW.page_index OR OLD.width IS NOT NEW.width OR OLD.height IS NOT NEW.height OR OLD.media_state IS NOT NEW.media_state
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id UNION SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_tags_insert AFTER INSERT ON artwork_tags
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_tags_delete AFTER DELETE ON artwork_tags
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_tags_update AFTER UPDATE OF illust_id,tag_id ON artwork_tags
WHEN OLD.illust_id IS NOT NEW.illust_id OR OLD.tag_id IS NOT NEW.tag_id
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id UNION SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_preferences_insert AFTER INSERT ON artwork_preferences
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_preferences_delete AFTER DELETE ON artwork_preferences
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id);
END;
CREATE TRIGGER catalog_stats_artwork_preferences_update AFTER UPDATE OF illust_id,value ON artwork_preferences
WHEN OLD.illust_id IS NOT NEW.illust_id OR OLD.value IS NOT NEW.value
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id UNION SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_image_feedback_insert AFTER INSERT ON image_feedback
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_image_feedback_delete AFTER DELETE ON image_feedback
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id);
END;
CREATE TRIGGER catalog_stats_image_feedback_update AFTER UPDATE OF illust_id,page_index,value ON image_feedback
WHEN OLD.illust_id IS NOT NEW.illust_id OR OLD.page_index IS NOT NEW.page_index OR OLD.value IS NOT NEW.value
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT artist_id FROM artworks WHERE id=OLD.illust_id UNION SELECT artist_id FROM artworks WHERE id=NEW.illust_id);
END;
CREATE TRIGGER catalog_stats_tags_update AFTER UPDATE OF normalized_name ON tags
WHEN OLD.normalized_name IS NOT NEW.normalized_name
BEGIN
 UPDATE catalog_artist_stats SET dirty=1 WHERE dirty=0 AND artist_id IN (SELECT a.artist_id FROM artwork_tags at JOIN artworks a ON a.id=at.illust_id WHERE at.tag_id=NEW.id);
END;
