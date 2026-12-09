CREATE TABLE catalog_blacklist (
    resource text NOT NULL CHECK (resource IN ('artists','albums','tracks')),
    id uuid NOT NULL,
    name text NOT NULL,
    artist_name text NOT NULL DEFAULT '',
    yt_music_id text,
    genius_id bigint,
    musicbrainz_id text NOT NULL DEFAULT '',
    PRIMARY KEY (resource,id)
);

CREATE INDEX catalog_blacklist_yt ON catalog_blacklist(resource,yt_music_id) WHERE yt_music_id IS NOT NULL;
CREATE INDEX catalog_blacklist_genius ON catalog_blacklist(resource,genius_id) WHERE genius_id IS NOT NULL;
CREATE INDEX catalog_blacklist_mb ON catalog_blacklist(resource,musicbrainz_id) WHERE musicbrainz_id <> '';
CREATE INDEX catalog_blacklist_name ON catalog_blacklist(resource,lower(btrim(name)),lower(btrim(artist_name)));

CREATE FUNCTION catalog_blacklisted(
    p_resource text, p_id uuid, p_name text, p_artist_name text, p_yt text, p_genius bigint, p_mb text
) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1 FROM catalog_blacklist b
        WHERE b.resource = p_resource AND (
            b.id = p_id OR b.yt_music_id = p_yt OR b.genius_id = p_genius
            OR (b.musicbrainz_id <> '' AND b.musicbrainz_id = p_mb)
            OR (lower(btrim(b.name)) = lower(btrim(p_name))
                AND lower(btrim(b.artist_name)) = lower(btrim(COALESCE(p_artist_name,'')))
                AND (b.yt_music_id IS NULL OR p_yt IS NULL)
                AND (b.genius_id IS NULL OR p_genius IS NULL)
                AND (b.musicbrainz_id = '' OR COALESCE(p_mb,'') = ''))
        )
    );
$$;
