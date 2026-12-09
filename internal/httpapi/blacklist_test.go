package httpapi_test

import (
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/testutil"
)

func TestCatalogBlacklistAPI(t *testing.T) {
	_, uow := testutil.Database(t)
	ctx := t.Context()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	var artist domain.Artist

	decodeResult(t, call("POST", "/api/v1/artists", `{"name":"Исполнитель"}`, 201), &artist)

	video, genius := "test-video", int64(123)
	track, err := uow.Tracks.Create(ctx, domain.Track{ID: uuid.New(), ArtistID: artist.ID, Name: "Запись",
		YTMusicID: &video, GeniusID: &genius, MusicBrainzID: "test-recording"})
	if err != nil {
		t.Fatal(err)
	}

	var entry domain.BlacklistEntry

	path := "/api/v1/blacklist/tracks/" + track.ID.String()
	decodeResult(t, call("POST", path, "", 201), &entry)

	if entry.ID != track.ID || entry.Name != track.Name || entry.ArtistName != artist.Name ||
		entry.YTMusicID == nil || *entry.YTMusicID != video || entry.GeniusID == nil || *entry.GeniusID != genius ||
		entry.MusicBrainzID != track.MusicBrainzID {
		t.Fatalf("потеряны данные запрета: %+v", entry)
	}

	call("GET", "/api/v1/tracks/"+track.ID.String(), "", 404)
	call("POST", path, "", 201)

	var blacklist []domain.BlacklistEntry

	decodeResult(t, call("GET", "/api/v1/blacklist/tracks", "", 200), &blacklist)
	if len(blacklist) != 1 || blacklist[0].ID != track.ID {
		t.Fatalf("неверный чёрный список: %+v", blacklist)
	}

	call("DELETE", path, "", 204)
	call("DELETE", path, "", 404)
}

func TestCatalogFiltersByAllTags(t *testing.T) {
	_, uow := testutil.Database(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	var artist domain.Artist

	decodeResult(t, call("POST", "/api/v1/artists", `{"name":"Artist"}`, 201), &artist)

	for _, path := range []string{"/api/v1/tracks", "/api/v1/albums"} {
		for i, tags := range []string{`["rock","live"]`, `["rock"]`, `["pop"]`} {
			body := fmt.Sprintf(`{"name":"Запись %d","artist_id":%q,"tags":%s}`, i, artist.ID, tags)
			call("POST", path, body, 201)
		}

		const filter = "?tag=rock&tag=live"

		var rows []struct{ Name string }
		var count struct{ Count int }

		decodeResult(t, call("GET", path+filter, "", 200), &rows)
		decodeResult(t, call("GET", path+"/count"+filter, "", 200), &count)

		if len(rows) != 1 || rows[0].Name != "Запись 0" || count.Count != len(rows) {
			t.Fatalf("%s: строки %+v, количество %d", path, rows, count.Count)
		}
	}
}
