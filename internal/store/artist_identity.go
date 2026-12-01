package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
)

// FindIdentity ищет исполнителя прежде всего по YouTube Music ID, затем по имени.
func (r ArtistRepository) FindIdentity(ctx context.Context, ytID *string, name string) (domain.Artist, error) {
	return one[domain.Artist](ctx, r.db, `SELECT * FROM catalog_artists
		WHERE yt_music_id=$1 OR ($2<>'' AND lower(trim(name))=lower(trim($2))
		    AND ($1::text IS NULL OR yt_music_id IS NULL))
		ORDER BY (yt_music_id=$1) DESC NULLS LAST LIMIT 1`, []any{ytID, name})
}

// LockYTIdentity сериализует присвоение ID YouTube Music до конца транзакции.
func (r ArtistRepository) LockYTIdentity(ctx context.Context, ytID string) error {
	_, err := r.db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('artist:yt:' || $1,0))", ytID)
	return translate(err)
}

// SetQuizExclusion обновляет участие в генерации, сохраняя состояние и другие поля карточки.
func (r ArtistRepository) SetQuizExclusion(ctx context.Context, id uuid.UUID, excluded bool) error {
	return execute(ctx, r.db, "UPDATE artists SET excluded_from_quiz=$2,updated_at=now() WHERE id=$1", []any{id, excluded})
}

// FindOrCreateCredit возвращает существующего соавтора или создаёт исключённую карточку.
func (r ArtistRepository) FindOrCreateCredit(ctx context.Context, name string, ytID *string) (domain.Artist, error) {
	if ytID != nil {
		if err := r.LockYTIdentity(ctx, *ytID); err != nil {
			return domain.Artist{}, err
		}
	}
	artist, err := r.FindIdentity(ctx, ytID, name)
	if errors.Is(err, domain.ErrNotFound) {
		_, err = r.db.Exec(ctx, `INSERT INTO artists (id,name,yt_music_id,excluded_from_quiz)
			VALUES ($1,$2,$3,true) ON CONFLICT DO NOTHING`, uuid.New(), name, ytID)
		if err != nil {
			return domain.Artist{}, translate(err)
		}
		artist, err = r.FindIdentity(ctx, ytID, name)
		if errors.Is(err, domain.ErrNotFound) {
			return artist, fmt.Errorf("%w: имя соавтора %q занято исполнителем с другим YouTube Music ID", domain.ErrConflict, name)
		}
	}
	if err != nil || ytID == nil || artist.YTMusicID != nil {
		return artist, err
	}
	if err = execute(ctx, r.db, `UPDATE artists SET yt_music_id=$2
		WHERE id=$1 AND yt_music_id IS NULL`, []any{artist.ID, ytID}); err != nil {
		return artist, err
	}
	artist.YTMusicID = ytID
	return artist, nil
}

// ResolveYTIdentity присваивает внешний ID либо объединяет карточку с его владельцем.
// Вызывается внутри транзакции. При объединении возвращает ID сохранённой карточки.
func (r ArtistRepository) ResolveYTIdentity(ctx context.Context, id uuid.UUID, ytID string) (uuid.UUID, error) {
	if err := r.LockYTIdentity(ctx, ytID); err != nil {
		return uuid.Nil, err
	}
	type identity struct {
		ID        uuid.UUID
		YTMusicID *string
	}
	rows, err := query[identity](ctx, r.db, `SELECT id,yt_music_id FROM artists
		WHERE id=$1 OR yt_music_id=$2 ORDER BY id FOR UPDATE`, []any{id, ytID})
	if err != nil {
		return uuid.Nil, err
	}
	var existing uuid.UUID
	var current bool
	for _, row := range rows {
		if row.ID == id {
			current = true
			if row.YTMusicID != nil && *row.YTMusicID != ytID {
				return uuid.Nil, domain.ErrConflict
			}
		} else {
			existing = row.ID
		}
	}
	if !current {
		return uuid.Nil, domain.ErrNotFound
	}
	if existing == uuid.Nil {
		return id, execute(ctx, r.db, "UPDATE artists SET yt_music_id=$2 WHERE id=$1", []any{id, ytID})
	}
	for _, sql := range []string{
		`WITH moved AS (DELETE FROM artist_to_track WHERE artist_id=$1 RETURNING track_id,is_primary)
		INSERT INTO artist_to_track(track_id,artist_id,is_primary) SELECT track_id,$2,is_primary FROM moved
		ON CONFLICT (track_id,artist_id) DO UPDATE SET is_primary=artist_to_track.is_primary OR EXCLUDED.is_primary`,
		`WITH moved AS (DELETE FROM artist_to_album WHERE artist_id=$1 RETURNING album_id,is_primary)
		INSERT INTO artist_to_album(album_id,artist_id,is_primary) SELECT album_id,$2,is_primary FROM moved
		ON CONFLICT (album_id,artist_id) DO UPDATE SET is_primary=artist_to_album.is_primary OR EXCLUDED.is_primary`,
		"UPDATE quiz_questions SET artist_id=$2 WHERE artist_id=$1",
		`UPDATE artists target SET excluded_from_quiz=false,asked=target.asked+duplicate.asked,
			guessed=target.guessed+duplicate.guessed,updated_at=now()
			FROM artists duplicate WHERE duplicate.id=$1 AND target.id=$2`,
	} {
		if _, err := r.db.Exec(ctx, sql, id, existing); err != nil {
			return uuid.Nil, translate(err)
		}
	}
	return existing, execute(ctx, r.db, "DELETE FROM artists WHERE id=$1", []any{id})
}

// FinishYTIdentity освобождает карточку после поиска её YouTube Music ID.
func (r ArtistRepository) FinishYTIdentity(ctx context.Context, id uuid.UUID, message string) error {
	return execute(ctx, r.db, `UPDATE artists SET status=CASE WHEN $2='' THEN 'created' ELSE 'error' END,
		error=$2,lease_until=NULL,updated_at=now() WHERE id=$1 AND status='processing'`, []any{id, message})
}
