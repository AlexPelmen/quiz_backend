// Package httpapi предоставляет HTTP API музыкального квиз-сервиса.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"devkeeper.com/quiz"
	"devkeeper.com/quiz/internal/auth"
	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/logbuffer"
	"devkeeper.com/quiz/internal/service"
)

type api struct {
	app  *service.App
	log  *slog.Logger
	logs *logbuffer.Buffer
}

// Router создаёт маршруты API без авторизации.
func Router(app *service.App, logger *slog.Logger, buffers ...*logbuffer.Buffer) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)

	r := gin.New()
	r.Use(gin.RecoveryWithWriter(os.Stderr))

	h := &api{app: app, log: logger}
	if len(buffers) > 0 {
		h.logs = buffers[0]
	}

	r.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/ready", h.ready)

	v1 := r.Group("/api/v1")
	v1.GET("/album-guessing", h.guessingList)
	v1.GET("/album-guessing/count", h.catalogCount("album-guessing"))
	v1.GET("/album-cleanup/count", h.catalogCount("album-cleanup"))
	for _, resource := range []string{"artists", "albums", "tracks", "downloads", "quiz-packs"} {
		v1.GET("/"+resource+"/count", h.catalogCount(resource))
	}
	v1.GET("/downloads/active-count", h.downloadActiveCount)
	v1.PUT("/albums/:id/guessing", h.saveGuessing)
	v1.GET("/albums/:id/guessing-preview", h.guessingPreview)
	v1.GET("/quiz-packs/:id/questions/:number/cover", h.questionCover)
	v1.GET("/tags", h.listTags)
	v1.POST("/tags", h.saveTag)
	v1.PATCH("/tags/:id", h.saveTag)
	v1.DELETE("/tags/:id", h.deleteTag)
	v1.GET("/blacklist/:resource", h.listBlacklist)
	v1.POST("/blacklist/:resource/:id", h.addBlacklist)
	v1.DELETE("/blacklist/:resource/:id", h.removeBlacklist)

	for _, resource := range []string{"artists", "albums", "tracks", "downloads", "parsing-runs", "quiz-packs"} {
		v1.GET("/"+resource, h.read(resource))
		v1.GET("/"+resource+"/:id", h.read(resource))
	}

	for _, resource := range []string{"artists", "albums", "tracks", "quiz-packs"} {
		v1.POST("/"+resource, h.save(resource))
		v1.PATCH("/"+resource+"/:id", h.save(resource))
		v1.DELETE("/"+resource+"/:id", h.remove(resource))
	}

	v1.POST("/artists/:id/image", h.upload("artists"))
	v1.POST("/albums/:id/cover", h.upload("albums"))
	v1.POST("/tracks/:id/audio", h.upload("tracks"))
	v1.GET("/tracks/:id/artists", h.trackArtists)
	v1.POST("/artists/:id/retry", h.retryArtist)
	v1.POST("/parsing-errors/:id/requeue", h.requeueArtist)
	v1.POST("/parsing-runs", h.startParsing)
	v1.POST("/parsing-runs/:id/stop", h.stopParsing)
	v1.GET("/parsing-runs/:id/events", h.parseEvents)
	v1.GET("/analysis/popularity", h.analysisPopularity)
	v1.GET("/analysis/settings", h.analysisSettings)
	v1.PUT("/analysis/settings", h.saveAnalysisSettings)
	v1.GET("/analysis/runs", h.analysisRuns)
	v1.POST("/analysis/runs", h.startAnalysis)
	v1.GET("/album-cleanup", h.albumCleanupPreview)
	v1.POST("/album-cleanup", h.cleanupAlbums)
	v1.POST("/downloads/:id/retry", h.retryDownload)
	v1.POST("/downloads/start", h.startDownloads)
	v1.GET("/downloads/:id/file", h.file)
	v1.GET("/storage", h.storageReport)
	v1.POST("/storage/actions", h.storageAction)
	v1.GET("/quiz-packs/:id/questions/:number/audio", h.audio)
	v1.POST("/quiz-packs/:id/retry-clips", h.retryClips)
	v1.GET("/quiz-answer-options", h.answerOptions)
	v1.POST("/quiz-rounds/:id/results", h.recordRoundResult)
	v1.POST("/questions/:id/answer", h.submitAnswer)
	v1.GET("/questions/:id/like", h.questionLike)
	v1.PUT("/questions/:id/like", h.questionLike)
	v1.POST("/questions/:id/feedback", h.submitFeedback)
	v1.GET("/question-feedback", h.feedbackReports)
	v1.GET("/question-feedback/likes", h.feedbackLikes)
	v1.GET("/question-feedback/:id", h.feedbackReport)
	v1.DELETE("/question-feedback/:id", h.deleteFeedbackReport)
	v1.POST("/question-feedback/:id/actions/:action", h.resolveFeedbackReport)
	v1.GET("/question-feedback/:id/image", h.feedbackImage(false))
	v1.GET("/question-feedback/:id/answer-image", h.feedbackImage(true))
	v1.GET("/question-feedback/:id/audio", h.feedbackAudio)
	v1.GET("/system-logs", h.systemLogs)
	v1.GET("/quiz-templates", h.listQuizTemplates)
	v1.POST("/quiz-templates", h.saveQuizTemplate)
	v1.PATCH("/quiz-templates/:id", h.saveQuizTemplate)
	v1.DELETE("/quiz-templates/:id", h.remove("quiz-templates"))
	v1.GET("/settings", h.settings)
	v1.PATCH("/settings", h.patchSettings)
	v1.GET("/genius-quota", h.geniusQuota)
	v1.POST("/genius-quota/refresh", h.refreshGeniusQuota)

	return r
}

func (a *api) ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()

	c.Header("Cache-Control", "no-store")
	if err := a.app.Ready(ctx); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "ready", "version": quiz.Version()})
}

func (a *api) respond(c *gin.Context, value any, err error) {
	if err == nil {
		status := http.StatusOK
		if c.Request.Method == http.MethodPost {
			status = http.StatusCreated
		}

		c.JSON(status, value)

		return
	}

	code, message := http.StatusInternalServerError, "внутренняя ошибка сервиса"

	switch {
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, os.ErrNotExist):
		code, message = http.StatusNotFound, domain.ErrNotFound.Error()
	case errors.Is(err, domain.ErrInvalid):
		code, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, domain.ErrConflict):
		code, message = http.StatusConflict, err.Error()
	case errors.Is(err, domain.ErrInsufficient):
		code, message = http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		code, message = http.StatusGatewayTimeout, "превышено время ожидания"
	case errors.Is(err, context.Canceled):
		return
	}

	if code == http.StatusInternalServerError {
		a.log.Error("HTTP операция", "path", c.Request.URL.Path, "error", err)
	}

	c.JSON(code, gin.H{"error": message})
}

func requestID(c *gin.Context) (*uuid.UUID, error) {
	if c.Param("id") == "" {
		return nil, nil
	}

	id, err := uuid.Parse(c.Param("id"))
	if err != nil || id == uuid.Nil {
		return nil, domain.ErrInvalid
	}

	return &id, nil
}

func page(c *gin.Context) (domain.Page, error) {
	p := domain.Page{
		Limit: 50, Status: c.Query("status"), AudioStatus: c.Query("audio_status"),
		FileType: c.Query("file_type"), Tag: c.Query("tag"), Tags: c.QueryArray("tag"),
		Name: strings.TrimSpace(c.Query("name")),
	}

	if raw, present := c.GetQuery("excluded_from_quiz"); present {
		if raw != "true" && raw != "false" {
			return p, domain.ErrInvalid
		}
		excluded := raw == "true"
		p.ExcludedFromQuiz = &excluded
	}
	for key, target := range map[string]*int{"limit": &p.Limit, "offset": &p.Offset} {
		if raw := c.Query(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				return p, domain.ErrInvalid
			}

			*target = n
		}
	}

	if p.Limit < 1 || p.Limit > 200 {
		return p, domain.ErrInvalid
	}

	for key, target := range map[string]**uuid.UUID{
		"artist_id": &p.ArtistID, "album_id": &p.AlbumID, "track_id": &p.TrackID,
	} {
		if raw := c.Query(key); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return p, domain.ErrInvalid
			}

			*target = &id
		}
	}

	return p, nil
}

func (a *api) read(resource string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := requestID(c)
		if err != nil {
			a.respond(c, nil, err)
			return
		}

		p, err := page(c)
		if err != nil {
			a.respond(c, nil, err)
			return
		}

		if id == nil {
			p.Sort, p.Order = c.Query("sort"), c.Query("order")

			if !validCatalogSort(resource, p) {
				a.respond(c, nil, fmt.Errorf("%w: недопустимая сортировка", domain.ErrInvalid))
				return
			}
		}

		if resource == "quiz-packs" {
			if id != nil && (c.Query("play") == "1" || auth.ReadyPacksOnly(c.Request.Context())) {
				c.Header("Cache-Control", "no-store")

				pack, err := a.app.PlayingPack(c.Request.Context(), *id)
				a.respond(c, pack, err)

				return
			}

			p.Status = quizPackStatus(c)
		}

		value, err := a.app.Read(c.Request.Context(), service.ReadRequest{Resource: resource, ID: id, Page: p})
		a.respond(c, value, err)
	}
}

func quizPackStatus(c *gin.Context) string {
	if c.Query("status") == "ready" || auth.ReadyPacksOnly(c.Request.Context()) {
		return "ready"
	}

	return ""
}

func (a *api) retryClips(c *gin.Context) {
	id, err := requestID(c)
	if err == nil {
		err = a.app.RetryQuizClips(c.Request.Context(), *id)
	}

	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func validCatalogSort(resource string, p domain.Page) bool {
	if resource != "artists" && resource != "albums" && resource != "tracks" {
		return true
	}

	if p.Order != "" && p.Order != "asc" && p.Order != "desc" {
		return false
	}

	switch p.Sort {
	case "", "name", "yt_plays", "created_at":
		return true
	case "status":
		return true
	case "audio_status":
		return resource == "tracks"
	case "release_date":
		return resource == "albums"
	default:
		return false
	}
}

func (a *api) upload(resource string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := requestID(c)
		if err != nil {
			a.respond(c, nil, err)
			return
		}

		if c.ContentType() != "application/octet-stream" {
			c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "Требуется application/octet-stream"})
			return
		}

		value, err := a.app.Upload(c.Request.Context(), resource, *id, c.Request.Body)
		a.respond(c, value, err)
	}
}

func body(c *gin.Context) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)

	data, err := io.ReadAll(c.Request.Body)
	if err != nil || !json.Valid(data) || !strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		return nil, domain.ErrInvalid
	}

	return data, nil
}

func decode(c *gin.Context, target any) error {
	data, err := body(c)
	if err != nil {
		return err
	}

	return decodeObject(string(data), target)
}

func decodeObject(data string, target any) error {
	if !json.Valid([]byte(data)) || !strings.HasPrefix(strings.TrimSpace(data), "{") {
		return domain.ErrInvalid
	}

	d := json.NewDecoder(strings.NewReader(data))
	d.DisallowUnknownFields()

	if err := d.Decode(target); err != nil {
		return domain.ErrInvalid
	}

	return nil
}

func (a *api) save(resource string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := requestID(c)
		if err != nil {
			a.respond(c, nil, err)
			return
		}

		switch resource {
		case "artists":
			var f service.ArtistForm
			if err := decode(c, &f); err != nil {
				a.respond(c, nil, err)
				return
			}

			value, err := a.app.SaveArtist(c.Request.Context(), id, f)
			a.respond(c, value, err)
		case "albums", "tracks":
			a.saveCatalog(c, resource, id)
		case "quiz-packs":
			a.savePack(c, id)
		}
	}
}

func (a *api) saveCatalog(c *gin.Context, resource string, id *uuid.UUID) {
	var f service.CatalogForm
	if err := decode(c, &f); err != nil {
		a.respond(c, nil, err)
		return
	}

	if resource == "albums" {
		value, err := a.app.SaveAlbum(c.Request.Context(), id, f)
		a.respond(c, value, err)
	} else {
		value, err := a.app.SaveTrack(c.Request.Context(), id, f)
		a.respond(c, value, err)
	}
}

func (a *api) savePack(c *gin.Context, id *uuid.UUID) {
	if c.ContentType() == "multipart/form-data" {
		a.savePackWithCover(c, id)
		return
	}
	if id != nil {
		var f service.PackPatch
		if err := decode(c, &f); err != nil {
			a.respond(c, nil, err)
			return
		}

		value, err := a.app.PatchPack(c.Request.Context(), *id, f, nil)
		a.respond(c, value, err)

		return
	}

	var f service.PackForm

	if err := decode(c, &f); err != nil {
		a.respond(c, nil, err)
		return
	}

	value, err := a.app.Generate(c.Request.Context(), f, nil)
	a.respond(c, value, err)
}

func (a *api) recordRoundResult(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	var f service.RoundResultForm
	if err := decode(c, &f); err != nil {
		a.respond(c, nil, err)
		return
	}

	ctx := c.Request.Context()
	userID, authenticated := auth.UserID(ctx)

	switch {
	case f.Answers == nil && f.Correct == nil && f.Total == 0 && authenticated:
		err = a.app.RecordPlayedRound(ctx, *id, userID, f.AttemptID)
	case auth.ReadyPacksOnly(ctx):
		err = fmt.Errorf("%w: завершите раунд с проверенными ответами", domain.ErrInvalid)
	default:
		err = a.app.RecordRoundResult(ctx, *id, f)
	}

	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func (a *api) remove(resource string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := requestID(c)
		if err == nil {
			err = a.app.Delete(c.Request.Context(), resource, *id)
		}

		if err != nil {
			a.respond(c, nil, err)
			return
		}

		c.Status(http.StatusNoContent)
	}
}

func (a *api) startParsing(c *gin.Context) {
	var form struct {
		Refresh  bool   `json:"refresh"`
		Provider string `json:"provider"`
	}

	if c.Request.ContentLength != 0 {
		if err := decode(c, &form); err != nil {
			a.respond(c, nil, err)
			return
		}
	}

	if form.Provider != "" {
		if form.Refresh {
			a.respond(c, nil, domain.ErrInvalid)
			return
		}
		value, err := a.app.StartProviderParsing(c.Request.Context(), form.Provider)
		if err != nil {
			a.respond(c, nil, err)
			return
		}
		c.JSON(http.StatusAccepted, value)
		return
	}
	value, err := a.app.StartParsing(c.Request.Context(), form.Refresh)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.JSON(http.StatusAccepted, value)
}

func (a *api) parseEvents(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	p, err := page(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	events, err := a.app.ParseEvents(c.Request.Context(), *id, p)
	a.respond(c, events, err)
}

func (a *api) albumCleanupPreview(c *gin.Context) {
	p, err := page(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	rows, err := a.app.AlbumCleanupPreview(c.Request.Context(), p)
	a.respond(c, rows, err)
}

func (a *api) cleanupAlbums(c *gin.Context) {
	var form struct {
		IDs []uuid.UUID `json:"ids"`
	}

	if err := decode(c, &form); err != nil {
		a.respond(c, nil, err)
		return
	}

	if err := a.app.CleanupAlbums(c.Request.Context(), form.IDs); err != nil {
		a.respond(c, nil, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func (a *api) stopParsing(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	value, err := a.app.StopParsing(c.Request.Context(), *id)
	a.respond(c, value, err)
}

func (a *api) retryArtist(c *gin.Context) {
	id, err := requestID(c)
	if err == nil {
		err = a.app.RetryArtist(c.Request.Context(), *id)
	}

	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func (a *api) requeueArtist(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}
	status := "created"
	value, err := a.app.SaveArtist(c.Request.Context(), id, service.ArtistForm{Status: &status})
	a.respond(c, value, err)
}

func (a *api) startDownloads(c *gin.Context) {
	var form service.StartDownloadsForm
	if err := decode(c, &form); err != nil {
		a.respond(c, nil, err)
		return
	}

	count, err := a.app.StartDownloads(c.Request.Context(), form)
	a.respond(c, gin.H{"queued": count}, err)
}

func (a *api) storageReport(c *gin.Context) {
	value, err := a.app.StorageReport(c.Request.Context())
	a.respond(c, value, err)
}

func (a *api) trackArtists(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}
	value, err := a.app.TrackArtists(c.Request.Context(), *id)
	a.respond(c, value, err)
}

func (a *api) storageAction(c *gin.Context) {
	var form struct {
		Action string   `json:"action"`
		Paths  []string `json:"paths"`
	}
	if err := decode(c, &form); err != nil {
		a.respond(c, nil, err)
		return
	}
	value, err := a.app.StorageAction(c.Request.Context(), form.Action, form.Paths)
	a.respond(c, value, err)
}

func (a *api) retryDownload(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	var f service.DownloadForm
	if c.Request.ContentLength != 0 {
		if err := decode(c, &f); err != nil {
			a.respond(c, nil, err)
			return
		}
	}

	value, err := a.app.RetryDownload(c.Request.Context(), *id, f)
	a.respond(c, value, err)
}

func (a *api) settings(c *gin.Context) {
	value, err := a.app.Settings(c.Request.Context())
	a.respond(c, value, err)
}

func (a *api) geniusQuota(c *gin.Context) {
	value, err := a.app.GeniusQuota(c.Request.Context())
	a.respond(c, value, err)
}

func (a *api) refreshGeniusQuota(c *gin.Context) {
	value, err := a.app.RefreshGeniusQuota(c.Request.Context())
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.JSON(http.StatusOK, value)
}

func (a *api) patchSettings(c *gin.Context) {
	data, err := body(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	value, err := a.app.PatchSettings(c.Request.Context(), data)
	a.respond(c, value, err)
}

func (a *api) file(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	path, err := a.app.DownloadPath(c.Request.Context(), *id)
	a.serveFile(c, path, err)
}

func (a *api) audio(c *gin.Context) {
	id, err := requestID(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}

	number, err := strconv.Atoi(c.Param("number"))
	if err != nil || number < 1 || number > 100 {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	path, err := a.app.Audio(c.Request.Context(), *id, number, quizPackStatus(c) == "ready")
	if err == nil {
		c.Header("Content-Type", "audio/mpeg")
		c.Header("Content-Disposition", "inline; filename=question-"+strconv.Itoa(number)+".mp3")
	}

	a.serveFile(c, path, err)
}

func (a *api) serveFile(c *gin.Context, path string, err error) {
	if err == nil && strings.HasPrefix(path, "s3://") {
		a.serveObject(c, path)
		return
	}
	if err == nil {
		_, err = os.Stat(path)
	}

	if err != nil {
		a.respond(c, nil, err)
		return
	}

	c.File(path)
}
