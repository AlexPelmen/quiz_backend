package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"devkeeper.com/quiz/internal/domain"
)

// AnalysisPopularity возвращает до ста точек отсортированного рейтинга каталога.
func (a *App) AnalysisPopularity(ctx context.Context, filter domain.PopularityFilter) (domain.PopularitySample, error) {
	if filter.Metric == "yt_subs" && filter.Kind != "artist" {
		return domain.PopularitySample{}, fmt.Errorf("%w: подписчики доступны только для исполнителей", domain.ErrInvalid)
	}

	return a.uow.AnalysisPopularity(ctx, filter)
}

// AnalysisSettings возвращает таблицы анализа каталога.
func (a *App) AnalysisSettings(ctx context.Context) (domain.AnalysisSettings, error) {
	return a.uow.AnalysisSettings(ctx)
}

// SaveAnalysisSettings проверяет и сохраняет таблицы анализа.
func (a *App) SaveAnalysisSettings(ctx context.Context, settings domain.AnalysisSettings) (domain.AnalysisSettings, error) {
	if err := settings.Normalize(); err != nil {
		return settings, err
	}
	tags, err := a.uow.Tags.List(ctx)
	if err != nil {
		return settings, err
	}
	known := make(map[string]bool, len(tags))
	for _, tag := range tags {
		known[tag.ID.String()] = true
	}
	for _, rule := range settings.Tags {
		if !known[rule.TagID.String()] {
			return settings, fmt.Errorf("%w: тег %s отсутствует в справочнике", domain.ErrInvalid, rule.TagID)
		}
	}
	return settings, a.uow.SaveAnalysisSettings(ctx, settings)
}

// StartAnalysis ставит анализ в общую очередь каталога.
func (a *App) StartAnalysis(ctx context.Context) (domain.ParseRun, error) {
	run, err := a.uow.Runs.CreateProvider(ctx, domain.AnalysisProvider)
	if errors.Is(err, domain.ErrConflict) {
		return run, fmt.Errorf("%w: уже запущен анализ или парсинг", domain.ErrConflict)
	}
	return run, err
}

// AnalysisRuns возвращает историю запусков анализа.
func (a *App) AnalysisRuns(ctx context.Context, limit int) ([]domain.ParseRun, error) {
	return a.uow.Runs.AnalysisRuns(ctx, limit)
}

func (a *App) runAnalysis(ctx context.Context, run domain.ParseRun, settings domain.Settings) error {
	taskCtx, cancel := context.WithTimeout(ctx, time.Duration(settings.TaskTimeoutSeconds)*time.Second)
	defer cancel()
	err := a.uow.AnalyzeCatalog(taskCtx, run)
	if err == nil || ctx.Err() != nil {
		return err
	}
	return errors.Join(err, a.uow.Runs.FailAnalysis(ctx, run, err))
}
