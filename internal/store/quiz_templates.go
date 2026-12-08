package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// QuizTemplate хранит именованную конфигурацию генерации.
type QuizTemplate struct {
	ID        uuid.UUID       `json:"id"`
	Name      string          `json:"name"`
	Settings  json.RawMessage `json:"settings"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// Templates перечисляет шаблоны, доступные в редакторе пакета.
func (r PackRepository) Templates(ctx context.Context) ([]QuizTemplate, error) {
	return query[QuizTemplate](ctx, r.db, "SELECT * FROM quiz_templates ORDER BY lower(name),name,id", nil)
}

// SaveTemplate создаёт или обновляет шаблон пакета.
func (r PackRepository) SaveTemplate(ctx context.Context, id *uuid.UUID, name string, settings json.RawMessage) (QuizTemplate, error) {
	if id == nil {
		return one[QuizTemplate](ctx, r.db, "INSERT INTO quiz_templates(id,name,settings) VALUES($1,$2,$3) RETURNING *",
			[]any{uuid.New(), name, settings})
	}
	return one[QuizTemplate](ctx, r.db, "UPDATE quiz_templates SET name=$2,settings=$3,updated_at=now() WHERE id=$1 RETURNING *",
		[]any{*id, name, settings})
}

// DeleteTemplate удаляет шаблон квиз-пакета.
func (r PackRepository) DeleteTemplate(ctx context.Context, id uuid.UUID) error {
	return execute(ctx, r.db, "DELETE FROM quiz_templates WHERE id=$1", []any{id})
}
