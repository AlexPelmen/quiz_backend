package httpapi

import (
	"fmt"

	"github.com/gin-gonic/gin"

	"devkeeper.com/quiz/internal/domain"
)

func (a *api) analysisSettings(c *gin.Context) {
	value, err := a.app.AnalysisSettings(c.Request.Context())
	a.respond(c, value, err)
}

func (a *api) saveAnalysisSettings(c *gin.Context) {
	var settings domain.AnalysisSettings
	if err := c.ShouldBindJSON(&settings); err != nil {
		a.respond(c, nil, fmt.Errorf("%w: %v", domain.ErrInvalid, err))
		return
	}
	value, err := a.app.SaveAnalysisSettings(c.Request.Context(), settings)
	a.respond(c, value, err)
}

func (a *api) analysisRuns(c *gin.Context) {
	p, err := page(c)
	if err != nil {
		a.respond(c, nil, err)
		return
	}
	value, err := a.app.AnalysisRuns(c.Request.Context(), p.Limit)
	a.respond(c, value, err)
}

func (a *api) startAnalysis(c *gin.Context) {
	value, err := a.app.StartAnalysis(c.Request.Context())
	a.respond(c, value, err)
}
