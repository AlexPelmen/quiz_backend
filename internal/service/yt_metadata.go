package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/store"
)

func (p *providerParser) processMetadata(ctx context.Context) error {
	cache := make(map[string]source.Album)
	for _, albums := range []bool{true, false} {
		read := p.app.uow.Tracks.YTMetadataPage
		if albums {
			read = p.app.uow.Albums.YTMetadataPage
		}
		after := uuid.Nil
		for {
			rows, err := read(ctx, after, p.run.CreatedAt)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				if err = p.checkMetadataRow(ctx, row, albums, cache); err != nil {
					if errors.Is(err, errParsingStopped) {
						return nil
					}
					return err
				}
				after = row.ID
			}
		}
	}
	return nil
}

func (p *providerParser) checkMetadataRow(ctx context.Context, row store.YTMetadataRow,
	albums bool, cache map[string]source.Album,
) error {
	p.artist = domain.Artist{ID: row.ArtistID, Name: row.ArtistName, YTMusicID: row.ArtistYTMusicID}
	p.issues = nil
	lookupCtx, cancel := context.WithTimeout(ctx, time.Duration(p.settings.TaskTimeoutSeconds)*time.Second)
	defer cancel()

	var title string
	var credits []source.Credit
	var albumName *string
	var year *int
	var checked bool
	var err error
	if albums {
		var album source.Album
		album, checked, err = p.metadataAlbum(lookupCtx, row, cache)
		title, credits = album.Name, album.Artists
	} else {
		var track source.Song
		track, checked, err = p.metadataTrack(lookupCtx, row, cache)
		title, credits, albumName, year = track.Title, track.Artists, track.AlbumName, track.ReleaseYear
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	local, remote := analyzeCatalogTitle(row.Name), analyzeCatalogTitle(title)
	if errors.Is(err, errParsingStopped) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		checked = false
		p.event(ctx, "Метаданные · "+row.Name, "Истёк срок обработки записи")
		err = nil
		p.run.Errors++
	}
	if err != nil && !errors.Is(err, errProviderStopped) {
		return err
	}
	if checked && title == "" {
		p.event(ctx, "Метаданные · "+row.Name, "Однозначное совпадение в YouTube Music отсутствует")
	}

	p.run.Processed++
	if !checked {
		p.run.Failed++
	} else if albums {
		p.run.Albums++
	} else {
		p.run.Tracks++
	}
	saveErr := p.app.uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		excluded := local.excluded || remote.excluded
		link := tx.Tracks.AddCoartist
		var updateErr error
		if albums {
			link = tx.Albums.AddCoartist
			updateErr = tx.Albums.SaveYTMetadata(ctx, row.ID, excluded, checked)
		} else {
			updateErr = tx.Tracks.SaveYTMetadata(ctx, domain.Track{
				ID: row.ID, ExcludedFromQuiz: excluded, Live: local.live || remote.live, AlbumName: albumName, ReleaseYear: year,
			}, checked)
		}
		if errors.Is(updateErr, domain.ErrNotFound) {
			return nil // Запись могли удалить в админке во время запроса к YouTube Music.
		}
		if updateErr != nil {
			return updateErr
		}
		if err := p.linkCredits(ctx, tx, p.artist, credits, link, row.ID, row.Name, title); err != nil {
			return err
		}
		_, renewErr := tx.Runs.Renew(ctx, p.run, p.settings.TaskTimeoutSeconds+30)
		if renewErr != nil {
			return renewErr
		}
		return tx.Runs.SaveProviderCounts(ctx, p.run)
	})
	return errors.Join(err, saveErr)
}

func (p *providerParser) metadataAlbum(ctx context.Context, row store.YTMetadataRow, cache map[string]source.Album) (source.Album, bool, error) {
	id := row.YTMusicID
	if id == nil {
		data, ok, err := p.yt(ctx, "Поиск альбома · "+row.Name, "search_album", row.Name, row.ID)
		if !ok || len(data.Albums) != 1 {
			return source.Album{}, ok, err
		}
		id = data.Albums[0].YTMusicID
	}
	if id == nil {
		return source.Album{}, true, nil
	}
	return p.metadataRelease(ctx, row, *id, cache)
}

func (p *providerParser) metadataRelease(ctx context.Context, row store.YTMetadataRow, id string,
	cache map[string]source.Album,
) (source.Album, bool, error) {
	if album, exists := cache[id]; exists {
		return album, true, nil
	}
	data, ok, err := p.yt(ctx, "Карточка альбома · "+row.Name, "album", id, row.ID)
	if !ok || len(data.Albums) != 1 {
		return source.Album{}, ok, err
	}
	album := data.Albums[0]
	cache[id] = album
	return album, true, nil
}

func (p *providerParser) metadataTrack(ctx context.Context, row store.YTMetadataRow, cache map[string]source.Album) (source.Song, bool, error) {
	var track source.Song
	id := row.YTMusicID
	if id == nil {
		hint := source.Song{Title: row.Name, Duration: row.DurationSeconds}
		if row.AlbumName != nil {
			hint.Album = &source.Album{Name: *row.AlbumName}
		}
		data, ok, err := p.yt(ctx, "Поиск трека · "+row.Name, "search_song", "", row.ID, hint)
		if !ok || len(data.Tracks) != 1 {
			return track, ok, err
		}
		track = data.Tracks[0]
		id = track.YTMusicID
	}
	if id == nil {
		return track, true, nil
	}
	data, ok, err := p.yt(ctx, "Состав трека · "+row.Name, "track_metadata", *id, row.ID)
	if !ok {
		return track, false, err
	}
	if len(data.Tracks) == 1 {
		details := data.Tracks[0]
		track.Title = details.Title
		track.Artists = append(track.Artists, details.Artists...)
		track.Album = firstKnown(details.Album, track.Album)
	} else if track.Title != "" {
		p.event(ctx, "Состав трека · "+row.Name, fmt.Sprintf("YouTube Music не вернул строку с videoId %s", *id))
	}
	if track.Album == nil || track.Album.YTMusicID == nil {
		return track, true, nil
	}
	album, checked, err := p.metadataRelease(ctx, row, *track.Album.YTMusicID, cache)
	track.AlbumName, track.ReleaseYear = releaseFields(album)
	return track, checked, err
}
