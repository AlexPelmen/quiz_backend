CREATE INDEX albums_tags ON albums USING gin(tags);
CREATE INDEX tracks_tags ON tracks USING gin(tags);
