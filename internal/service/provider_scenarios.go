package service

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/store"
)

func (p *providerParser) yt(ctx context.Context, label, op, key string, id uuid.UUID, tracks ...source.Song) (source.Catalog, bool, error) {
	var data source.Catalog
	ok, err := p.request(ctx, label, id, func(ctx context.Context) error {
		var err error
		data, err = source.YTMusicRequest(ctx, p.settings, op, key, p.artist, tracks)
		return err
	})
	return data, ok, err
}

func (p *providerParser) needsYTAlbums() bool {
	return !slices.Contains(p.lists, "albums") && (len(p.albums) < domain.AlbumImportLimit(p.artist.YtSubs) ||
		slices.ContainsFunc(p.albums, func(a domain.Album) bool {
			return a.YTMusicID == nil && (a.ReleaseDate == "" || a.YtPlays == nil || slices.Contains(a.MissingFields, "cover"))
		}))
}

func (p *providerParser) lookupYTIdentity(ctx context.Context) error {
	label, operation, key := "Поиск ID исполнителя", "search_artist", ""
	if p.artist.YTMusicURL != "" {
		label, operation, key = "Ссылка на YouTube Music", "resolve_artist_url", p.artist.YTMusicURL
	}
	var ytID *string
	if _, channelID, ok := strings.Cut(strings.TrimSuffix(key, "/"), "/channel/"); ok && ytArtistID.MatchString(channelID) {
		ytID = &channelID
	} else {
		data, found, err := p.yt(ctx, label, operation, key, p.artist.ID)
		if err != nil || !found {
			return err
		}
		ytID = data.YTMusicID
	}
	if ytID == nil {
		message := "YouTube Music не вернул ID исполнителя"
		p.event(ctx, label, message)
		if p.artist.ExcludedFromQuiz {
			p.issues = append(p.issues, message)
		}
		return nil
	}
	var saved uuid.UUID
	err := p.app.uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		var resolveErr error
		saved, resolveErr = tx.Artists.ResolveYTIdentity(ctx, p.artist.ID, *ytID)
		if resolveErr != nil || saved == p.artist.ID {
			return resolveErr
		}
		return tx.Runs.AddEvent(ctx, p.run.ID, store.ParseEvent{
			Artist: p.artist.Name, Stage: "Мердж исполнителей",
			Message: fmt.Sprintf("YouTube Music %s: %s → %s", *ytID, p.artist.ID, saved),
		})
	})
	if err != nil {
		return err
	}
	if saved != p.artist.ID {
		p.merged = true
	} else {
		p.artist.YTMusicID = ytID
		p.run.Fields++
	}
	return nil
}

func (p *providerParser) youtube(ctx context.Context) error {
	needTracks := p.needsList("tracks", len(p.tracks), ParseTrackLimit(p.artist.YtSubs))
	needRanked := !slices.Contains(p.lists, "tracks_ranked_20")
	if p.artist.YTMusicID != nil && (p.needsYTAlbums() || needTracks || needRanked || p.artist.YtSubs == nil ||
		p.artist.YtPlays == nil || p.artist.FullName == "" || slices.Contains(p.artist.MissingFields, "logo")) {
		if err := p.youtubeArtist(ctx); err != nil {
			return err
		}
	}
	for _, track := range slices.Clone(p.tracks) {
		if track.YTMusicID == nil {
			data, ok, err := p.yt(ctx, "Поиск трека · "+track.Name, "search_song", "", track.ID, p.asSourceTrack(track.Track))
			if err != nil {
				return err
			}
			if !ok || len(data.Tracks) == 0 {
				continue
			}
			if err = p.save(ctx, data, source.Enrichment{}); err != nil {
				return err
			}
			track.YTMusicID = data.Tracks[0].YTMusicID
			track.DurationSeconds = firstKnown(track.DurationSeconds, data.Tracks[0].Duration)
			track.YtPlays = firstKnown(track.YtPlays, data.Tracks[0].YtPlays)
		}
		if track.YTMusicID != nil && (track.DurationSeconds == nil || track.YtPlays == nil) {
			data, ok, err := p.yt(ctx, "Карточка трека · "+track.Name, "song", *track.YTMusicID, track.ID)
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, data, source.Enrichment{}); err != nil {
					return err
				}
			}
		}
	}
	for _, album := range slices.Clone(p.albums) {
		if album.YTMusicID == nil || (album.ReleaseDate != "" && album.YtPlays != nil && !slices.Contains(album.MissingFields, "cover")) {
			continue
		}
		data, ok, err := p.yt(ctx, "Карточка альбома · "+album.Name, "album", *album.YTMusicID, album.ID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		for i := range data.Tracks {
			data.Tracks[i].Album = &data.Albums[0]
		}
		data.Tracks = slices.DeleteFunc(data.Tracks, func(song source.Song) bool {
			return !slices.ContainsFunc(p.tracks, func(track domain.TrackWithStatus) bool {
				return track.YTMusicID != nil && song.YTMusicID != nil && *track.YTMusicID == *song.YTMusicID
			})
		})
		if err = p.save(ctx, data, source.Enrichment{}); err != nil {
			return err
		}
	}
	return nil
}

func (p *providerParser) youtubeArtist(ctx context.Context) error {
	data, ok, err := p.yt(ctx, "Карточка исполнителя", "artist", "", p.artist.ID)
	if err != nil || !ok {
		return err
	}
	albums, artistTracks := data.Albums, data.Tracks
	data.Albums, data.Tracks = nil, nil
	oldLimit := domain.AlbumImportLimit(p.artist.YtSubs)
	if err = p.save(ctx, data, source.Enrichment{}); err != nil {
		return err
	}
	albumLimit := domain.AlbumImportLimit(p.artist.YtSubs)
	if albumLimit != oldLimit {
		p.lists, err = p.app.uow.Artists.ProviderLists(ctx, p.artist.ID, p.run.Provider, albumLimit)
		if err != nil {
			return err
		}
	}
	cursor := ""
	albumsComplete, rankedAlbums := true, false
	if data.AlbumBrowseID != "" && data.AlbumParams != "" {
		page, found, queryErr := p.yt(ctx, "Популярные альбомы", "albums_page",
			data.AlbumBrowseID+"\n"+data.AlbumParams, p.artist.ID)
		if queryErr != nil {
			return queryErr
		}
		if found {
			albums, cursor, rankedAlbums = page.Albums, page.AlbumContinuation, page.AlbumsRanked
		}
		albumsComplete = found
	}

	tracks, rankedTracks, err := p.selectYouTubeTracks(ctx, artistTracks, data.TopSongsPlaylist)
	if err != nil {
		return err
	}

	albums, moreComplete, err := readYTReleasePages(tracks, albums, cursor, func(page int, cursor string) (source.Catalog, bool, error) {
		return p.yt(ctx, fmt.Sprintf("Популярные альбомы · страница %d", page), "albums_next", cursor, p.artist.ID)
	})
	if err != nil {
		return err
	}
	albumsComplete = albumsComplete && moreComplete

	needAlbums := p.needsYTAlbums()
	selected := pickStudioAlbums(albums, nil, albumLimit)
	for _, album := range albums {
		if i, _ := p.albumIndex(album); i >= 0 && !slices.ContainsFunc(selected, func(other source.Album) bool {
			return source.SameAlbum(album, other)
		}) {
			selected = append(selected, album)
		}
	}
	var lists []string
	if needAlbums && albumsComplete {
		lists = append(lists, "albums")
	}
	if rankedTracks {
		lists = append(lists, "tracks", "tracks_ranked_20")
	}
	p.rankedTracks = rankedTracks
	err = p.save(ctx, source.Catalog{Albums: selected, Tracks: tracks}, source.Enrichment{}, lists...)
	p.rankedTracks, p.rankedCandidates = false, nil
	if err != nil {
		return err
	}
	if needAlbums && albumsComplete && rankedAlbums {
		var shortlist []uuid.UUID
		for _, album := range pickStudioAlbums(albums, nil, albumLimit) {
			if i, _ := p.albumIndex(album); i >= 0 {
				shortlist = append(shortlist, p.albums[i].ID)
			}
		}
		if len(shortlist) == albumLimit {
			return p.app.uow.Albums.SaveShortlist(ctx, p.artist.ID, shortlist)
		}
	}
	return nil
}

func (p *providerParser) selectYouTubeTracks(ctx context.Context, artistTracks []source.Song, playlistID string) ([]source.Song, bool, error) {
	skip := func(song source.Song) bool { return analyzeCatalogTitle(song.Title).excluded }
	artistTracks = slices.DeleteFunc(artistTracks, skip)
	tracks := artistTracks
	ranked := !slices.Contains(p.lists, "tracks_ranked_20")

	if ranked && playlistID != "" {
		playlist, found, err := p.yt(ctx, "Популярные треки", "playlist", playlistID, p.artist.ID)
		if err != nil {
			return nil, false, err
		}

		ranked = found
		if found {
			tracks = slices.DeleteFunc(playlist.Tracks, skip)
		}
	}

	if ranked && slices.ContainsFunc(tracks, func(track source.Song) bool { return track.YtPlays == nil }) {
		p.issues = append(p.issues, "Популярные треки: прослушивания недоступны")
		ranked, tracks = false, artistTracks
	}

	if ranked {
		slices.SortStableFunc(tracks, func(a, b source.Song) int { return cmp.Compare(*b.YtPlays, *a.YtPlays) })
		p.rankedCandidates = slices.Clone(tracks)
	}

	tracks = slices.DeleteFunc(uniqueTrackTitles(tracks), func(song source.Song) bool {
		key := trackTitleKey(song.Title)
		return key != "" && slices.ContainsFunc(p.tracks, func(track domain.TrackWithStatus) bool {
			return !analyzeCatalogTitle(track.Name).excluded && trackTitleKey(track.Name) == key &&
				(track.YTMusicID == nil || song.YTMusicID == nil || *track.YTMusicID != *song.YTMusicID)
		})
	})

	return tracks[:min(len(tracks), ParseTrackLimit(p.artist.YtSubs))], ranked, nil
}

func readYTReleasePages(tracks []source.Song, albums []source.Album, cursor string,
	next func(page int, cursor string) (source.Catalog, bool, error),
) ([]source.Album, bool, error) {
	for page := 2; ; page++ {
		if !fillTrackReleases(tracks, albums) || cursor == "" || page > 3 {
			return albums, true, nil
		}

		more, ok, err := next(page, cursor)
		if !ok || err != nil {
			return albums, false, err
		}

		albums, cursor = append(albums, more.Albums...), more.AlbumContinuation
	}
}

func fillTrackReleases(tracks []source.Song, albums []source.Album) bool {
	missing := false
	for i := range tracks {
		song := &tracks[i]
		if song.Album == nil || song.Album.YTMusicID == nil || song.AlbumName != nil {
			continue
		}
		index := slices.IndexFunc(albums, func(album source.Album) bool {
			return album.YTMusicID != nil && *album.YTMusicID == *song.Album.YTMusicID
		})
		if index < 0 {
			missing = true
			continue
		}
		song.AlbumName, song.ReleaseYear = releaseFields(albums[index])
	}
	return missing
}

func releaseFields(album source.Album) (*string, *int) {
	name := strings.TrimSpace(album.Name)
	if name == "" {
		return nil, nil
	}
	yearText, _, _ := strings.Cut(strings.TrimSpace(album.ReleaseDate), "-")
	year, err := strconv.Atoi(yearText)
	if err != nil || len(yearText) != 4 || year <= 0 {
		return &name, nil
	}
	return &name, &year
}

func (p *providerParser) parseGenius(ctx context.Context) error {
	needArtist := p.artist.FullName == "" || slices.Contains(p.artist.MissingFields, "logo")
	needAlbums := !slices.Contains(p.lists, "albums") && (len(p.albums) < domain.AlbumImportLimit(p.artist.YtSubs) ||
		slices.ContainsFunc(p.albums, func(a domain.Album) bool {
			return a.GeniusID == nil && (a.ReleaseDate == "" || slices.Contains(a.MissingFields, "cover"))
		}))
	needTracks := p.needsList("tracks", len(p.tracks), ParseTrackLimit(p.artist.YtSubs))
	if p.artist.GeniusID == nil && (needArtist || needAlbums || needTracks) {
		if err := p.findGeniusArtist(ctx); err != nil {
			return err
		}
	}
	if p.artist.GeniusID != nil {
		id := *p.artist.GeniusID
		if needArtist {
			var data source.Catalog
			ok, err := p.request(ctx, "Карточка исполнителя", p.artist.ID, func(ctx context.Context) error {
				var err error
				data, err = p.genius.Artist(ctx, id)
				return err
			})
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, data, source.Enrichment{}); err != nil {
					return err
				}
			}
		}
		if needAlbums {
			var albums []source.Album
			ok, err := p.request(ctx, "Подборка альбомов", p.artist.ID, func(ctx context.Context) error {
				var err error
				albums, err = p.genius.Albums(ctx, id)
				return err
			})
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, source.Catalog{Albums: albums}, source.Enrichment{}, "albums"); err != nil {
					return err
				}
			}
		}
		if needTracks {
			if err := p.geniusTracks(ctx, id); err != nil {
				return err
			}
		}
	}
	for _, album := range slices.Clone(p.albums) {
		if album.GeniusID == nil || (album.ReleaseDate != "" && !slices.Contains(album.MissingFields, "cover")) {
			continue
		}
		var detail source.Album
		ok, err := p.request(ctx, "Карточка альбома · "+album.Name, album.ID, func(ctx context.Context) error {
			var err error
			detail, err = p.genius.Album(ctx, asSourceAlbum(album))
			return err
		})
		if err != nil {
			return err
		}
		if ok {
			if err = p.save(ctx, source.Catalog{Albums: []source.Album{detail}}, source.Enrichment{}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *providerParser) findGeniusArtist(ctx context.Context) error {
	for _, search := range source.GeniusArtistSearches(p.artist.Name) {
		for page := 1; page <= 5; page++ {
			var more bool
			ok, err := p.request(ctx, fmt.Sprintf("Поиск ID исполнителя, страница %d", page), p.artist.ID, func(ctx context.Context) error {
				var err error
				more, err = p.genius.SearchArtistPage(ctx, search, page)
				return err
			})
			if err != nil || !ok {
				return err
			}
			if !more {
				break
			}
		}
		if id, matched := search.Result(); matched {
			if id != 0 {
				return p.save(ctx, source.Catalog{ArtistID: id}, source.Enrichment{})
			}
			break
		}
	}
	p.event(ctx, "Поиск ID исполнителя", "Нет однозначного совпадения")
	return nil
}

func (p *providerParser) geniusTracks(ctx context.Context, id int64) error {
	for page := 1; page <= 2; page++ {
		var tracks []source.Song
		var more bool
		ok, err := p.request(ctx, "Популярные треки", p.artist.ID, func(ctx context.Context) error {
			var err error
			tracks, more, err = p.genius.Songs(ctx, id, page)
			return err
		})
		if err != nil || !ok {
			return err
		}
		if err = p.save(ctx, source.Catalog{Tracks: tracks}, source.Enrichment{}); err != nil {
			return err
		}
		if !more || len(p.tracks) >= ParseTrackLimit(p.artist.YtSubs) {
			break
		}
	}
	return p.save(ctx, source.Catalog{}, source.Enrichment{}, "tracks")
}

func (p *providerParser) parseMusicBrainz(ctx context.Context) error {
	needArtist := p.artist.Country == "" || !p.artist.MembersKnown || p.artist.FullName == ""
	needAlbums := !slices.Contains(p.lists, "albums") && (len(p.albums) < domain.AlbumImportLimit(p.artist.YtSubs) ||
		slices.ContainsFunc(p.albums, func(a domain.Album) bool {
			return a.MusicBrainzID == "" && (a.ReleaseDate == "" || slices.Contains(a.MissingFields, "cover"))
		}))
	needTracks := p.needsList("tracks", len(p.tracks), ParseTrackLimit(p.artist.YtSubs))
	if p.artist.MusicBrainzID == "" && (needArtist || needAlbums || needTracks ||
		slices.ContainsFunc(p.tracks, func(t domain.TrackWithStatus) bool { return t.DurationSeconds == nil && t.MusicBrainzID == "" })) {
		var id string
		ok, err := p.request(ctx, "Поиск ID исполнителя", p.artist.ID, func(ctx context.Context) error {
			var err error
			id, err = p.mb.FindArtist(ctx, p.artist.Name)
			return err
		})
		if err != nil {
			return err
		}
		if ok && id != "" {
			if err = p.save(ctx, source.Catalog{}, source.Enrichment{ID: id}); err != nil {
				return err
			}
		} else if ok {
			p.event(ctx, "Поиск ID исполнителя", "Нет однозначного совпадения")
		}
	}
	id := p.artist.MusicBrainzID
	if id != "" {
		if needArtist {
			var data source.Enrichment
			ok, err := p.request(ctx, "Страна и состав исполнителя", p.artist.ID, func(ctx context.Context) error {
				var err error
				data, err = p.mb.EnrichByID(ctx, id)
				return err
			})
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, source.Catalog{}, data); err != nil {
					return err
				}
			}
		}
		if needAlbums {
			var albums []source.Album
			ok, err := p.request(ctx, "Группы релизов", p.artist.ID, func(ctx context.Context) error {
				var err error
				albums, err = p.mb.Albums(ctx, id)
				return err
			})
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, source.Catalog{Albums: albums}, source.Enrichment{}, "albums"); err != nil {
					return err
				}
			}
		}
		if needTracks {
			var tracks []source.Song
			ok, err := p.request(ctx, "Записи исполнителя", p.artist.ID, func(ctx context.Context) error {
				var err error
				tracks, err = p.mb.ListRecordings(ctx, id)
				return err
			})
			if err != nil {
				return err
			}
			if ok {
				if err = p.save(ctx, source.Catalog{Tracks: tracks}, source.Enrichment{}, "tracks"); err != nil {
					return err
				}
			}
		}
	}
	for _, track := range slices.Clone(p.tracks) {
		if track.DurationSeconds != nil || (id == "" && track.MusicBrainzID == "") {
			continue
		}
		var data source.Song
		ok, err := p.request(ctx, "Длительность · "+track.Name, track.ID, func(ctx context.Context) error {
			var err error
			data, err = p.mb.Recording(ctx, id, p.asSourceTrack(track.Track))
			return err
		})
		if err != nil {
			return err
		}
		if ok {
			if err = p.save(ctx, source.Catalog{Tracks: []source.Song{data}}, source.Enrichment{}); err != nil {
				return err
			}
		}
	}
	for _, album := range slices.Clone(p.albums) {
		if album.MusicBrainzID == "" || !slices.Contains(album.MissingFields, "cover") {
			continue
		}
		data := asSourceAlbum(album)
		ok, err := p.request(ctx, "Cover Art Archive · "+album.Name, album.ID, func(ctx context.Context) error {
			var err error
			data.CoverURL, err = p.mb.AlbumCover(ctx, album.MusicBrainzID)
			return err
		})
		if err != nil {
			return err
		}
		if ok {
			if err = p.save(ctx, source.Catalog{Albums: []source.Album{data}}, source.Enrichment{}); err != nil {
				return err
			}
		}
	}
	return nil
}
