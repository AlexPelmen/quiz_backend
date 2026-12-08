package service

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"devkeeper.com/quiz/internal/domain"
)

// QuestionSettings переопределяет только переданные настройки вопроса.
type QuestionSettings struct {
	Prompt *string `json:"prompt,omitempty"`
	Desc   *string `json:"desc,omitempty"`
	Timing *struct {
		Guess *int `json:"guess,omitempty"`
		Last  *int `json:"last,omitempty"`
	} `json:"timing,omitempty"`
	Year *struct {
		Start int `json:"s,omitempty"`
		End   int `json:"t,omitempty"`
	} `json:"year,omitempty"`
	Tags *struct {
		Include []string `json:"in,omitempty"`
		Exclude []string `json:"ex,omitempty"`
	} `json:"tags,omitempty"`
	Snake      *bool   `json:"snake_rule,omitempty"`
	Stairs     *bool   `json:"stairs_rule,omitempty"`
	Alphabet   *bool   `json:"alphabet_rule,omitempty"`
	Tip        *string `json:"tip,omitempty"`
	Ask        *string `json:"ask,omitempty"`
	Answer     *string `json:"answer,omitempty"`
	Difficulty *string `json:"difficulty,omitempty"`
	TagScope   *string `json:"tag_scope,omitempty"`
}

// QuestionVariant задаёт настройки и размер квоты или вес варианта.
type QuestionVariant struct {
	QuestionSettings
	Count       int `json:"count,omitempty"`
	Probability int `json:"probability,omitempty"`
	Posibility  int `json:"posibility,omitempty"`
}

// RoundSettings задаёт размер, порядок и переопределения раунда.
type RoundSettings struct {
	QuestionSettings
	Name        string            `json:"name,omitempty"`
	Description string            `json:"desc,omitempty"`
	QuestionNum *int              `json:"question_num,omitempty"`
	Defaults    QuestionSettings  `json:"defaults,omitzero"`
	Shuffling   string            `json:"shuffling,omitempty"`
	Maps        []QuestionVariant `json:"maps,omitzero"`
	SelectionID string            `json:"selection_id,omitempty"`
}

// QuizSelection хранит подборку, которую можно назначить нескольким раундам.
type QuizSelection struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Shuffling string            `json:"shuffling,omitempty"`
	TagScope  string            `json:"tag_scope,omitempty"`
	Maps      []QuestionVariant `json:"maps"`
}

type questionConfig struct {
	prompt, ask, answer, tip, difficulty, tagScope string
	guess, last, startYear, endYear                int
	include, exclude                               []string
	snake, stairs, alphabet                        bool
}

func (c questionConfig) with(s QuestionSettings) questionConfig {
	override(&c.prompt, s.Desc)
	override(&c.prompt, s.Prompt)
	override(&c.ask, s.Ask)
	override(&c.answer, s.Answer)
	override(&c.tip, s.Tip)
	override(&c.difficulty, s.Difficulty)
	override(&c.tagScope, s.TagScope)
	override(&c.snake, s.Snake)
	override(&c.stairs, s.Stairs)
	override(&c.alphabet, s.Alphabet)
	if s.Timing != nil {
		override(&c.guess, s.Timing.Guess)
		override(&c.last, s.Timing.Last)
	}
	if s.Year != nil {
		c.startYear, c.endYear = s.Year.Start, s.Year.End
	}
	if s.Tags != nil {
		c.include, c.exclude = s.Tags.Include, s.Tags.Exclude
	}

	return c
}

func override[T any](value *T, setting *T) {
	if setting != nil {
		*value = *setting
	}
}

func validDifficulty(value string) bool {
	return value == "easy" || value == "medium" || value == "hard"
}

func (c questionConfig) validate() error {
	if c.tagScope != "" && c.tagScope != "material" && c.tagScope != "artist" {
		return fmt.Errorf("%w: неизвестный источник тегов %q", domain.ErrInvalid, c.tagScope)
	}
	switch c.ask {
	case "song", "artist_photo", "album.cover", "album.list":
	default:
		return fmt.Errorf("%w: неизвестный формат вопроса %q", domain.ErrInvalid, c.ask)
	}
	if c.answer != "artist.name" && (c.answer != "song.name" || c.ask != "song") {
		return fmt.Errorf("%w: ответ %q недоступен для формата %q", domain.ErrInvalid, c.answer, c.ask)
	}
	if c.tip != "none" && c.tip != "first_letter" && c.tip != "answer_vowels" {
		return fmt.Errorf("%w: неизвестная подсказка %q", domain.ErrInvalid, c.tip)
	}
	if !validDifficulty(c.difficulty) || c.guess < 1 || c.last < 0 {
		return fmt.Errorf("%w: проверьте сложность и время вопроса", domain.ErrInvalid)
	}
	if c.startYear < 0 || c.endYear < 0 || c.startYear > 9999 || c.endYear > 9999 ||
		(c.endYear != 0 && c.startYear > c.endYear) {
		return fmt.Errorf("%w: неверные границы года выпуска", domain.ErrInvalid)
	}
	for _, tag := range c.include {
		if slices.Contains(c.exclude, tag) {
			return fmt.Errorf("%w: тег %q одновременно включён и исключён", domain.ErrInvalid, tag)
		}
	}
	return nil
}

type roundConfig struct {
	name, description, order, selection string
	size                                int
	variants                            []questionConfig
	distribution                        []int
}

func (f PackForm) configuredRounds(difficulty string) ([]roundConfig, error) {
	if len(f.Rounds) == 0 || len(f.Rounds) > 10 {
		return nil, fmt.Errorf("%w: укажите от 1 до 10 раундов", domain.ErrInvalid)
	}
	if f.QuestionCount != nil || len(f.RoundTypes) != 0 {
		return nil, fmt.Errorf("%w: количество и типы вопросов задаются в раундах", domain.ErrInvalid)
	}

	selections := make(map[string]QuizSelection, len(f.Selections))

	for _, selection := range f.Selections {
		if selection.ID == "" || selections[selection.ID].ID != "" || strings.TrimSpace(selection.Name) == "" ||
			len(selection.Maps) == 0 || len(selection.Maps) > 100 {
			return nil, fmt.Errorf("%w: нужны название, уникальный идентификатор и от 1 до 100 вариантов", domain.ErrInvalid)
		}

		selections[selection.ID] = selection
	}

	defaults := questionConfig{ask: "song", answer: "artist.name", tip: "none", guess: 30, last: 5, difficulty: difficulty}
	defaults = defaults.with(f.Defaults)
	order := f.Shuffling
	if order == "" {
		order = "one-by-one"
	}
	rounds := make([]roundConfig, 0, len(f.Rounds))
	total := 0
	for i, r := range f.Rounds {
		base, maps, roundOrder := defaults, f.Maps, order

		var selection QuizSelection

		if r.SelectionID != "" {
			selection = selections[r.SelectionID]
			if selection.ID == "" || r.Maps != nil {
				return nil, fmt.Errorf("%w: раунд %d — выберите подборку без отдельных вариантов", domain.ErrInvalid, i+1)
			}

			maps = selection.Maps

			if selection.Shuffling != "" {
				roundOrder = selection.Shuffling
			}

			if selection.TagScope != "" {
				base.tagScope = selection.TagScope
			}
		}

		model, err := r.resolve(base, roundOrder, maps)
		if err != nil {
			return nil, fmt.Errorf("раунд %d: %w", i+1, err)
		}

		model.selection = selection.Name
		total += model.size
		rounds = append(rounds, model)
	}
	if total > 100 {
		return nil, fmt.Errorf("%w: в пакете может быть не более 100 вопросов", domain.ErrInvalid)
	}
	return rounds, nil
}

func (r RoundSettings) resolve(defaults questionConfig, order string, maps []QuestionVariant) (roundConfig, error) {
	model := roundConfig{name: strings.TrimSpace(r.Name), description: r.Description, size: roundSize, order: order}
	override(&model.size, r.QuestionNum)
	if model.size < 1 || model.size > 100 {
		return model, fmt.Errorf("%w: укажите от 1 до 100 вопросов", domain.ErrInvalid)
	}
	if r.Shuffling != "" {
		model.order = r.Shuffling
	}

	switch model.order {
	case "one-by-one", "shuffle", "random", "shuffle-even", "blocks":
	default:
		return model, fmt.Errorf("%w: неизвестный порядок вопросов %q", domain.ErrInvalid, model.order)
	}
	if r.Maps != nil {
		maps = r.Maps
	}
	base := defaults.with(r.QuestionSettings).with(r.Defaults)
	if len(maps) == 0 {
		model.variants = []questionConfig{base}
		return model, base.validate()
	}
	if len(maps) > 100 {
		return model, fmt.Errorf("%w: слишком много вариантов", domain.ErrInvalid)
	}
	sum := 0
	for i, v := range maps {
		spec := base.with(v.QuestionSettings)
		if err := spec.validate(); err != nil {
			return model, fmt.Errorf("вариант %d: %w", i+1, err)
		}
		model.variants = append(model.variants, spec)

		if model.order == "one-by-one" || model.order == "shuffle-even" || model.order == "blocks" {
			continue
		}
		value := v.Count
		if model.order == "random" {
			value = v.Probability
			if value == 0 {
				value = v.Posibility
			}
		}
		if value < 1 || value > 100 {
			return model, fmt.Errorf("%w: вариант %d — укажите значение от 1 до 100", domain.ErrInvalid, i+1)
		}
		sum += value
		model.distribution = append(model.distribution, value)
	}
	if model.order == "shuffle" && sum != model.size {
		return model, fmt.Errorf("%w: сумма квот должна равняться количеству вопросов", domain.ErrInvalid)
	}
	if model.order == "random" && sum != 100 {
		return model, fmt.Errorf("%w: сумма вероятностей должна равняться 100%%", domain.ErrInvalid)
	}
	return model, nil
}

func (r roundConfig) questionOrder() []int {
	order := make([]int, r.size)
	if len(r.variants) == 1 {
		return order
	}
	switch r.order {
	case "shuffle", "shuffle-even", "blocks":
		i := 0

		for variant := range r.variants {
			count := r.size / len(r.variants)
			if variant < r.size%len(r.variants) {
				count++
			}

			if r.order == "shuffle" {
				count = r.distribution[variant]
			}
			for range count {
				order[i] = variant
				i++
			}
		}

		if r.order != "blocks" {
			rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		}
	case "random":
		for i := range order {
			draw := rand.IntN(100)
			for variant, probability := range r.distribution {
				draw -= probability
				if draw < 0 {
					order[i] = variant
					break
				}
			}
		}
	default:
		for i := range order {
			order[i] = i % len(r.variants)
		}
	}
	return order
}
