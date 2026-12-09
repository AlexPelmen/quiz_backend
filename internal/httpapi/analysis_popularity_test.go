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

	base := read("track&tag=rock&tag=live&offset=0")
	if base.Total != 300 || base.Unrated != 1 || !metricIs(base.MaxPlays, 300) ||
		base.MaxOffset != 2 || len(base.Points) != 100 {
		t.Fatalf("выборка по двум тегам: %+v", base)
	}

	first := base.Points[0]
	if first.Rank != 3 || first.Name != "Трек 3" || !metricIs(first.YtPlays, 298) ||
		first.ArtistName != "Исполнитель" || base.Points[99].Rank != 300 {
		t.Fatalf("границы и подписи выборки: %+v, %+v", first, base.Points[99])
	}

	shifted := read("track&tag=rock&tag=live")
	if shifted.Offset != 1 || len(shifted.Points) != 100 ||
		shifted.Points[0].Rank != 1 || shifted.Points[1].Rank != 4 || shifted.Points[99].Rank != 298 {
		t.Fatalf("выборка со смещением: %+v", shifted)
	}

	all := read("track&offset=999")
	if all.Total != 301 || all.Unrated != 1 || all.Offset != 3 || !metricIs(all.MaxPlays, 500) || len(all.Points) != 100 {
		t.Fatalf("выборка без тегов: %+v", all)
	}

	artist := read("artist&tag=rock&tag=live&offset=1")
	if artist.Total != 1 || artist.Offset != 0 || len(artist.Points) != 1 || !metricIs(artist.Points[0].YtPlays, 2000) {
		t.Fatalf("аудитория исполнителя: %+v", artist)
	}

	album := read("album&tag=live")
	if album.Total != 1 || len(album.Points) != 1 || !metricIs(album.Points[0].YtPlays, 1500) ||
		album.Points[0].ArtistName != "Исполнитель" {
		t.Fatalf("популярность альбома: %+v", album)
	}

	empty := read("track&tag=missing")
	if empty.Total != 0 || empty.Points == nil || len(empty.Points) > 0 {
		t.Fatalf("пустая выборка: %+v", empty)
	}

	call("GET", path+"unknown", "", 400)
	call("GET", path+"track&offset=-1", "", 400)
	call("GET", path+"track&metric=yt_subs", "", 400)
}

func TestArtistSubscriberRanking(t *testing.T) {
	pool, uow := testutil.Database(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	if _, err := pool.Exec(t.Context(), `INSERT INTO artists (id,name,tags,yt_plays,yt_subs)
		SELECT gen_random_uuid(),'Исполнитель ' || n,ARRAY['rock'],102-n,n-1 FROM generate_series(1,101) AS n
		UNION ALL SELECT gen_random_uuid(),'Без подписчиков',ARRAY['rock'],500,NULL
		UNION ALL SELECT gen_random_uuid(),'Другой тег',ARRAY['pop'],1000,1000`); err != nil {
		t.Fatal(err)
	}

	const path = "/api/v1/analysis/popularity?kind=artist&tag=rock"

	var subs, plays domain.PopularitySample

	decodeResult(t, call("GET", path+"&metric=yt_subs", "", 200), &subs)
	decodeResult(t, call("GET", path, "", 200), &plays)

	if subs.Total != 101 || subs.Unrated != 1 || subs.Offset != 1 || subs.MaxPlays != nil ||
		!metricIs(subs.MaxSubs, 100) || len(subs.Points) != 100 {
		t.Fatalf("выборка по подписчикам: %+v", subs)
	}

	first := subs.Points[0]
	if first.Rank != 1 || first.Name != "Исполнитель 101" || !metricIs(first.YtSubs, 100) || first.YtPlays != nil {
		t.Fatalf("лидер по подписчикам: %+v", first)
	}

	if len(plays.Points) != 100 || plays.Points[0].Name != "Без подписчиков" || !metricIs(plays.MaxPlays, 500) {
		t.Fatalf("лидер по аудитории: %+v", plays)
	}
}

func metricIs(value *int64, want int64) bool {
	return value != nil && *value == want
}
