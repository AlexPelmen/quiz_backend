package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/service"
)

func (a *api) savePackWithCover(c *gin.Context, id *uuid.UUID) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 101<<20)

	if err := c.Request.ParseMultipartForm(1 << 20); err != nil {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	defer func() {
		if err := c.Request.MultipartForm.RemoveAll(); err != nil {
			a.log.Error("удаление временных файлов пакета", "error", err)
		}
	}()

	var (
		f     service.PackForm
		patch service.PackPatch
	)

	target := any(&f)
	if id != nil {
		target = &patch
	}

	data := c.Request.FormValue("pack")
	if len(data) > 1<<20 || decodeObject(data, target) != nil {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	cover, _, err := c.Request.FormFile("cover")
	if err != nil {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	defer func() {
		if err := cover.Close(); err != nil {
			a.log.Error("закрытие обложки пакета", "error", err)
		}
	}()

	if id != nil {
		value, err := a.app.PatchPack(c.Request.Context(), *id, patch, cover)
		a.respond(c, value, err)

		return
	}

	value, err := a.app.Generate(c.Request.Context(), f, cover)
	a.respond(c, value, err)
}
