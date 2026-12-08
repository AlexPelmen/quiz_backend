package source

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"devkeeper.com/quiz/internal/domain"
)

// MusicBrainz дополняет каталог структурированными данными исполнителей.
type MusicBrainz struct {
	api    jsonClient
	covers jsonClient
}

// NewMusicBrainz создаёт клиент с соблюдением лимита не более одного запроса в секунду.
func NewMusicBrainz(s domain.Settings) *MusicBrainz {
	return &MusicBrainz{api: jsonClient{
		client: &http.Client{Timeout: time.Duration(s.HTTPTimeoutSeconds) * time.Second},
		base:   s.MusicBrainzURL, userAgent: s.UserAgent, interval: 1100 * time.Millisecond,
		retryStatus: http.StatusServiceUnavailable, retries: min(3, s.Source429Retries),
		retryDelay:    time.Duration(s.Source429DelaySeconds) * time.Second,
		maxRetryDelay: time.Duration(s.Source429MaxDelaySeconds) * time.Second,
	}, covers: jsonClient{
		client: &http.Client{Timeout: time.Duration(s.HTTPTimeoutSeconds) * time.Second},
		base:   s.CoverArtArchiveURL, userAgent: s.UserAgent,
	}}
}

type mbArtist struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Country   string `json:"country"`
	Relations []struct {
		Type      string `json:"type"`
		Direction string `json:"direction"`
		Artist    *struct {
			Name string `json:"name"`
		} `json:"artist"`
	} `json:"relations"`
}

// Enrich ищет исполнителя и загружает его сведения.
func (m *MusicBrainz) Enrich(ctx context.Context, name string) (Enrichment, error) {
	id, err := m.FindArtist(ctx, name)
	if err != nil {
		return Enrichment{}, err
	}
	if id == "" {
		return Enrichment{}, fmt.Errorf("MusicBrainz: имя %q не найдено однозначно", name)
	}
	return m.EnrichByID(ctx, id)
}

func musicBrainzName(name string) string {
	return strings.Join(strings.Fields(cases.Fold().String(norm.NFKC.String(name))), " ")
}

func musicBrainzPlain(name string) string {
	var out strings.Builder
	latin := false
	for _, r := range norm.NFD.String(musicBrainzName(name)) {
		if unicode.IsMark(r) {
			if latin {
				continue
			}
		} else {
			latin = unicode.In(r, unicode.Latin)
		}
		out.WriteRune(r)
	}
	return norm.NFC.String(out.String())
}

func musicBrainzKey(name string, transliterate bool) string {
	name = strings.ReplaceAll(musicBrainzPlain(name), "&", "and")
	if transliterate {
		name = domain.TransliterateRussian(name)
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, name)
}

func musicBrainzMatchRank(name, query string) int {
	switch {
	case musicBrainzName(name) == musicBrainzName(query):
		return 0
	case musicBrainzPlain(name) == musicBrainzPlain(query):
		return 1
	case musicBrainzKey(name, false) != "" && musicBrainzKey(name, false) == musicBrainzKey(query, false):
		return 2
	case musicBrainzKey(name, true) != "" && musicBrainzKey(name, true) == musicBrainzKey(query, true):
		return 3
	default:
		return 4
	}
}

// FindArtist выбирает совпадение по имени и порядку результатов MusicBrainz.
func (m *MusicBrainz) FindArtist(ctx context.Context, name string) (string, error) {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	queries := []string{name, musicBrainzKey(name, false), musicBrainzKey(name, true)}
	var searched []string
	for _, query := range queries {
		if query == "" || slices.Contains(searched, query) {
			continue
		}
		searched = append(searched, query)
		var result struct {
			Artists []mbArtist `json:"artists"`
		}
		path := "/artist?fmt=json&limit=100&query=" + url.QueryEscape(`artist:"`+replacer.Replace(query)+`"`)
		if err := m.api.get(ctx, path, &result); err != nil {
			return "", err
		}
		best, rank := "", 4
		for _, artist := range result.Artists {
			if artist.ID == "" {
				continue
			}
			if candidateRank := musicBrainzMatchRank(artist.Name, name); candidateRank < rank {
				best, rank = artist.ID, candidateRank
			}
		}
		if best != "" {
			return best, nil
		}
	}
	return "", nil
}

// EnrichByID использует ранее сопоставленного исполнителя.
func (m *MusicBrainz) EnrichByID(ctx context.Context, id string) (Enrichment, error) {
	var a mbArtist
	if err := m.api.get(ctx, "/artist/"+url.PathEscape(id)+"?fmt=json&inc=artist-rels", &a); err != nil {
		return Enrichment{}, err
	}

	r := Enrichment{ID: a.ID, FullName: a.Name, Country: a.Country, Members: []string{}}

	for _, relation := range a.Relations {
		if relation.Type == "member of band" && relation.Direction == "backward" && relation.Artist != nil {
			r.Members = append(r.Members, relation.Artist.Name)
		}
	}

	r.MembersKnown = a.Type == "Person" || len(r.Members) > 0

	return r, nil
}

// Albums получает первую страницу релизов без треклистов.
func (m *MusicBrainz) Albums(ctx context.Context, id string) ([]Album, error) {
	albums, _, err := m.AlbumPage(ctx, id, 0)
	return albums, err
}

// AlbumPage получает страницу релизов и смещение следующей страницы.
func (m *MusicBrainz) AlbumPage(ctx context.Context, id string, offset int) ([]Album, int, error) {
	var response struct {
		Count  int `json:"release-group-count"`
		Groups []struct {
			ID        string   `json:"id"`
			Title     string   `json:"title"`
			Date      string   `json:"first-release-date"`
			Type      string   `json:"primary-type"`
			Secondary []string `json:"secondary-types"`
		} `json:"release-groups"`
	}

	params := url.Values{
		"artist": {id}, "type": {"album"}, "limit": {"100"}, "fmt": {"json"},
		"release-group-status": {"website-default"},
	}
	if offset > 0 {
		params.Set("offset", strconv.Itoa(offset))
	}
	if err := m.api.get(ctx, "/release-group?"+params.Encode(), &response); err != nil {
		return nil, 0, err
	}

	albums := make([]Album, 0, len(response.Groups))

	for _, group := range response.Groups {
		if group.ID == "" || group.Title == "" {
			continue
		}

		kind := group.Type
		if len(group.Secondary) > 0 {
			kind = group.Secondary[0]
		}

		albums = append(albums, Album{Name: group.Title, Type: kind, MusicBrainzID: group.ID, ReleaseDate: group.Date})
	}

	return albums, nextMusicBrainzPage(offset, len(response.Groups), response.Count), nil
}

// AlbumCovers ищет обложки только для выбранных альбомов без ссылки.
func (m *MusicBrainz) AlbumCovers(ctx context.Context, albums []Album) error {
	var issues error

	for i := range albums {
		album := &albums[i]
		if album.HasCover || album.CoverURL != "" || album.MusicBrainzID == "" {
			continue
		}

		cover, err := m.cover(ctx, album.MusicBrainzID)
		if err != nil {
			issues = errors.Join(issues, fmt.Errorf("обложка %q: %w", album.Name, err))

			if ctx.Err() != nil {
				break
			}

			continue
		}

		album.CoverURL = cover
	}

	return issues
}

type mbRecording struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Length int    `json:"length"`
	Video  bool   `json:"video"`
}

type mbRecordings struct {
	Count      int           `json:"recording-count"`
	Recordings []mbRecording `json:"recordings"`
}

// Tracks заполняет длительность отдельных треков и добирает записи при нехватке.
func (m *MusicBrainz) Tracks(ctx context.Context, artistID string, tracks []Song, limit int) ([]Song, error) {
	var issues error

	for i := range tracks {
		if tracks[i].Duration != nil {
			continue
		}

		if err := m.fillDuration(ctx, artistID, &tracks[i]); err != nil {
			issues = errors.Join(issues, err)
		}

		if ctx.Err() != nil {
			return tracks, issues
		}
	}

	if len(tracks) >= limit {
		return tracks, issues
	}

	found, err := m.ListRecordings(ctx, artistID)
	if err != nil {
		return tracks, errors.Join(issues, err)
	}
	for _, song := range found {
		if slices.ContainsFunc(tracks, func(old Song) bool { return sameSongTitle(old, song) }) {
			continue
		}
		tracks = append(tracks, song)
		if len(tracks) >= limit {
			break
		}
	}
	return tracks, issues
}

// ListRecordings запрашивает первую страницу записей исполнителя.
func (m *MusicBrainz) ListRecordings(ctx context.Context, artistID string) ([]Song, error) {
	songs, _, err := m.RecordingPage(ctx, artistID, 0)
	return songs, err
}

// RecordingPage запрашивает страницу записей и возвращает смещение следующей.
func (m *MusicBrainz) RecordingPage(ctx context.Context, artistID string, offset int) ([]Song, int, error) {
	var data mbRecordings
	params := url.Values{"artist": {artistID}, "limit": {"25"}, "fmt": {"json"}}
	if offset > 0 {
		params.Set("offset", strconv.Itoa(offset))
	}
	if err := m.api.get(ctx, "/recording?"+params.Encode(), &data); err != nil {
		return nil, 0, err
	}

	var songs []Song
	for _, row := range data.Recordings {
		if row.ID == "" || row.Title == "" || row.Video {
			continue
		}

		songs = append(songs, Song{Title: row.Title, MusicBrainzID: row.ID, Duration: recordingDuration(row.Length)})
	}
	return songs, nextMusicBrainzPage(offset, len(data.Recordings), data.Count), nil
}

func nextMusicBrainzPage(offset, returned, total int) int {
	if returned == 0 || offset+returned >= total {
		return 0
	}
	return offset + returned
}

// Recording дополняет запись результатом одного запроса.
func (m *MusicBrainz) Recording(ctx context.Context, artistID string, song Song) (Song, error) {
	err := m.fillDuration(ctx, artistID, &song)
	return song, err
}

// AlbumCover ищет обложку по ID группы релизов.
func (m *MusicBrainz) AlbumCover(ctx context.Context, id string) (string, error) {
	return m.cover(ctx, id)
}

// UseParserRetries передаёт управление повторами парсеру.
func (m *MusicBrainz) UseParserRetries() { m.api.retries = 0 }

func (m *MusicBrainz) fillDuration(ctx context.Context, id string, song *Song) error {
	if song.MusicBrainzID != "" {
		var row mbRecording
		if err := m.api.get(ctx, "/recording/"+url.PathEscape(song.MusicBrainzID)+"?fmt=json", &row); err != nil {
			return err
		}

		song.Duration = recordingDuration(row.Length)

		return nil
	}

	var data mbRecordings

	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(song.Title)
	query := `arid:` + id + ` AND recording:"` + quoted + `"`

	params := url.Values{"query": {query}, "limit": {"25"}, "fmt": {"json"}}
	if err := m.api.get(ctx, "/recording?"+params.Encode(), &data); err != nil {
		return err
	}

	matches := slices.DeleteFunc(data.Recordings, func(row mbRecording) bool {
		return row.Video || row.ID == "" || !strings.EqualFold(strings.TrimSpace(row.Title), strings.TrimSpace(song.Title))
	})
	if len(matches) == 1 {
		song.MusicBrainzID = matches[0].ID
		song.Duration = recordingDuration(matches[0].Length)
	}

	return nil
}

func recordingDuration(ms int) *int {
	if ms < 500 {
		return nil
	}

	seconds := (ms + 500) / 1000

	return &seconds
}

func (m *MusicBrainz) cover(ctx context.Context, id string) (string, error) {
	var data struct {
		Images []struct {
			Image    string `json:"image"`
			Front    bool   `json:"front"`
			Approved bool   `json:"approved"`
		} `json:"images"`
	}

	err := m.covers.get(ctx, "/release-group/"+url.PathEscape(id), &data)

	var httpErr *HTTPError

	if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		return "", nil
	}

	if err != nil {
		return "", err
	}

	for _, image := range data.Images {
		if image.Front && image.Approved && domain.ValidateURL(image.Image) == nil {
			return image.Image, nil
		}
	}

	return "", nil
}
