package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/testutil"
)

func TestPackRoundOptions(t *testing.T) {
	pool, uow := testutil.Database(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := httpapi.Router(service.New(uow, logger, ""), logger)
	call := client(t, router)

	for i := range 10 {
		seedHTTPTrack(t, pool, i)

		name := fmt.Sprintf("%c%s%c", 'a'+i, strings.Repeat("m", i), 'b'+i)
		if i == 0 {
			name = "Аб"
		}

		if _, err := pool.Exec(t.Context(), "UPDATE artists SET name=$1 WHERE name=$2",
			name, fmt.Sprintf("Исполнитель %d", i)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := pool.Exec(t.Context(), `WITH next AS MATERIALIZED (
            SELECT gen_random_uuid() AS id,artists.id AS artist_id,'Релиз ' || n AS name,n
            FROM artists CROSS JOIN generate_series(1,12) AS n
        ), saved AS (INSERT INTO albums(id,name,source_yt_plays) SELECT id,name,n FROM next RETURNING id)
        INSERT INTO artist_to_album(album_id,artist_id)
            SELECT saved.id,next.artist_id FROM saved JOIN next USING(id)`); err != nil {
		t.Fatal(err)
	}

	for _, kind := range []string{"artist_cities", "artist_growth", "artist_alphabet", "artist_by_albums"} {
		t.Run(kind, func(t *testing.T) {
			post := client(t, router)
			body := fmt.Sprintf(`{"name":"Раунд","difficulty":"hard","question_count":10,"round_types":[%q]}`, kind)

			var pack domain.QuizPack

			decodeResult(t, post("POST", "/api/v1/quiz-packs", body, 201), &pack)
			checkSelectedRound(t, pack, kind)
		})
	}

	call("POST", "/api/v1/quiz-packs", `{"name":"Пустой","round_types":[]}`, 400)
	call("POST", "/api/v1/quiz-packs", `{"name":"Повтор","round_types":["artist_cities","artist_cities"]}`, 400)

	storage, err := json.Marshal(map[string]string{"storage_dir": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	call("PATCH", "/api/v1/settings", string(storage), 200)
	testPackCover(t, router)
}

func checkSelectedRound(t *testing.T, pack domain.QuizPack, kind string) {
	t.Helper()

	if pack.Difficulty != "hard" || len(pack.Rounds) != 1 || pack.Rounds[0].Type != kind ||
		len(pack.Rounds[0].Questions) != 10 {
		t.Fatal("пакет не соответствует выбранным параметрам")
	}

	for i, q := range pack.Rounds[0].Questions {
		if kind == "artist_by_albums" {
			names := strings.Split(q.SecondaryText, "\n")
			seen := map[string]bool{}

			for _, name := range names {
				seen[name] = true
			}

			if len(names) != 10 || len(seen) != 10 || q.SoundDownloadID != nil {
				t.Fatalf("ожидалось десять уникальных названий альбомов: %q", q.SecondaryText)
			}

			continue
		}

		if q.SecondaryText != "" {
			t.Fatalf("лишняя подсказка в раунде %s: %q", kind, q.SecondaryText)
		}

		name := domain.TransliterateRussian(strings.ToLower(q.Answer))
		if name[0] != byte('a'+i) || name[len(name)-1] != byte('b'+i) || len(name) != 2+i || q.SoundDownloadID == nil {
			t.Fatalf("неверный вопрос в последовательности на позиции %d: %q", i, q.Answer)
		}
	}
}

func testPackCover(t *testing.T, router http.Handler) {
	t.Helper()

	image, err := os.ReadFile(makeCoverFixture(t))
	if err != nil {
		t.Fatal(err)
	}

	response := packCoverRequest(t, router, image, coverRequest{
		method: "POST", path: "/api/v1/quiz-packs", status: 201,
		data: `{"name":"С картинкой","difficulty":"easy","question_count":10,"round_types":["artist_by_track"]}`,
	})

	var pack domain.QuizPack

	decodeResult(t, response, &pack)

	if pack.Difficulty != "easy" || pack.CoverDownloadID == nil {
		t.Fatal("обложка или сложность не сохранены")
	}

	path := "/api/v1/quiz-packs/" + pack.ID.String()

	var updated domain.QuizPack

	patch := packCoverRequest(t, router, image, coverRequest{
		method: "PATCH", path: path, status: 200, data: `{"description":"Новое описание"}`,
	})
	decodeResult(t, patch, &updated)

	if updated.CoverDownloadID == nil || *updated.CoverDownloadID == *pack.CoverDownloadID ||
		updated.Description != "Новое описание" || updated.Rounds[0].Questions[0].ID != pack.Rounds[0].Questions[0].ID {
		t.Fatal("замена оформления должна сохранить вопросы и записать новое изображение")
	}

	call := client(t, router)

	got := call("GET", "/api/v1/downloads/"+updated.CoverDownloadID.String()+"/file", "", 200)
	if !bytes.Equal(got, image) {
		t.Fatal("загруженная обложка отличается от исходной")
	}

	var withoutCover domain.QuizPack

	decodeResult(t, call("PATCH", path, `{"remove_cover":true}`, 200), &withoutCover)

	if withoutCover.CoverDownloadID != nil || withoutCover.Description != updated.Description {
		t.Fatal("удаление обложки меняет только изображение")
	}
}

type coverRequest struct {
	method, path, data string
	status             int
}

func packCoverRequest(t *testing.T, router http.Handler, image []byte, request coverRequest) []byte {
	t.Helper()

	var body bytes.Buffer
	form := multipart.NewWriter(&body)

	if err := form.WriteField("pack", request.data); err != nil {
		t.Fatal(err)
	}

	cover, err := form.CreateFormFile("cover", "cover.png")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cover.Write(image); err != nil {
		t.Fatal(err)
	}

	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(request.method, request.path, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())

	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)

	if response.Code != request.status {
		t.Fatalf("пакет с обложкой: %d %s", response.Code, response.Body)
	}

	return response.Body.Bytes()
}
