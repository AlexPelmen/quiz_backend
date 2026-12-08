package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/store"
)

func buildConfiguredPack(ctx context.Context, tx *store.UnitOfWork, pack *domain.QuizPack, rounds []roundConfig, tag string, settings domain.Settings) error {
	tags, err := tx.Tags.List(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(tags))
	for _, entry := range tags {
		known[entry.Name] = true
	}
	if tag != "" && !known[tag] {
		return fmt.Errorf("%w: тег исполнителя %q удалён или не существует", domain.ErrInvalid, tag)
	}

	used := []uuid.UUID{}
	number := 0
	for i, config := range rounds {
		round := domain.QuizRound{
			ID: uuid.New(), PackID: pack.ID, Number: i + 1, Type: "custom",
			Name: config.name, Description: config.description,
		}
		if len(config.variants) == 1 {
			round.Type = config.variants[0].roundType()
		}
		label := fmt.Sprintf("раунд %d", i+1)
		if round.Name != "" {
			label += " «" + round.Name + "»"
		}
		pools, err := configuredPools(ctx, tx.Packs, config, tag, settings, known)
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		round, err = buildConfiguredRound(ctx, tx.Packs, round, config, pools, used, number)
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		pack.Rounds = append(pack.Rounds, round)
		number += len(round.Questions)
		for _, question := range round.Questions {
			used = append(used, question.ArtistID)
		}
	}
	return nil
}

type questionPool struct {
	filter store.PickFilter
	audio  []store.AudioTrack
}

func configuredPools(ctx context.Context, packs store.PackRepository, round roundConfig, tag string, settings domain.Settings, known map[string]bool) ([]questionPool, error) {
	pools := make([]questionPool, len(round.variants))
	for i, spec := range round.variants {
		for _, tags := range [][]string{spec.include, spec.exclude} {
			for _, name := range tags {
				if !known[name] {
					return nil, fmt.Errorf("%w: вариант %d — тег %q удалён или не существует", domain.ErrInvalid, i+1, name)
				}
			}
		}
		input := roundInput{Kind: spec.materialKind(), Tag: tag, Pack: domain.QuizPack{Difficulty: spec.difficulty}, Settings: settings}
		pools[i].filter = input.pickFilter()
		pools[i].filter.IncludeTags, pools[i].filter.ExcludeTags = spec.include, spec.exclude
		pools[i].filter.TagsOnArtist = spec.tagScope == "artist"
		pools[i].filter.StartYear, pools[i].filter.EndYear = spec.startYear, spec.endYear
		if pools[i].filter.UsesAudio() {
			var err error
			pools[i].audio, err = packs.AudioTracksFiltered(ctx, pools[i].filter)
			if err != nil {
				return nil, err
			}
		}
	}
	return pools, nil
}

func buildConfiguredRound(ctx context.Context, packs store.PackRepository, round domain.QuizRound, config roundConfig, pools []questionPool, used []uuid.UUID, offset int) (domain.QuizRound, error) {
	if config.order != "random" {
		if err := checkAudioAvailability(config, pools, used); err != nil {
			return round, err
		}
	}

	var failed int
	for range 10 {
		remaining := slices.Clone(used)
		round.Questions = nil
		previous := ""
		for i, variant := range config.questionOrder() {
			spec, pool := config.variants[variant], pools[variant]
			lookahead := 0
			if len(pools) == 1 {
				lookahead = config.size - i - 1
			}
			candidate, err := pool.pick(ctx, packs, spec, remaining, previous, lookahead)
			if errors.Is(err, domain.ErrNotFound) {
				failed = variant + 1
				break
			}
			if err != nil {
				return round, err
			}
			q, err := spec.makeQuestion(candidate)
			if errors.Is(err, domain.ErrNotFound) {
				failed = variant + 1
				break
			}
			if err != nil {
				return round, err
			}
			q.ID, q.RoundID, q.Number = uuid.New(), round.ID, offset+i+1
			round.Questions = append(round.Questions, q)
			remaining = append(remaining, q.ArtistID)
			previous = q.Answer
		}
		if len(round.Questions) == config.size {
			return round, nil
		}
	}
	return round, fmt.Errorf("%w: вариант %d — недостаточно подходящих вопросов за 10 попыток", domain.ErrInsufficient, failed)
}

func checkAudioAvailability(config roundConfig, pools []questionPool, used []uuid.UUID) error {
	needs := make([]int, len(pools))
	for _, variant := range config.questionOrder() {
		needs[variant]++
	}

	for i, pool := range pools {
		if needs[i] == 0 || !pool.filter.UsesAudio() {
			continue
		}

		artists := make(map[uuid.UUID]struct{})

		for _, track := range pool.audio {
			if !slices.Contains(used, track.ArtistID) && (pool.filter.Kind != "track_vowels" || track.HasConsonant) {
				artists[track.ArtistID] = struct{}{}
			}
		}

		if len(artists) < needs[i] {
			label := fmt.Sprintf("вариант %d", i+1)
			if config.selection != "" {
				label = fmt.Sprintf("подборка «%s», %s", config.selection, label)
			}

			return fmt.Errorf("%w: %s — нужно %d исполнителей с подходящим аудио, доступно %d",
				domain.ErrInsufficient, label, needs[i], len(artists))
		}
	}

	return nil
}

func (p questionPool) pick(ctx context.Context, packs store.PackRepository, spec questionConfig, excluded []uuid.UUID, previous string, lookahead int) (domain.Candidate, error) {
	if !spec.snake && !spec.stairs && !spec.alphabet {
		if p.filter.UsesAudio() {
			return packs.PickAudio(ctx, p.audio, excluded, p.filter)
		}
		return packs.Pick(ctx, excluded, p.filter)
	}

	if !p.filter.UsesAudio() {
		artists, err := packs.EligibleArtists(ctx, excluded, p.filter)
		if err != nil {
			return domain.Candidate{}, err
		}
		for _, artist := range artists {
			if !spec.follows(artist.Name, previous) {
				excluded = append(excluded, artist.ID)
			}
		}
		return packs.Pick(ctx, excluded, p.filter)
	}

	tracks := make([]store.AudioTrack, 0, len(p.audio))
	for _, track := range p.audio {
		name := track.ArtistName
		if spec.answer == "song.name" {
			name = track.TrackName
		}
		if !slices.Contains(excluded, track.ArtistID) && spec.follows(name, previous) {
			tracks = append(tracks, track)
		}
	}
	if lookahead > 0 && spec.answer == "artist.name" {
		tracks = p.withSequenceLookahead(ctx, spec, excluded, previous, lookahead, tracks)
	}
	if err := ctx.Err(); err != nil {
		return domain.Candidate{}, err
	}
	return packs.PickAudio(ctx, tracks, excluded, p.filter)
}

func (p questionPool) withSequenceLookahead(ctx context.Context, spec questionConfig, excluded []uuid.UUID, previous string, left int, tracks []store.AudioTrack) []store.AudioTrack {
	kind := spec.roundType()
	if (spec.snake && (spec.stairs || spec.alphabet)) || (spec.stairs && spec.alphabet) {
		return tracks
	}
	normalize := sequenceName
	if spec.snake {
		normalize = cityName
	}
	items := make(map[uuid.UUID]sequenceArtist)
	for _, track := range p.audio {
		if _, ok := items[track.ArtistID]; !ok && !slices.Contains(excluded, track.ArtistID) {
			items[track.ArtistID] = normalize(domain.Artist{ID: track.ArtistID, Name: track.ArtistName})
		}
	}
	matches := sequenceChoices(ctx, kind, items, normalize(domain.Artist{Name: previous}), left)
	return slices.DeleteFunc(tracks, func(track store.AudioTrack) bool { return !matches(items[track.ArtistID]) })
}

func (c questionConfig) follows(next, previous string) bool {
	if c.snake {
		next, prev := cityName(domain.Artist{Name: next}), cityName(domain.Artist{Name: previous})
		if next.first == 0 || (previous != "" && next.first != prev.last) {
			return false
		}
	}
	nextName, prevName := sequenceName(domain.Artist{Name: next}), sequenceName(domain.Artist{Name: previous})
	return (!c.stairs || nextName.length > prevName.length) &&
		(!c.alphabet || nextName.first > prevName.first)
}

func (c questionConfig) materialKind() string {
	switch c.ask {
	case "album.cover":
		return "artist_by_cover"
	case "album.list":
		return "artist_by_albums"
	case "artist_photo":
		return "artist_by_logo"
	default:
		if c.answer == "song.name" && c.tip == "answer_vowels" {
			return "track_vowels"
		}
		return "artist_by_track"
	}
}

func (c questionConfig) roundType() string {
	switch {
	case c.snake:
		return "artist_cities"
	case c.stairs:
		return "artist_growth"
	case c.alphabet:
		return "artist_alphabet"
	case c.ask == "song" && c.answer == "artist.name" && c.tip == "first_letter":
		return "artist_initial"
	case c.answer == "song.name" && c.tip != "answer_vowels":
		return "custom"
	default:
		return c.materialKind()
	}
}

func (c questionConfig) makeQuestion(candidate domain.Candidate) (domain.Question, error) {
	kind := c.materialKind()
	if cleanQuestionName(candidate.Artist.Name) == "" ||
		(c.answer == "song.name" && cleanQuestionName(candidate.Track.Name) == "") {
		return domain.Question{}, domain.ErrNotFound
	}
	q, err := makeTimedQuestion(kind, candidate, c.guess)
	if err != nil {
		return q, err
	}
	q.Kind, q.AnswerType, q.HintType = kind, "artist", c.tip
	q.GuessSeconds, q.LastSeconds = c.guess, c.last
	if c.answer == "song.name" {
		q.AnswerType, q.Answer = "track", cleanQuestionName(candidate.Track.Name)
		q.PrimaryText = "Назовите трек"
	}
	if c.prompt != "" {
		q.PrimaryText = c.prompt
	}
	if kind != "artist_by_albums" {
		q.SecondaryText = ""
	}
	switch c.tip {
	case "first_letter":
		q.HintText = initialHint(q.Answer)
	case "answer_vowels":
		q.HintText = vowelHint(q.Answer)
	}
	return q, nil
}
