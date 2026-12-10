-- Remove dislike feedback left on pages/works already pruned by trim or old-artwork removal.
DELETE FROM image_feedback
WHERE value='dislike'
  AND EXISTS (
    SELECT 1 FROM artworks w
    WHERE w.id=image_feedback.illust_id
      AND w.kind<>'manga'
      AND (w.visible=0 OR w.retained_page_indices IS NOT NULL)
  )
  AND NOT EXISTS (
    SELECT 1 FROM image_pages p
    WHERE p.illust_id=image_feedback.illust_id
      AND p.page_index=image_feedback.page_index
  );

DELETE FROM artwork_preferences
WHERE value='dislike'
  AND EXISTS (
    SELECT 1 FROM artworks w
    WHERE w.id=artwork_preferences.illust_id
      AND w.kind<>'manga'
      AND w.visible=0
      AND w.retained_page_indices='[]'
  );
