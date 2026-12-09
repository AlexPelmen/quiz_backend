package store

import (
	"context"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
)

// ClaimProvider забирает исполнителя и обрабатывает его не чаще раза за прогон.
func (r ArtistRepository) ClaimProvider(ctx context.Context, seconds int, startedAt time.Time, provider string, defaults []domain.CatalogTarget) (domain.Artist, error) {
	id, err := one[struct{ ID uuid.UUID }](ctx, r.db, `UPDATE artists SET status='processing',
        provider_parsed=provider_parsed OR NOT excluded_from_quiz,
        lease_until=now()+make_interval(secs=>$1),updated_at=now() WHERE id=(
        SELECT a.id FROM artists a JOIN catalog_artists c ON c.id=a.id
        CROSS JOIN LATERAL (
            SELECT COALESCE(a.target_tracks_num,t.tracks) AS tracks,COALESCE(a.target_albums_num,t.albums) AS albums
            FROM jsonb_to_recordset($4::jsonb) AS t(subscribers bigint,tracks integer,albums integer)
            WHERE t.subscribers<=COALESCE(a.yt_subs,0) ORDER BY t.subscribers DESC LIMIT 1
        ) target
        WHERE ((NOT a.excluded_from_quiz AND ((a.status='processing' AND a.lease_until<now()) OR (a.updated_at <= $2 AND (
            a.status IN ('created','error','errored') OR
            (a.status IN ('partial','parsed') AND (($3='yt_music' AND a.yt_music_id IS NOT NULL AND NOT EXISTS (
                SELECT 1 FROM artist_provider_lists WHERE artist_id=a.id AND provider='yt_music' AND kind='tracks_ranked_20'
            )) OR cardinality(array_remove(array_remove(c.missing_fields,'tracks'),'albums'))>0 OR EXISTS (
                SELECT 1 FROM catalog_albums al JOIN artist_to_album link ON link.album_id=al.id
                WHERE link.artist_id=a.id AND cardinality(al.missing_fields)>0
                AND NOT catalog_blacklisted('albums',al.id,al.name,a.name,al.yt_music_id,al.genius_id,al.music_brainz_id)
            ) OR EXISTS (
                SELECT 1 FROM catalog_tracks t WHERE t.artist_id=a.id AND cardinality(t.missing_fields)>0
            ) OR EXISTS (
                SELECT 1 FROM (VALUES ('tracks',a.tracks,target.tracks),('albums',a.albums,target.albums)) tally(kind,actual,goal)
                WHERE actual<goal AND NOT EXISTS (SELECT 1 FROM artist_provider_lists l
                    WHERE l.artist_id=a.id AND l.provider=$3 AND l.kind=tally.kind AND l.checked_target>=tally.goal)
            ) OR a.target_tracks_num IS NULL OR a.target_albums_num IS NULL))
        )))) OR (a.excluded_from_quiz AND $3='yt_music' AND (
            (a.status='processing' AND a.lease_until<now()) OR
            (a.yt_music_id IS NULL AND a.updated_at <= $2 AND a.status IN ('created','error','errored'))
        )))
        AND NOT catalog_blacklisted('artists',a.id,a.name,'',a.yt_music_id,a.genius_id,a.music_brainz_id)
        ORDER BY CASE WHEN a.status='created' THEN 1 ELSE 0 END,a.created_at,a.id
        FOR UPDATE OF a SKIP LOCKED LIMIT 1) RETURNING id`, []any{seconds, startedAt, provider, defaults})
	if err != nil {
		return domain.Artist{}, err
	}
	return r.Get(ctx, id.ID)
}

// FillProvider дополняет пустые поля исполнителя, удерживая захват очереди.
func (r ArtistRepository) FillProvider(ctx context.Context, a domain.Artist) error {
	return execute(ctx, r.db, `UPDATE artists SET
        name=CASE WHEN name=yt_music_url AND yt_music_url<>'' AND $12<>'' THEN $12 ELSE name END,
        full_name=COALESCE(NULLIF(full_name,''),$2),country=COALESCE(NULLIF(country,''),$3),
        artists=CASE WHEN NOT members_known AND $4 THEN $5 ELSE artists END,
        members_known=members_known OR $4,
        yt_subs=COALESCE(yt_subs,$6),yt_plays=COALESCE(yt_plays,$7),
        yt_music_id=COALESCE(yt_music_id,$8),genius_id=COALESCE(genius_id,$9),
        music_brainz_id=COALESCE(NULLIF(music_brainz_id,''),$10),
        logo_download_id=CASE WHEN logo_download_id IS NULL OR EXISTS (
            SELECT 1 FROM downloads WHERE id=logo_download_id AND status IN ('manual','errored'))
            THEN COALESCE($11,logo_download_id) ELSE logo_download_id END
        WHERE id=$1 AND status='processing'`, []any{
		a.ID, a.FullName, a.Country, a.MembersKnown, a.Artists, a.YtSubs, a.YtPlays, a.YTMusicID, a.GeniusID, a.MusicBrainzID, a.LogoDownloadID, a.Name,
	})
}

// FinishProvider освобождает захват после сохранения результатов провайдера.
func (r ArtistRepository) FinishProvider(ctx context.Context, id uuid.UUID, message string) error {
	return execute(ctx, r.db, `UPDATE artists SET status=CASE WHEN $2<>'' THEN 'error'
        WHEN tracks<target_tracks_num OR albums<target_albums_num
        OR EXISTS (SELECT 1 FROM catalog_artists WHERE id=$1 AND cardinality(missing_fields)>0)
        THEN 'partial' ELSE 'parsed' END,
        error=$2,lease_until=NULL,updated_at=now() WHERE id=$1 AND status='processing'`, []any{id, message})
}

// ResetTrackRanking разрешает повторно собрать подборку YouTube Music.
func (r ArtistRepository) ResetTrackRanking(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.Exec(ctx, `DELETE FROM artist_provider_lists
        WHERE artist_id=$1 AND provider='yt_music' AND kind='tracks_ranked_20'`, id)
	return translate(err)
}

// ProviderLists читает списки, которые провайдер уже вернул без ошибки.
func (r ArtistRepository) ProviderLists(ctx context.Context, id uuid.UUID, provider string, trackTarget, albumTarget int) ([]string, error) {
	rows, err := query[struct{ Kind string }](ctx, r.db, `SELECT kind FROM artist_provider_lists
        WHERE artist_id=$1 AND provider=$2
        AND checked_target >= CASE kind WHEN 'tracks' THEN $3 WHEN 'albums' THEN $4 ELSE 0 END`,
		[]any{id, provider, trackTarget, albumTarget})
	kinds := make([]string, 0, len(rows))
	for _, row := range rows {
		kinds = append(kinds, row.Kind)
	}
	return kinds, err
}

// FinishProviderList фиксирует завершённую выборку источника, включая пустой результат.
func (r ArtistRepository) FinishProviderList(ctx context.Context, id uuid.UUID, provider, kind string, target int) error {
	_, err := r.db.Exec(ctx, `INSERT INTO artist_provider_lists(artist_id,provider,kind,checked_target)
        VALUES($1,$2,$3,$4) ON CONFLICT (artist_id,provider,kind) DO UPDATE
        SET checked_target=GREATEST(artist_provider_lists.checked_target,excluded.checked_target)`, id, provider, kind, target)
	return translate(err)
}

// SaveProviderCounts обновляет счётчики текущего прогона.
func (r RunRepository) SaveProviderCounts(ctx context.Context, run domain.ParseRun) error {
	return execute(ctx, r.db, `UPDATE parse_runs SET fields=$2,albums=$3,tracks=$4,errors=$5,
        processed=$6,failed=$7,updated_at=now() WHERE id=$1`,
		[]any{run.ID, run.Fields, run.Albums, run.Tracks, run.Errors, run.Processed, run.Failed})
}

// SetProviderError сохраняет или снимает отметку сбоя сценария для альбома или трека.
func (r RunRepository) SetProviderError(ctx context.Context, id uuid.UUID, provider, scenario string, failed bool) error {
	if failed {
		_, err := r.db.Exec(ctx, `WITH album_error AS (
            INSERT INTO album_parse_errors(entity_id,provider,scenario)
            SELECT id,$2,$3 FROM albums WHERE id=$1 ON CONFLICT DO NOTHING
        ) INSERT INTO track_parse_errors(entity_id,provider,scenario)
            SELECT id,$2,$3 FROM tracks WHERE id=$1 ON CONFLICT DO NOTHING`, id, provider, scenario)
		return translate(err)
	}
	_, err := r.db.Exec(ctx, `WITH album_error AS (
        DELETE FROM album_parse_errors WHERE entity_id=$1 AND provider=$2 AND scenario=$3
    ) DELETE FROM track_parse_errors WHERE entity_id=$1 AND provider=$2 AND scenario=$3`, id, provider, scenario)
	return translate(err)
}
