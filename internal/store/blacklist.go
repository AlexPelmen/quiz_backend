package store

import (
	"context"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
)

// LockBlacklist согласует сохранение импорта с изменениями списка.
// Блокировку нужно брать перед первым чтением в транзакции.
func (u *UnitOfWork) LockBlacklist(ctx context.Context, write bool) error {
	sql := "LOCK TABLE catalog_blacklist IN SHARE MODE"
	if write {
		sql = "LOCK TABLE catalog_blacklist IN SHARE ROW EXCLUSIVE MODE"
	}

	_, err := u.db.Exec(ctx, sql)

	return translate(err)
}

// Blacklist возвращает чёрный список одного типа.
func (u *UnitOfWork) Blacklist(ctx context.Context, resource string) ([]domain.BlacklistEntry, error) {
	return query[domain.BlacklistEntry](ctx, u.db, `SELECT * FROM catalog_blacklist WHERE resource=$1
		ORDER BY lower(name),lower(artist_name),id`, []any{resource})
}

// AddBlacklist сохраняет идентификаторы существующей записи каталога.
func (u *UnitOfWork) AddBlacklist(ctx context.Context, resource string, id uuid.UUID) (domain.BlacklistEntry, error) {
	var source string

	switch resource {
	case "artists":
		source = `SELECT id,name,'' AS artist_name,yt_music_id,genius_id,music_brainz_id FROM artists WHERE id=$2`
	case "albums":
		source = `SELECT al.id,al.name,a.name AS artist_name,al.yt_music_id,al.genius_id,al.music_brainz_id
			FROM catalog_albums al JOIN artists a ON a.id=al.artist_id WHERE al.id=$2`
	case "tracks":
		source = `SELECT t.id,t.name,a.name AS artist_name,t.yt_music_id,t.genius_id,t.music_brainz_id
			FROM tracks t JOIN artist_to_track owner ON owner.track_id=t.id AND owner.is_primary
			JOIN artists a ON a.id=owner.artist_id WHERE t.id=$2`
	default:
		return domain.BlacklistEntry{}, domain.ErrInvalid
	}

	return one[domain.BlacklistEntry](ctx, u.db, `WITH saved AS (
		INSERT INTO catalog_blacklist (resource,id,name,artist_name,yt_music_id,genius_id,musicbrainz_id)
		SELECT $1,c.* FROM (`+source+`) c WHERE true ON CONFLICT (resource,id) DO NOTHING RETURNING *
	) SELECT * FROM saved UNION ALL SELECT * FROM catalog_blacklist WHERE resource=$1 AND id=$2`, []any{resource, id})
}

// RemoveBlacklist разрешает парсеру заново находить запись.
func (u *UnitOfWork) RemoveBlacklist(ctx context.Context, resource string, id uuid.UUID) error {
	return execute(ctx, u.db, "DELETE FROM catalog_blacklist WHERE resource=$1 AND id=$2", []any{resource, id})
}

// IsBlacklisted проверяет одну запись по каталогу и внешним идентификаторам.
func (u *UnitOfWork) IsBlacklisted(ctx context.Context, entry domain.BlacklistEntry) (bool, error) {
	var blocked bool

	err := u.db.QueryRow(ctx, "SELECT catalog_blacklisted($1,$2,$3,$4,$5,$6,$7)",
		entry.Resource, entry.ID, entry.Name, entry.ArtistName, entry.YTMusicID, entry.GeniusID, entry.MusicBrainzID).
		Scan(&blocked)

	return blocked, translate(err)
}

// BlacklistMatches проверяет найденный материал одним запросом в порядке получения.
func (u *UnitOfWork) BlacklistMatches(ctx context.Context, entries []domain.BlacklistEntry) ([]struct{ Blocked bool }, error) {
	return query[struct{ Blocked bool }](ctx, u.db, `SELECT catalog_blacklisted(
		e.resource,e.id,e.name,e.artist_name,e.yt_music_id,e.genius_id,e.musicbrainz_id
	) AS blocked FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS item(value,pos)
	CROSS JOIN LATERAL jsonb_to_record(item.value) AS e(
		resource text,id uuid,name text,artist_name text,yt_music_id text,genius_id bigint,musicbrainz_id text
	) ORDER BY item.pos`, []any{entries})
}
