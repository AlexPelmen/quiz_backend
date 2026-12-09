package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"devkeeper.com/quiz/internal/domain"
)

func (a *api) listBlacklist(c *gin.Context) {
	value, err := a.app.Blacklist(c.Request.Context(), c.Param("resource"))
	a.respond(c, value, err)
}

func (a *api) addBlacklist(c *gin.Context) {
	id, err := requestID(c)
	if err != nil || id == nil {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	value, err := a.app.AddBlacklist(c.Request.Context(), c.Param("resource"), *id)
	a.respond(c, value, err)
}

func (a *api) removeBlacklist(c *gin.Context) {
	id, err := requestID(c)
	if err != nil || id == nil {
		a.respond(c, nil, domain.ErrInvalid)
		return
	}

	if err := a.app.RemoveBlacklist(c.Request.Context(), c.Param("resource"), *id); err != nil {
		a.respond(c, nil, err)
		return
	}

	c.Status(http.StatusNoContent)
}
