UPDATE tracks t
SET tags = a.tags, updated_at = now()
FROM artist_to_track owner JOIN artists a ON a.id = owner.artist_id
WHERE owner.track_id = t.id AND owner.is_primary
    AND cardinality(t.tags) = 0 AND cardinality(a.tags) > 0;
