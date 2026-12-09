package domain

import "github.com/google/uuid"

// BlacklistEntry хранит данные, по которым парсер узнаёт запрещённую запись.
type BlacklistEntry struct {
	Resource      string    `json:"resource"`
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	ArtistName    string    `json:"artist_name,omitempty"`
	YTMusicID     *string   `json:"yt_music_id,omitempty"`
	GeniusID      *int64    `json:"genius_id,omitempty"`
	MusicBrainzID string    `json:"musicbrainz_id,omitempty"`
}

// BlacklistResource сообщает, можно ли внести тип объекта в чёрный список.
func BlacklistResource(resource string) bool {
	return resource == "artists" || resource == "albums" || resource == "tracks"
}
