CREATE TABLE catalog_analysis_settings (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    value jsonb NOT NULL
);

ALTER TABLE parse_runs DROP CONSTRAINT parse_runs_provider_check;
ALTER TABLE parse_runs ADD CONSTRAINT parse_runs_provider_check
    CHECK (provider IN ('','yt_music','genius','musicbrainz','yt_music_metadata','catalog_analysis'));

ALTER TABLE artists
    ADD COLUMN target_tracks_num integer CHECK (target_tracks_num > 0),
    ADD COLUMN target_albums_num integer CHECK (target_albums_num > 0),
    ADD COLUMN tracks integer NOT NULL DEFAULT 0 CHECK (tracks >= 0),
    ADD COLUMN albums integer NOT NULL DEFAULT 0 CHECK (albums >= 0);

UPDATE artists a SET tracks = counts.n
FROM (SELECT artist_id, count(*) AS n FROM artist_to_track GROUP BY artist_id) counts
WHERE counts.artist_id = a.id;

UPDATE artists a SET albums = counts.n
FROM (SELECT artist_id, count(*) AS n FROM artist_to_album GROUP BY artist_id) counts
WHERE counts.artist_id = a.id;

ALTER TABLE artist_provider_lists DROP CONSTRAINT artist_provider_lists_album_limit_check;
ALTER TABLE artist_provider_lists RENAME COLUMN album_limit TO checked_target;
ALTER TABLE artist_provider_lists ALTER COLUMN checked_target SET DEFAULT 0;
UPDATE artist_provider_lists SET checked_target=0 WHERE kind<>'albums';
ALTER TABLE artist_provider_lists ADD CHECK (checked_target >= 0);
ALTER TABLE artist_track_shortlists DROP CONSTRAINT artist_track_shortlists_track_ids_check;
ALTER TABLE artist_track_shortlists ADD CHECK (cardinality(track_ids) > 0);
ALTER TABLE artist_album_shortlists DROP CONSTRAINT artist_album_shortlists_album_ids_check;
ALTER TABLE artist_album_shortlists ADD CHECK (cardinality(album_ids) > 0);

CREATE FUNCTION maintain_artist_catalog_size() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE counter text := TG_ARGV[0];
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.artist_id = OLD.artist_id THEN
        RETURN NULL;
    END IF;
    IF TG_OP IN ('UPDATE','DELETE') THEN
        EXECUTE format('UPDATE artists SET %1$I=%1$I-1 WHERE id=$1', counter) USING OLD.artist_id;
        DELETE FROM artist_provider_lists WHERE artist_id=OLD.artist_id
            AND (kind=counter OR (counter='tracks' AND kind='tracks_ranked_20'));
    END IF;
    IF TG_OP IN ('INSERT','UPDATE') THEN
        EXECUTE format('UPDATE artists SET %1$I=%1$I+1 WHERE id=$1', counter) USING NEW.artist_id;
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER artist_track_count AFTER INSERT OR DELETE OR UPDATE OF artist_id ON artist_to_track
    FOR EACH ROW EXECUTE FUNCTION maintain_artist_catalog_size('tracks');
CREATE TRIGGER artist_album_count AFTER INSERT OR DELETE OR UPDATE OF artist_id ON artist_to_album
    FOR EACH ROW EXECUTE FUNCTION maintain_artist_catalog_size('albums');

CREATE OR REPLACE VIEW catalog_artists AS
SELECT a.id,a.name,a.full_name,a.country,a.logo_download_id,a.tags,a.artists,a.genius_id,
    a.music_brainz_id,a.manual_fields,a.error,a.lease_until,a.created_at,a.updated_at,
    a.yt_plays,a.yt_subs,a.asked,a.guessed,a.excluded_from_quiz,a.yt_music_id,a.members_known,m.missing_fields,
    CASE WHEN a.status IN ('parsed','partial') AND a.provider_parsed THEN
        CASE WHEN cardinality(m.missing_fields)>0 OR
            (NOT a.excluded_from_quiz AND (a.tracks<a.target_tracks_num OR a.albums<a.target_albums_num))
        THEN 'partial' ELSE 'parsed' END
    WHEN a.status='parsed' AND NOT a.excluded_from_quiz
        AND (a.tracks<a.target_tracks_num OR a.albums<a.target_albums_num) THEN 'partial'
    WHEN a.status='parsed' AND cardinality(m.missing_fields)>0 THEN 'manual' ELSE a.status END AS status,
    COALESCE(NULLIF(a.yt_music_url,''), CASE WHEN a.yt_music_id IS NOT NULL
        THEN 'https://music.youtube.com/channel/' || a.yt_music_id ELSE '' END) AS yt_music_url,
    a.target_tracks_num,a.target_albums_num,a.tracks,a.albums
FROM artists a LEFT JOIN downloads d ON d.id=a.logo_download_id
CROSS JOIN LATERAL (SELECT array_remove(ARRAY[
    CASE WHEN a.full_name='' THEN 'full_name' END,
    CASE WHEN a.country='' THEN 'country' END,
    CASE WHEN NOT a.members_known THEN 'artists' END,
    CASE WHEN a.yt_plays IS NULL THEN 'yt_plays' END,
    CASE WHEN a.yt_subs IS NULL THEN 'yt_subs' END,
    CASE WHEN d.id IS NULL OR d.status IN ('manual','errored') THEN 'logo' END,
    CASE WHEN a.provider_parsed AND a.albums=0 THEN 'albums' END,
    CASE WHEN a.provider_parsed AND a.tracks=0 THEN 'tracks' END
],NULL) AS missing_fields) m;
