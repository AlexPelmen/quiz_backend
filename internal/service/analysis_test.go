package service

import (
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/testutil"
)

func TestCatalogAnalysisAppliesOrderedRules(t *testing.T) {
	pool, uow := testutil.Database(t)
	ctx := t.Context()
	app := New(uow, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	ru, err := app.SaveTag(ctx, nil, "ru")
	if err != nil {
		t.Fatal(err)
	}
	rock, err := app.SaveTag(ctx, nil, "rock")
	if err != nil {
		t.Fatal(err)
	}
	rules := domain.DefaultAnalysisSettings()
	rules.Tags = []domain.TagTargets{
		{TagID: rock.ID, Rows: []domain.CatalogTarget{{Tracks: 2, Albums: 1}, {Subscribers: 100_000, Tracks: 12, Albums: 6}}},
		{TagID: ru.ID, Rows: []domain.CatalogTarget{{Tracks: 3, Albums: 1}}},
	}
	if _, err := app.SaveAnalysisSettings(ctx, rules); err != nil {
		t.Fatal(err)
	}

	subs := int64(100_000)
	artist := uuid.New()
	for _, row := range []struct {
		id       uuid.UUID
		status   string
		subs     *int64
		excluded bool
	}{
		{artist, "parsed", &subs, false}, {uuid.New(), "created", nil, false},
		{uuid.New(), "manual", &subs, false}, {uuid.New(), "error", &subs, false},
		{uuid.New(), "parsed", &subs, true},
	} {
		_, err := pool.Exec(ctx, `WITH logo AS (
            INSERT INTO downloads(id,source_type,source_uri,file_type)
            VALUES(gen_random_uuid(),'image','https://example.test/analysis/' || $1::uuid::text,'image') RETURNING id
        ) INSERT INTO artists(id,name,full_name,country,members_known,yt_plays,yt_subs,tags,status,provider_parsed,excluded_from_quiz,logo_download_id)
        SELECT $1::uuid,$1::uuid::text,$1::uuid::text,'RU',true,1,$3,ARRAY['ru','rock'],$2,true,$4,id FROM logo`,
			row.id, row.status, row.subs, row.excluded)
		if err != nil {
			t.Fatal(err)
		}
		if row.id != artist {
			continue
		}
		if _, err := uow.Tracks.Create(ctx, domain.Track{ID: uuid.New(), ArtistID: artist, Name: "Song"}); err != nil {
			t.Fatal(err)
		}
		if _, err := uow.Albums.Create(ctx, domain.Album{ID: uuid.New(), ArtistID: artist, Name: "Album"}); err != nil {
			t.Fatal(err)
		}
	}
	run := func() {
		t.Helper()
		if _, err := app.StartAnalysis(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := app.StartProviderParsing(ctx, "yt_music"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("общая блокировка: %v", err)
		}
		if err := app.parseNext(ctx, domain.DefaultSettings()); err != nil {
			t.Fatal(err)
		}
		runs, err := app.AnalysisRuns(ctx, 1)
		if err != nil || len(runs) != 1 || runs[0].Status != "finished" || runs[0].Processed != 4 {
			t.Fatalf("результат анализа: %+v, %v", runs, err)
		}
	}
	run()
	got, err := uow.Artists.Get(ctx, artist)
	if err != nil || got.TargetTracksNum == nil || *got.TargetTracksNum != 12 || *got.TargetAlbumsNum != 6 || got.Status != "partial" {
		t.Fatalf("приоритет таблиц: %+v %v", got, err)
	}

	rules.Tags[0].Rows = []domain.CatalogTarget{{Tracks: 1, Albums: 1}}
	if _, err := app.SaveAnalysisSettings(ctx, rules); err != nil {
		t.Fatal(err)
	}
	run()
	got, err = uow.Artists.Get(ctx, artist)
	if err != nil || got.Status != "parsed" || got.Tracks != 1 || got.Albums != 1 {
		t.Fatalf("снижение целей: %+v %v", got, err)
	}
	var preserved int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM artists WHERE (status='created' AND target_tracks_num IS NULL)
        OR status IN ('manual','error') OR (excluded_from_quiz AND status='parsed')`).Scan(&preserved)
	if err != nil || preserved != 4 {
		t.Fatalf("ручные, новые, исключённые и ошибочные карточки: %d %v", preserved, err)
	}
}

func TestCatalogTargetsDriveProviderRefill(t *testing.T) {
	pool, uow := testutil.Database(t)
	ctx := t.Context()
	app := New(uow, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	rules := domain.DefaultAnalysisSettings()
	rules.Default = []domain.CatalogTarget{{Tracks: 1, Albums: 1}, {Subscribers: 100, Tracks: 6, Albums: 1}}
	artist, err := uow.Artists.Create(ctx, domain.Artist{ID: uuid.New(), Name: "Example"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := app.StartProviderParsing(ctx, "yt_music")
	if err != nil {
		t.Fatal(err)
	}
	claim := func() domain.Artist {
		t.Helper()
		got, err := uow.Artists.ClaimProvider(ctx, 30, run.CreatedAt, run.Provider, rules.Default)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	p := providerParser{app: app, artist: claim(), run: run, analysis: rules}
	subs := int64(100)
	songs := []source.Song{{Title: "One"}, {Title: "Two"}, {Title: "Three"}, {Title: "Four"}, {Title: "Five"}, {Title: "Six"}}
	if err := p.save(ctx, source.Catalog{YtSubs: &subs, Tracks: songs}, source.Enrichment{}, "tracks"); err != nil {
		t.Fatal(err)
	}
	got, err := uow.Artists.Get(ctx, artist.ID)
	if err != nil || got.Tracks != 6 || got.TargetTracksNum == nil || *got.TargetTracksNum != 6 {
		t.Fatalf("первичный импорт: %+v %v", got, err)
	}
	if err := uow.Artists.FinishProvider(ctx, got.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := uow.Tracks.Delete(ctx, p.tracks[0].ID); err != nil {
		t.Fatal(err)
	}
	var checked bool
	err = pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM artist_provider_lists WHERE artist_id=$1 AND kind='tracks')", got.ID).Scan(&checked)
	if err != nil || checked {
		t.Fatalf("проверка списка после удаления: %v %v", checked, err)
	}
	got, err = uow.Artists.Get(ctx, got.ID)
	if err != nil || got.Tracks != 5 || got.Status != "partial" {
		t.Fatalf("счётчик после удаления: %+v %v", got, err)
	}
	if err := uow.Runs.Finish(ctx, domain.ParseRun{ID: run.ID, Status: "finished"}); err != nil {
		t.Fatal(err)
	}
	run, err = app.StartProviderParsing(ctx, "yt_music")
	if err != nil {
		t.Fatal(err)
	}
	p = providerParser{app: app, artist: claim(), run: run, analysis: rules}
	if err := p.loadRows(ctx, uow); err != nil {
		t.Fatal(err)
	}
	if err := p.save(ctx, source.Catalog{Tracks: songs}, source.Enrichment{}, "tracks"); err != nil {
		t.Fatal(err)
	}
	got, err = uow.Artists.Get(ctx, got.ID)
	if err != nil || got.Tracks != 6 {
		t.Fatalf("добор: %+v %v", got, err)
	}
	lists, err := uow.Artists.ProviderLists(ctx, got.ID, "yt_music", 7, 1)
	if err != nil || len(lists) != 0 {
		t.Fatalf("старый результат закрыл большую цель: %v %v", lists, err)
	}
}
