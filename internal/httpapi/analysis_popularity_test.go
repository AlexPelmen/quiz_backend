package httpapi_test

import (
	"io"
	"log/slog"
	"testing"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/testutil"
)

func TestAnalysisPopularityAPI(t *testing.T) {
	pool, uow := testutil.Database(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	if _, err := pool.Exec(t.Context(), `WITH artist AS (
		INSERT INTO artists (id,name,tags,yt_plays)
		VALUES (gen_random_uuid(),'Исполнитель',ARRAY['rock','live'],2000) RETURNING id
	), album AS (
		INSERT INTO albums (id,name,tags,source_yt_plays)
		VALUES (gen_random_uuid(),'Альбом',ARRAY['rock','live'],1500) RETURNING id
	), ownership AS (
		INSERT INTO artist_to_album (album_id,artist_id) SELECT album.id,artist.id FROM album,artist
	), tracks AS (
		INSERT INTO tracks (id,name,tags,yt_plays)
		SELECT gen_random_uuid(),'Трек ' || n,ARRAY['rock','live'],301-n FROM generate_series(1,300) AS n
		UNION ALL SELECT gen_random_uuid(),'Без данных',ARRAY['rock','live'],NULL
		UNION ALL SELECT gen_random_uuid(),'Только рок',ARRAY['rock'],500
		RETURNING id
	)
	INSERT INTO artist_to_track (track_id,artist_id) SELECT tracks.id,artist.id FROM tracks,artist`); err != nil {
		t.Fatal(err)
	}

	const path = "/api/v1/analysis/popularity?kind="

	read := func(query string) domain.PopularitySample {
		t.Helper()

		var sample domain.PopularitySample

		decodeResult(t, call("GET", path+query, "", 200), &sample)

		return sample
	}

	base := read("track&tag=rock&tag=live")
	if base.Total != 300 || base.Unrated != 1 || base.MaxPlays != 300 || base.MaxOffset != 2 || len(base.Points) != 100 {
		t.Fatalf("выборка по двум тегам: %+v", base)
	}

	first := base.Points[0]
	if first.Rank != 3 || first.Name != "Трек 3" || first.YtPlays != 298 ||
		first.ArtistName != "Исполнитель" || base.Points[99].Rank != 300 {
		t.Fatalf("границы и подписи выборки: %+v, %+v", first, base.Points[99])
	}

	shifted := read("track&tag=rock&tag=live&offset=1")
	if shifted.Offset != 1 || len(shifted.Points) != 100 ||
		shifted.Points[0].Rank != 1 || shifted.Points[1].Rank != 4 || shifted.Points[99].Rank != 298 {
		t.Fatalf("выборка со смещением: %+v", shifted)
	}

	all := read("track&offset=999")
	if all.Total != 301 || all.Unrated != 1 || all.Offset != 3 || all.MaxPlays != 500 || len(all.Points) != 100 {
		t.Fatalf("выборка без тегов: %+v", all)
	}

	artist := read("artist&tag=rock&tag=live&offset=1")
	if artist.Total != 1 || artist.Offset != 0 || len(artist.Points) != 1 || artist.Points[0].YtPlays != 2000 {
		t.Fatalf("аудитория исполнителя: %+v", artist)
	}

	album := read("album&tag=live")
	if album.Total != 1 || len(album.Points) != 1 || album.Points[0].YtPlays != 1500 ||
		album.Points[0].ArtistName != "Исполнитель" {
		t.Fatalf("популярность альбома: %+v", album)
	}

	empty := read("track&tag=missing")
	if empty.Total != 0 || empty.Points == nil || len(empty.Points) > 0 {
		t.Fatalf("пустая выборка: %+v", empty)
	}

	call("GET", path+"unknown", "", 400)
	call("GET", path+"track&offset=-1", "", 400)
}
