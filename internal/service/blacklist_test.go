package service

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/testutil"
)

func TestProviderSkipsBlacklistedCatalog(t *testing.T) {
	pool, uow := testutil.Database(t)
	ctx := t.Context()
	app := New(uow, slog.New(slog.NewTextHandler(io.Discard, nil)), "")

	artist, err := uow.Artists.Create(ctx, domain.Artist{ID: uuid.New(), Name: "Исполнитель"})
	if err != nil {
		t.Fatal(err)
	}

	blocked, err := uow.Artists.Create(ctx, domain.Artist{ID: uuid.New(), Name: "Запрещённый исполнитель"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.AddBlacklist(ctx, "artists", blocked.ID); err != nil {
		t.Fatal(err)
	}

	savedArtist, err := uow.Artists.ClaimProvider(ctx, 30, time.Now(), "yt_music", domain.DefaultAnalysisSettings().Default)
	if err != nil || savedArtist.ID != artist.ID {
		t.Fatalf("выбран неподходящий исполнитель: %v, %v", savedArtist.ID, err)
	}

	genius := int64(234)
	track, err := uow.Tracks.Create(ctx, domain.Track{ID: uuid.New(), ArtistID: artist.ID, Name: "Трек", GeniusID: &genius})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.AddBlacklist(ctx, "tracks", track.ID); err != nil {
		t.Fatal(err)
	}

	album, err := uow.Albums.Create(ctx, domain.Album{ID: uuid.New(), ArtistID: artist.ID, Name: "Альбом"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.AddBlacklist(ctx, "albums", album.ID); err != nil {
		t.Fatal(err)
	}

	run, err := app.StartProviderParsing(ctx, "yt_music")
	if err != nil {
		t.Fatal(err)
	}

	p := providerParser{app: app, artist: savedArtist, run: run}
	data := source.Catalog{
		Tracks: []source.Song{
			{Title: "Трек под другим названием", ID: genius},
			{Title: "Трек"},
			{Title: "Трек", ID: genius + 1, Artists: []source.Credit{{Name: blocked.Name}}},
		},
		Albums: []source.Album{{Name: "Альбом"}, {Name: "Новый альбом"}},
	}
	if err := p.save(ctx, data, source.Enrichment{}); err != nil {
		t.Fatal(err)
	}

	var trackCount, albumCount, blockedCredits int

	err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM tracks), (SELECT count(*) FROM albums),
		(SELECT count(*) FROM artist_to_track WHERE artist_id=$1)`, blocked.ID).Scan(&trackCount, &albumCount, &blockedCredits)
	if err != nil || trackCount != 1 || albumCount != 2 || blockedCredits != 0 {
		t.Fatalf("результат импорта: треков %d, альбомов %d, соавторов %d, %v", trackCount, albumCount, blockedCredits, err)
	}
}
