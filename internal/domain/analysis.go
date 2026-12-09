package domain

import (
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// AnalysisProvider обозначает анализ каталога в общей очереди фоновых запусков.
const AnalysisProvider = "catalog_analysis"

// PopularityFilter задаёт материал, метрику и смещение рейтинга.
type PopularityFilter struct {
	Kind   string
	Metric string
	Tags   []string
	Offset int64
}

// PopularityPoint содержит исходное место объекта и метрику YouTube Music.
type PopularityPoint struct {
	Rank       int64  `json:"rank"`
	Name       string `json:"name"`
	ArtistName string `json:"artist_name,omitempty"`
	YtPlays    *int64 `json:"yt_plays,omitempty"`
	YtSubs     *int64 `json:"yt_subs,omitempty"`
}

// PopularitySample описывает выборку из рейтинга и параметры его шкал.
type PopularitySample struct {
	Total     int64             `json:"total"`
	Unrated   int64             `json:"unrated"`
	MaxPlays  *int64            `json:"max_plays,omitempty"`
	MaxSubs   *int64            `json:"max_subs,omitempty"`
	Offset    int64             `json:"offset"`
	MaxOffset int64             `json:"max_offset"`
	Points    []PopularityPoint `json:"points"`
}

// CatalogTarget задаёт объём подборки начиная с указанного числа подписчиков.
type CatalogTarget struct {
	Subscribers int64 `json:"subscribers"`
	Tracks      int32 `json:"tracks"`
	Albums      int32 `json:"albums"`
}

// TagTargets содержит таблицу целей для одного тега.
type TagTargets struct {
	TagID uuid.UUID       `json:"tag_id"`
	Rows  []CatalogTarget `json:"rows"`
}

// AnalysisSettings содержит общую таблицу и таблицы тегов в порядке приоритета.
type AnalysisSettings struct {
	Default []CatalogTarget `json:"default"`
	Tags    []TagTargets    `json:"tags"`
}

// DefaultAnalysisSettings воспроизводит исходные пороги парсинга.
func DefaultAnalysisSettings() AnalysisSettings {
	return AnalysisSettings{
		Default: []CatalogTarget{
			{0, 1, 1}, {100_000, 2, 1}, {300_000, 3, 1}, {500_000, 4, 2},
			{1_000_000, 5, 3}, {2_000_000, 6, 3}, {3_000_000, 6, 4},
			{5_000_000, 7, 5}, {10_000_000, 8, 5},
		},
		Tags: []TagTargets{},
	}
}

// Normalize проверяет таблицы и упорядочивает строки по порогу.
func (s *AnalysisSettings) Normalize() error {
	if err := normalizeTargetRows(s.Default); err != nil {
		return fmt.Errorf("%w: общая таблица: %v", ErrInvalid, err)
	}
	seen := make(map[uuid.UUID]bool, len(s.Tags))
	for _, rule := range s.Tags {
		if rule.TagID == uuid.Nil || seen[rule.TagID] {
			return fmt.Errorf("%w: у каждой таблицы должен быть уникальный тег", ErrInvalid)
		}
		seen[rule.TagID] = true
		if err := normalizeTargetRows(rule.Rows); err != nil {
			return fmt.Errorf("%w: таблица тега %s: %v", ErrInvalid, rule.TagID, err)
		}
	}
	if s.Tags == nil {
		s.Tags = []TagTargets{}
	}
	return nil
}

func normalizeTargetRows(rows []CatalogTarget) error {
	slices.SortFunc(rows, func(a, b CatalogTarget) int {
		if a.Subscribers < b.Subscribers {
			return -1
		}
		if a.Subscribers > b.Subscribers {
			return 1
		}
		return 0
	})
	if len(rows) == 0 || rows[0].Subscribers != 0 {
		return fmt.Errorf("нужна строка от 0 подписчиков")
	}
	for i, row := range rows {
		if row.Tracks <= 0 || row.Albums <= 0 || (i > 0 && rows[i-1].Subscribers == row.Subscribers) {
			return fmt.Errorf("пороги должны быть уникальными, цели должны быть больше нуля")
		}
	}
	return nil
}

// InitialTargets вычисляет цели из общей таблицы при первом импорте.
func (s AnalysisSettings) InitialTargets(subscribers *int64) (tracks, albums int) {
	for i := len(s.Default) - 1; i > 0; i-- {
		if subscribers != nil && *subscribers >= s.Default[i].Subscribers {
			return int(s.Default[i].Tracks), int(s.Default[i].Albums)
		}
	}
	return int(s.Default[0].Tracks), int(s.Default[0].Albums)
}
