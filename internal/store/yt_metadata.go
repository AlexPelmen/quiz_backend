package store

import (
	"context"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
)

// YTMetadataRow содержит идентификаторы для проверки старой записи в YouTube Music.
type YTMetadataRow struct {
	ID              uuid.UUID
	Name            string
	YTMusicID       *string
	ArtistID        uuid.UUID
	ArtistName      string
	ArtistYTMusicID *string
	AlbumName       *string
	DurationSeconds *int
}

// YTMetadataPage обходит только непроверенные треки в устойчивом порядке.
func (r TrackRepository) YTMetadataPage(ctx context.Context, after uuid.UUID, cutoff time.Time) ([]YTMetadataRow, error) {
	return query[YTMetadataRow](ctx, r.db, `SELECT t.id,t.name,t.yt_music_id,artist.id AS artist_id,
		artist.name AS artist_name,artist.yt_music_id AS artist_yt_music_id,
		COALESCE(t.album_name,album.name) AS album_name,t.duration_seconds
		FROM tracks t JOIN artist_to_track owner ON owner.track_id=t.id AND owner.is_primary
		JOIN artists artist ON artist.id=owner.artist_id LEFT JOIN albums album ON album.id=t.album_id
		WHERE t.id>$1 AND t.created_at<=$2 AND t.yt_metadata_checked_at IS NULL ORDER BY t.id LIMIT 100`,
		[]any{after, cutoff})
}

// YTMetadataPage обходит только непроверенные альбомы в устойчивом порядке.
func (r AlbumRepository) YTMetadataPage(ctx context.Context, after uuid.UUID, cutoff time.Time) ([]YTMetadataRow, error) {
	return query[YTMetadataRow](ctx, r.db, `SELECT a.id,a.name,a.yt_music_id,artist.id AS artist_id,
		artist.name AS artist_name,artist.yt_music_id AS artist_yt_music_id,
		NULL::text AS album_name,NULL::integer AS duration_seconds
		FROM albums a JOIN artist_to_album owner ON owner.album_id=a.id AND owner.is_primary
		JOIN artists artist ON artist.id=owner.artist_id
		WHERE a.id>$1 AND a.created_at<=$2 AND a.yt_metadata_checked_at IS NULL ORDER BY a.id LIMIT 100`,
		[]any{after, cutoff})
}

// SaveYTMetadata дополняет трек; отметку проверки ставит только после ответа источника.
func (r TrackRepository) SaveYTMetadata(ctx context.Context, track domain.Track, checked bool) error {
	return execute(ctx, r.db, `UPDATE tracks SET excluded_from_quiz=excluded_from_quiz OR $2,live=live OR $3,
		album_name=COALESCE(album_name,$5),release_year=COALESCE(release_year,$6),
		yt_metadata_checked_at=CASE WHEN $4 THEN now() ELSE yt_metadata_checked_at END
		WHERE id=$1`, []any{track.ID, track.ExcludedFromQuiz, track.Live, checked, track.AlbumName, track.ReleaseYear})
}

// SaveYTMetadata применяет правила названия к альбому и фиксирует проверку.
func (r AlbumRepository) SaveYTMetadata(ctx context.Context, id uuid.UUID, excluded, checked bool) error {
	return execute(ctx, r.db, `UPDATE albums SET excluded_from_quiz=excluded_from_quiz OR $2,
		yt_metadata_checked_at=CASE WHEN $3 THEN now() ELSE yt_metadata_checked_at END
		WHERE id=$1`, []any{id, excluded, checked})
}
