package httpapi_test

import (
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/store"
	"devkeeper.com/quiz/internal/testutil"
)

func TestQuizTemplateGeneration(t *testing.T) {
	pool, uow := testutil.Database(t)
	for i := range 3 {
		seedHTTPTrack(t, pool, i)
	}
	for _, sql := range []string{
		"UPDATE artists SET tags=ARRAY['ru']",
		`UPDATE tracks t SET tags=CASE WHEN a.name='Исполнитель 0' THEN ARRAY['rock','ru'] ELSE ARRAY['rock'] END,
			release_year=CASE WHEN a.name='Исполнитель 1' THEN 2000 ELSE 1990 END
			FROM artist_to_track x JOIN artists a ON a.id=x.artist_id WHERE x.track_id=t.id`,
		`UPDATE downloads SET meta='{"duration_seconds":90}' WHERE file_type='mp3'`,
	} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	const settings = `{
		"name":"Пакет по року",
		"defaults":{"answer":"song.name","timing":{"guess":45,"last":3}},
		"maps":[
			{"tags":{"in":["rock","ru"]}},
			{"tags":{"in":["rock"],"ex":["ru"]},"year":{"s":2000,"t":2000},"timing":{"last":0}}
		],
		"rounds":[
			{"name":"Чередование","desc":"Назовите трек","question_num":2},
			{"name":"Свободный","question_num":1,"maps":[],"tip":"first_letter","timing":{"guess":12}}
		]
	}`
	var created, updated store.QuizTemplate
	var templates []store.QuizTemplate
	decodeResult(t, call("GET", "/api/v1/quiz-templates", "", 200), &templates)
	if len(templates) != 0 {
		t.Fatal("список новых шаблонов должен быть пуст")
	}
	decodeResult(t, call("POST", "/api/v1/quiz-templates", fmt.Sprintf(`{"name":"Рок","settings":%s}`, settings), 201), &created)
	decodeResult(t, call("PATCH", "/api/v1/quiz-templates/"+created.ID.String(), fmt.Sprintf(`{"name":"Рок 2","settings":%s}`, settings), 200), &updated)
	decodeResult(t, call("GET", "/api/v1/quiz-templates", "", 200), &templates)
	if len(templates) != 1 || templates[0].ID != created.ID || templates[0].Name != updated.Name {
		t.Fatalf("обновлённый шаблон не появился в списке: %v", templates)
	}

	var pack domain.QuizPack
	decodeResult(t, call("POST", "/api/v1/quiz-packs", string(templates[0].Settings), 201), &pack)
	if pack.QuestionsTotal != 3 || len(pack.Rounds) != 2 || pack.Rounds[0].Description != "Назовите трек" {
		t.Fatalf("настройки раундов не применились: %+v", pack)
	}
	all := append(pack.Rounds[0].Questions, pack.Rounds[1].Questions...)
	for i, q := range all {
		if q.Number != i+1 || q.AnswerType != "track" ||
			q.TrackStartSec == nil || q.TrackFinishSec == nil ||
			*q.TrackFinishSec-*q.TrackStartSec != float64(q.GuessSeconds) {
			t.Fatalf("неверный вопрос: %+v", q)
		}
		if q.AnswerInfo["artist"] != fmt.Sprintf("Исполнитель %d", i) {
			t.Fatalf("не применились теги или год выхода: %+v", q.AnswerInfo)
		}
	}
	if all[0].GuessSeconds != 45 || all[1].LastSeconds != 0 || all[2].GuessSeconds != 12 ||
		all[2].LastSeconds != 3 || all[2].HintText == "" {
		t.Fatalf("не применились наследование времени или подсказка: %+v", all)
	}
	call("POST", "/api/v1/quiz-packs", `{"name":"Тег удалён","rounds":[{"defaults":{"tags":{"ex":["no-such-tag"]}}}]}`, 400)
	call("POST", "/api/v1/quiz-packs", `{"name":"Мало кандидатов","rounds":[{"question_num":2,"defaults":{"tags":{"in":["ru"]}}}]}`, 422)
	call("POST", "/api/v1/quiz-templates", `{"name":"Неверная квота","settings":{"rounds":[{"question_num":2,"shuffling":"shuffle","maps":[{"count":1}]}]}}`, 400)

	templateURL := "/api/v1/quiz-templates/" + created.ID.String()
	call("DELETE", templateURL, "", 204)
	call("DELETE", templateURL, "", 404)
	call("GET", "/api/v1/quiz-packs/"+pack.ID.String(), "", 200)

	decodeResult(t, call("GET", "/api/v1/quiz-templates", "", 200), &templates)
	if len(templates) != 0 {
		t.Fatal("удалённый шаблон остался в списке")
	}
}

func TestSharedQuizSelection(t *testing.T) {
	pool, uow := testutil.Database(t)
	for i := range 34 {
		seedHTTPTrack(t, pool, i)
	}

	if _, err := pool.Exec(t.Context(), `UPDATE artists SET tags=CASE
        WHEN split_part(name,' ',2)::int < 17 THEN ARRAY['rock','ru'] ELSE ARRAY['rock'] END`); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	const settings = `{
		"name":"Пополам","choose_tags_on_launch":true,
		"selections":[{"id":"rock","name":"Рок","tag_scope":"artist","shuffling":"one-by-one",
			"maps":[{"tags":{"in":["rock","ru"]}},{"tags":{"in":["rock"],"ex":["ru"]}}]}],
		"rounds":[
			{"question_num":30,"selection_id":"rock","defaults":{"difficulty":"easy"}},
			{"question_num":4,"selection_id":"rock","shuffling":"blocks","defaults":{"difficulty":"hard","timing":{"guess":12}}}
		]
	}`

	var template store.QuizTemplate

	form := fmt.Sprintf(`{"name":"Рок","settings":%s}`, settings)
	decodeResult(t, call("POST", "/api/v1/quiz-templates", form, 201), &template)

	var saved service.PackForm

	decodeResult(t, template.Settings, &saved)

	if !saved.ChooseTags {
		t.Fatal("шаблон не сохранил выбор тегов при запуске")
	}

	var pack domain.QuizPack

	decodeResult(t, call("POST", "/api/v1/quiz-packs", string(template.Settings), 201), &pack)

	if len(pack.Rounds) != 2 || len(pack.Rounds[0].Questions) != 30 || len(pack.Rounds[1].Questions) != 4 {
		t.Fatalf("неверный состав пакета: %+v", pack)
	}

	used := make(map[uuid.UUID]bool)

	for roundIndex, round := range pack.Rounds {
		for i, question := range round.Questions {
			artist, err := strconv.Atoi(strings.TrimPrefix(question.Answer, "Исполнитель "))
			russian := (roundIndex == 0 && i%2 == 0) || (roundIndex == 1 && i < 2)

			if err != nil || (artist < 17) != russian || used[question.ArtistID] {
				t.Fatalf("раунд %d, позиция %d: не соблюдены порядок или уникальность: %v", roundIndex+1, i+1, question.Answer)
			}

			used[question.ArtistID] = true
		}
	}

	bad := strings.Replace(settings, `"tag_scope":"artist"`, `"tag_scope":"material"`, 1)

	response := call("POST", "/api/v1/quiz-packs", bad, 422)
	if !strings.Contains(string(response), "доступно 0") {
		t.Fatalf("не указано число доступных исполнителей: %s", response)
	}
}
