package service

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/store"
	"devkeeper.com/quiz/internal/testutil"
)

func mockMusicClient(t *testing.T) domain.Settings {
	t.Helper()
	var python string
	for _, name := range []string{"python3", "python"} {
		path, err := exec.LookPath(name)
		if err == nil && exec.Command(path, "--version").Run() == nil {
			python = path
			break
		}
	}
	if python == "" {
		t.Skip("для проверки вызова YouTube Music требуется Python")
	}
	dir := t.TempDir()
	mod := filepath.Join(dir, "ytmusicapi")
	if err := os.Mkdir(mod, 0700); err != nil {
		t.Fatal(err)
	}
	for file, contents := range map[string]string{
		"requests.py":              "class Session: pass\n",
		"ytmusicapi/exceptions.py": "class YTMusicUserError(Exception): pass\n",
		"ytmusicapi/__init__.py": `
class YTMusic:
    def __init__(self, **kwargs):
        pass
    def search(self, name, filter, **kwargs):
        if filter == "artists":
            return [{"browseId": "UCaaaaaaaaaaaaaaaaaaaaaa" if name == "Duplicate" else "UCcccccccccccccccccccccc"}]
        return []
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PYTHONPATH", dir)
	settings := domain.DefaultSettings()
	settings.YTMusicPython = python
	settings.Source429Retries = 0
	return settings
}

func TestYouTubeArtistMergeAndQuizExclusion(t *testing.T) {
	pool, uow := testutil.Database(t)
	settings := mockMusicClient(t)
	ctx := t.Context()
	app := New(uow, slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	externalID := "UCaaaaaaaaaaaaaaaaaaaaaa"
	old, duplicate, guest := uuid.New(), uuid.New(), uuid.New()
	for _, artist := range []domain.Artist{
		{ID: old, Name: "Original", YTMusicID: &externalID, ExcludedFromQuiz: true},
		{ID: duplicate, Name: "Duplicate", ExcludedFromQuiz: true},
		{ID: guest, Name: "Guest", ExcludedFromQuiz: true},
	} {
		if _, err := uow.Artists.Create(ctx, artist); err != nil {
			t.Fatal(err)
		}
	}
	track, album, question := uuid.New(), uuid.New(), uuid.New()
	if err := uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		if _, err := tx.Albums.Create(ctx, domain.Album{ID: album, ArtistID: duplicate, Name: "Release"}); err != nil {
			return err
		}
		if _, err := tx.Tracks.Create(ctx, domain.Track{ID: track, ArtistID: duplicate, AlbumID: &album, Name: "Song"}); err != nil {
			return err
		}
		if err := tx.Albums.AddCoartist(ctx, album, old); err != nil {
			return err
		}
		return tx.Tracks.AddCoartist(ctx, track, old)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH pack AS (INSERT INTO quiz_packs(id,name) VALUES(gen_random_uuid(),'Test') RETURNING id),
		round AS (INSERT INTO quiz_rounds(id,pack_id,number,type) SELECT gen_random_uuid(),id,1,'artist_by_track' FROM pack RETURNING id),
		audio AS (INSERT INTO downloads(id,source_type,file_type,meta) VALUES(gen_random_uuid(),'unknown','mp3','{}') RETURNING id),
		question AS (INSERT INTO quiz_questions(id,round_id,number,artist_id,track_id,primary_text,answer,
		    sound_download_id,track_start_sec,track_finish_sec,status)
		    SELECT $1,round.id,1,$2,$3,'Question','Duplicate',audio.id,0,20,'new' FROM round CROSS JOIN audio RETURNING id)
		INSERT INTO quiz_question_album_refs(question_id,album_id) SELECT id,$4 FROM question`, question, duplicate, track, album); err != nil {
		t.Fatal(err)
	}
	run, err := app.StartProviderParsing(ctx, "yt_music")
	if err != nil {
		t.Fatal(err)
	}
	if err = app.parseNext(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err = uow.Artists.Get(ctx, duplicate); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("дубль остался: %v", err)
	}
	if found, err := uow.Artists.Get(ctx, old); err != nil || found.ExcludedFromQuiz || found.Name != "Original" ||
		found.Tracks != 1 || found.Albums != 1 {
		t.Fatalf("старая карточка: %+v, %v", found, err)
	}
	var references, activeQuestion bool
	if err = pool.QueryRow(ctx, `SELECT
		(SELECT count(*)=1 AND bool_and(artist_id=$1 AND is_primary) FROM artist_to_track WHERE track_id=$2)
		AND (SELECT count(*)=1 AND bool_and(artist_id=$1 AND is_primary) FROM artist_to_album WHERE album_id=$3),
		EXISTS(SELECT 1 FROM quiz_questions q JOIN quiz_question_album_refs ref ON ref.question_id=q.id
		    WHERE q.id=$4 AND q.artist_id=$1 AND NOT q.deleted AND q.track_id=$2 AND ref.album_id=$3)`,
		old, track, album, question).Scan(&references, &activeQuestion); err != nil || !references || !activeQuestion {
		t.Fatalf("связи=%t, вопрос=%t, ошибка=%v", references, activeQuestion, err)
	}
	events, err := app.ParseEvents(ctx, run.ID, domain.Page{Limit: 100})
	if err != nil || !slices.ContainsFunc(events, func(event store.ParseEvent) bool {
		return event.Stage == "Мердж исполнителей" && strings.Contains(event.Message, old.String()) &&
			strings.Contains(event.Message, duplicate.String())
	}) {
		t.Fatalf("нет события мерджа: %v, %v", events, err)
	}
	found, err := uow.Artists.Get(ctx, guest)
	if err != nil || !found.ExcludedFromQuiz || found.Status != "created" || found.YTMusicID == nil || found.FullName != "" {
		t.Fatalf("поиск только ID: %+v, %v", found, err)
	}
	link := "https://music.youtube.com/channel/" + *found.YTMusicID
	included, err := app.SaveArtist(ctx, nil, ArtistForm{IncludeExisting: true, YTMusicURL: &link})
	if err != nil || included.ID != guest || included.ExcludedFromQuiz {
		t.Fatalf("пакетное включение по ID: %+v, %v", included, err)
	}
	exclude := true
	if _, err = app.SaveArtist(ctx, &guest, ArtistForm{ExcludedFromQuiz: &exclude}); err != nil {
		t.Fatal(err)
	}
	page := domain.Page{Limit: 10, ExcludedFromQuiz: &exclude}
	rows, err := uow.Artists.List(ctx, page)
	if err != nil || len(rows) != 1 || rows[0].ID != guest {
		t.Fatalf("фильтр: %+v, %v", rows, err)
	}
	if count, err := uow.ListCount(ctx, "artists", page); err != nil || count != 1 {
		t.Fatalf("счётчик: %d, %v", count, err)
	}
}
