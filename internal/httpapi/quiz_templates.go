package httpapi

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/service"
)

func (a *api) listQuizTemplates(c *gin.Context) {
	value, err := a.app.QuizTemplates(c.Request.Context())
	a.respond(c, value, err)
}

func (a *api) saveQuizTemplate(c *gin.Context) {
	var id *uuid.UUID
	if c.Param("id") != "" {
		var err error
		id, err = requestID(c)
		if err != nil {
			a.respond(c, nil, err)
			return
		}
	}
	var f service.QuizTemplateForm
	if err := decode(c, &f); err != nil {
		a.respond(c, nil, err)
		return
	}
	value, err := a.app.SaveQuizTemplate(c.Request.Context(), id, f)
	a.respond(c, value, err)
}
