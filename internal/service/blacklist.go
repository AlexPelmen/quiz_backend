package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/store"
)

var errBlacklistedArtist = errors.New("исполнитель в чёрном списке")

// Blacklist возвращает чёрный список выбранного типа.
func (a *App) Blacklist(ctx context.Context, resource string) ([]domain.BlacklistEntry, error) {
	if !domain.BlacklistResource(resource) {
		return nil, domain.ErrInvalid
	}

	return a.uow.Blacklist(ctx, resource)
}

// AddBlacklist сохраняет запись в списке и удаляет из каталога, если это трек.
func (a *App) AddBlacklist(ctx context.Context, resource string, id uuid.UUID) (domain.BlacklistEntry, error) {
	var entry domain.BlacklistEntry

	err := a.uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		if err := tx.LockBlacklist(ctx, true); err != nil {
			return err
		}

		var err error

		entry, err = tx.AddBlacklist(ctx, resource, id)
		if err != nil || resource != "tracks" {
			return err
		}

		if err := tx.Tracks.Delete(ctx, id); !errors.Is(err, domain.ErrNotFound) {
			return err
		}

		return nil
	})

	return entry, err
}

// RemoveBlacklist убирает запрет на будущий импорт объекта.
func (a *App) RemoveBlacklist(ctx context.Context, resource string, id uuid.UUID) error {
	if !domain.BlacklistResource(resource) {
		return domain.ErrInvalid
	}

	return a.uow.RemoveBlacklist(ctx, resource, id)
}

func artistIdentity(artist domain.Artist) domain.BlacklistEntry {
	return domain.BlacklistEntry{Resource: "artists", ID: artist.ID, Name: artist.Name,
		YTMusicID: artist.YTMusicID, GeniusID: artist.GeniusID, MusicBrainzID: artist.MusicBrainzID}
}

func checkBlacklistedArtist(ctx context.Context, db *store.UnitOfWork, artist domain.Artist) error {
	blocked, err := db.IsBlacklisted(ctx, artistIdentity(artist))
	if err != nil {
		return err
	}

	if blocked {
		return errBlacklistedArtist
	}

	return nil
}

func filterBlacklistedTracks(
	ctx context.Context, db *store.UnitOfWork, tracks []source.Song, artist string,
) ([]source.Song, error) {
	return filterBlacklisted(ctx, db, tracks, func(song source.Song) domain.BlacklistEntry {
		return domain.BlacklistEntry{Resource: "tracks", Name: song.Title, ArtistName: artist,
			YTMusicID: song.YTMusicID, GeniusID: optionalID(song.ID), MusicBrainzID: song.MusicBrainzID}
	})
}

func filterBlacklistedAlbums(
	ctx context.Context, db *store.UnitOfWork, albums []source.Album, artist string,
) ([]source.Album, error) {
	return filterBlacklisted(ctx, db, albums, func(album source.Album) domain.BlacklistEntry {
		return domain.BlacklistEntry{Resource: "albums", Name: album.Name, ArtistName: artist,
			YTMusicID: album.YTMusicID, GeniusID: optionalID(album.ID), MusicBrainzID: album.MusicBrainzID}
	})
}

func filterBlacklisted[T any](
	ctx context.Context, db *store.UnitOfWork, candidates []T, identify func(T) domain.BlacklistEntry,
) ([]T, error) {
	if len(candidates) == 0 {
		return candidates, nil
	}

	entries := make([]domain.BlacklistEntry, len(candidates))
	for i, candidate := range candidates {
		entries[i] = identify(candidate)
	}

	matches, err := db.BlacklistMatches(ctx, entries)
	if err != nil {
		return nil, err
	}

	eligible := make([]T, 0, len(candidates))
	for i, candidate := range candidates {
		if !matches[i].Blocked {
			eligible = append(eligible, candidate)
		}
	}

	return eligible, nil
}
