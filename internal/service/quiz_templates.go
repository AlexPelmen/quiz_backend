package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/store"
)

// QuizTemplateForm передаёт название шаблона и настройки будущего пакета.
type QuizTemplateForm struct {
	Name     string   `json:"name"`
	Settings PackForm `json:"settings"`
}

// QuizTemplates возвращает сохранённые конфигурации для редактора пакетов.
func (a *App) QuizTemplates(ctx context.Context) ([]store.QuizTemplate, error) {
	return a.uow.Packs.Templates(ctx)
}

// SaveQuizTemplate проверяет конфигурацию и сохраняет шаблон.
func (a *App) SaveQuizTemplate(ctx context.Context, id *uuid.UUID, f QuizTemplateForm) (store.QuizTemplate, error) {
	name := strings.TrimSpace(f.Name)
	if err := validateCatalogName(name); err != nil {
		return store.QuizTemplate{}, err
	}
	level := f.Settings.Difficulty
	if level == "" {
		level = "medium"
	}
	if !validDifficulty(level) {
		return store.QuizTemplate{}, fmt.Errorf("%w: неизвестная сложность", domain.ErrInvalid)
	}
	if _, err := f.Settings.configuredRounds(level); err != nil {
		return store.QuizTemplate{}, err
	}
	raw, err := json.Marshal(f.Settings)
	if err != nil {
		return store.QuizTemplate{}, err
	}
	return a.uow.Packs.SaveTemplate(ctx, id, name, raw)
}
