package httpapi_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/objectstorage"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/testutil"
)

func TestS3AudioFromUpload(t *testing.T) {
	pool, uow := testutil.Database(t)
	bucket, clipPuts := testObjectBucket(t)
	filename := httpAudioFixture(t)
	if filename == "" {
		t.Skip("требуется ffmpeg")
	}

	audio, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	settings := domain.DefaultSettings()
	settings.StorageDir = filepath.Join(t.TempDir(), "unused")

	if err := uow.Settings.Save(ctx, settings); err != nil {
		t.Fatal(err)
	}

	seedHTTPTrack(t, pool, 1)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := service.New(uow, logger, "")
	app.UseObjectStorage(bucket)

	router := httpapi.Router(app, logger)

	var artist, track uuid.UUID

	if err := pool.QueryRow(ctx, "SELECT artist_id, track_id FROM artist_to_track").Scan(&artist, &track); err != nil {
		t.Fatal(err)
	}

	download := uploadRecording(t, router, "/api/v1/tracks/"+track.String()+"/audio", audio)

	key, err := bucket.Key(download.URI)
	if err != nil {
		t.Fatal(err)
	}

	removeTestObject(t, bucket, key)
	assertS3Range(t, router, "/api/v1/downloads/"+download.ID.String()+"/file", audio[:32])

	pack := testS3Pack(artist, track, download.ID)
	if err := uow.Packs.Create(ctx, pack); err != nil {
		t.Fatal(err)
	}
	questions := pack.Rounds[0].Questions
	for _, q := range questions {
		removeTestObject(t, bucket, "music/clips/"+q.ID.String()+".mp3")
	}

	url := "/api/v1/quiz-packs/" + pack.ID.String()

	defer startQuizWorkers(t, app)()

	waitForQuizPack(t, client(t, router), url, func(pack domain.QuizPack) bool { return pack.Status == "ready" })

	first := client(t, router)("GET", url+"/questions/1/audio", "", 200)
	route := url + "/questions/2/audio"
	second := client(t, router)("GET", route, "", 200)

	if len(first) <= 32 || len(second) <= 32 || bytes.Equal(first, second) {
		t.Fatalf("ожидались два разных MP3: %d и %d байт", len(first), len(second))
	}

	assertS3Range(t, router, route, second[:32])

	if clipPuts != nil && clipPuts.Load() != 2 {
		t.Fatalf("ожидались отдельные загрузки клипов, получили %d", clipPuts.Load())
	}

	// Имитируем уже готовый пакет версии 7.7.0 с одним общим MP3.
	bundle := uuid.NewString() + ".mp3"
	bundleKey := "music/clips/packs/" + bundle
	bundleFile := filepath.Join(t.TempDir(), "pack.mp3")
	if err := os.WriteFile(bundleFile, bytes.Join([][]byte{first, second}, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bucket.PutFile(ctx, bundleKey, bundleFile, nil); err != nil {
		t.Fatal(err)
	}
	removeTestObject(t, bucket, bundleKey)

	if _, err := pool.Exec(ctx, `INSERT INTO quiz_clip_ranges(question_id,bundle_name,byte_offset,byte_size)
		VALUES($1,$3,0,$4),($2,$3,$4,$5)`, questions[0].ID, questions[1].ID, bundle, len(first), len(second)); err != nil {
		t.Fatal(err)
	}

	if clip := client(t, router)("GET", route, "", 200); !bytes.Equal(clip, second) {
		t.Fatalf("клип из общего MP3 изменился: %d байт", len(clip))
	}
	assertS3Range(t, router, route, second[:32])

	result, err := app.StorageAction(ctx, "delete", []string{key, bundleKey})
	if err != nil || len(result) != 2 || result[0].Error == "" || result[1].Error == "" {
		t.Fatalf("используемые трек и пакет должны быть защищены: %v, %v", result, err)
	}

	if _, err := os.Stat(settings.StorageDir); !os.IsNotExist(err) {
		t.Fatalf("режим S3 использовал каталог медиатеки: %v", err)
	}
}

func assertS3Range(t *testing.T, router http.Handler, route string, want []byte) {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, route, nil)
	req.Header.Set("Range", "bytes=0-31")

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusPartialContent || recorder.Header().Get("Content-Type") != "audio/mpeg" ||
		recorder.Header().Get("Content-Range") == "" || !bytes.Equal(recorder.Body.Bytes(), want) {
		t.Fatalf("неверный ответ Range: %d, %v, размер %d", recorder.Code, recorder.Header(), recorder.Body.Len())
	}
}

func testS3Pack(artist, track, download uuid.UUID) domain.QuizPack {
	start, finish, secondFinish := 0.0, 2.0, 1.0
	round := domain.QuizRound{ID: uuid.New(), Number: 1, Type: "artist_by_track"}
	question := domain.Question{
		ID: uuid.New(), RoundID: round.ID, Number: 1, ArtistID: artist, TrackID: &track,
		SoundDownloadID: &download, TrackStartSec: &start, TrackFinishSec: &finish,
		PrimaryText: "Кто исполнитель?", Answer: "Исполнитель", AnswerInfo: map[string]any{},
	}
	second := question
	second.ID, second.Number, second.TrackFinishSec = uuid.New(), 2, &secondFinish
	round.Questions = []domain.Question{question, second}

	return domain.QuizPack{
		ID: uuid.New(), Name: "Проверка S3", Tags: []string{}, Rounds: []domain.QuizRound{round},
	}
}

func testObjectBucket(t *testing.T) (*objectstorage.Bucket, *atomic.Int32) {
	t.Helper()

	var clipPuts *atomic.Int32

	if os.Getenv("QUIZ_TEST_S3") != "1" {
		clipPuts = new(atomic.Int32)
		server := httptest.NewTLSServer(testS3Handler(clipPuts))
		t.Cleanup(server.Close)
		t.Setenv("S3_ENDPOINT", server.URL)
		t.Setenv("S3_BUCKET", "quiz-test")
		t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
		t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")

		transport := http.DefaultTransport
		http.DefaultTransport = server.Client().Transport
		t.Cleanup(func() { http.DefaultTransport = transport })
	}

	bucket, err := objectstorage.FromEnv()
	if err != nil {
		t.Fatal(err)
	}

	return bucket, clipPuts
}

func testS3Handler(clipPuts *atomic.Int32) http.HandlerFunc {
	var mu sync.Mutex

	files := map[string][]byte{}

	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		name := r.URL.Path
		switch r.Method {
		case http.MethodPut:
			if _, exists := files[name]; exists {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if strings.Contains(name, "/music/clips/") {
				clipPuts.Add(1)
			}
			files[name] = data
		case http.MethodDelete:
			delete(files, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			data, exists := files[name]
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		}
	}
}

func removeTestObject(t *testing.T, bucket *objectstorage.Bucket, key string) {
	t.Helper()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := bucket.Delete(ctx, key); err != nil {
			t.Error(err)
		}
	})
}
