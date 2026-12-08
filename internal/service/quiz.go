package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/store"
)

// PackForm задаёт параметры нового пакета или его описания.
type PackForm struct {
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Tags          []string          `json:"tags"`
	ArtistTag     string            `json:"artist_tag"`
	Difficulty    string            `json:"difficulty"`
	RoundTypes    []string          `json:"round_types,omitempty"`
	QuestionCount *int              `json:"question_count,omitempty"`
	Desc          string            `json:"desc,omitempty"`
	Defaults      QuestionSettings  `json:"defaults,omitzero"`
	Shuffling     string            `json:"shuffling,omitempty"`
	Maps          []QuestionVariant `json:"maps,omitzero"`
	Rounds        []RoundSettings   `json:"rounds,omitzero"`
	Selections    []QuizSelection   `json:"selections,omitempty"`
	ChooseTags    bool              `json:"choose_tags_on_launch,omitempty"`
}

// Generate собирает полные раунды; не обращается к внешним источникам.
func (a *App) Generate(ctx context.Context, f PackForm, cover io.Reader) (domain.QuizPack, error) {
	p := domain.QuizPack{
		ID: uuid.New(), Name: strings.TrimSpace(f.Name), Description: f.Description,
		Tags: f.Tags, Difficulty: f.Difficulty,
	}
	if p.Description == "" {
		p.Description = f.Desc
	}

	if p.Tags == nil {
		p.Tags = []string{}
	}

	if err := validateCatalogName(p.Name); err != nil {
		return p, err
	}

	switch p.Difficulty {
	case "":
		p.Difficulty = "medium"
	case "easy", "medium", "hard":
	default:
		return p, fmt.Errorf("%w: неизвестная сложность", domain.ErrInvalid)
	}

	questionCount := 100
	var configured []roundConfig
	if f.Rounds != nil {
		var err error
		configured, err = f.configuredRounds(p.Difficulty)
		if err != nil {
			return p, err
		}
	} else {
		if err := validatePackRounds(f.RoundTypes); err != nil {
			return p, err
		}
		if f.QuestionCount != nil {
			questionCount = *f.QuestionCount
		}
		if questionCount < 10 || questionCount > 100 || questionCount%roundSize != 0 {
			return p, fmt.Errorf("%w: количество вопросов должно быть от 10 до 100 и кратно 10", domain.ErrInvalid)
		}
	}

	settings, err := a.Settings(ctx)
	if err != nil {
		return p, err
	}

	var image domain.Download

	if cover != nil {
		image, err = a.stageMediaUpload(ctx, settings, mediaUpload{resource: "quiz-packs", body: cover})
		if err != nil {
			return p, err
		}

		p.CoverDownloadID = &image.ID
	}

	kinds := f.RoundTypes
	if kinds == nil {
		kinds = settings.RoundTypes
	}

	err = a.uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		if configured != nil {
			if err := buildConfiguredPack(ctx, tx, &p, configured, f.ArtistTag, settings); err != nil {
				return err
			}
		} else if err := buildPack(ctx, tx, &p, packRounds{kinds: kinds, tag: f.ArtistTag, count: questionCount / roundSize, settings: settings}); err != nil {
			return err
		}

		if cover != nil {
			if _, err := tx.Downloads.SaveUpload(ctx, image); err != nil {
				return err
			}
		}

		return tx.Packs.Create(ctx, p)
	})
	if err != nil {
		if cover != nil {
			a.cleanupUpload(ctx, image)
		}

		return p, err
	}

	return a.uow.Packs.Get(ctx, p.ID)
}

func validatePackRounds(kinds []string) error {
	if kinds != nil && len(kinds) == 0 {
		return fmt.Errorf("%w: выберите хотя бы один тип раунда", domain.ErrInvalid)
	}

	seen := map[string]bool{}
	for _, kind := range kinds {
		if !domain.RoundTypeValid(kind) || seen[kind] {
			return fmt.Errorf("%w: неизвестный или повторный тип раунда %q", domain.ErrInvalid, kind)
		}

		seen[kind] = true
	}

	return nil
}

type packRounds struct {
	kinds    []string
	tag      string
	count    int
	settings domain.Settings
}

func buildPack(ctx context.Context, tx *store.UnitOfWork, p *domain.QuizPack, input packRounds) error {
	used := []uuid.UUID{}
	var audio []store.AudioTrack
	for _, kind := range selectRoundTypes(input.kinds, input.count) {
		if audio == nil && (store.PickFilter{Kind: kind}).UsesAudio() {
			var err error
			audio, err = tx.Packs.AudioTracks(ctx, input.tag)
			if err != nil {
				return err
			}
		}

		round, err := buildRound(ctx, tx, roundInput{
			Kind: kind, Tag: input.tag, Used: used, Pack: *p, Settings: input.settings, Audio: audio,
		})
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: недостаточно исполнителей для раунда %s", domain.ErrInsufficient, kind)
		}
		if err != nil {
			return err
		}
		p.Rounds = append(p.Rounds, round)
		for _, q := range round.Questions {
			used = append(used, q.ArtistID)
		}
	}

	return nil
}

// selectRoundTypes перемешивает типы в каждом цикле, прежде чем повторять их.
func selectRoundTypes(kinds []string, count int) []string {
	unique := make([]string, 0, len(kinds))
	seen := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		if !seen[kind] {
			seen[kind] = true
			unique = append(unique, kind)
		}
	}
	if len(unique) == 0 {
		return nil
	}
	result := make([]string, 0, count)
	for len(result) < count {
		cycle := slices.Clone(unique)
		rand.Shuffle(len(cycle), func(i, j int) { cycle[i], cycle[j] = cycle[j], cycle[i] })
		result = append(result, cycle[:min(len(cycle), count-len(result))]...)
	}
	return result
}

type roundInput struct {
	Kind     string
	Tag      string
	Used     []uuid.UUID
	Pack     domain.QuizPack
	Settings domain.Settings
	Audio    []store.AudioTrack
}

func (in roundInput) pickFilter() store.PickFilter {
	center := 0.35

	switch in.Pack.Difficulty {
	case "easy":
		center = 0
	case "hard":
		center = 0.8
	}

	return store.PickFilter{
		Kind: in.Kind, Tag: in.Tag, Center: center, CenterSet: true,
		GuessRateEnabled: in.Settings.QuizGuessRateEnabled, AskedThreshold: in.Settings.QuizGuessRateAskedThreshold,
	}
}

func buildRound(ctx context.Context, tx *store.UnitOfWork, in roundInput) (domain.QuizRound, error) {
	r := domain.QuizRound{ID: uuid.New(), PackID: in.Pack.ID, Number: len(in.Pack.Rounds) + 1, Type: in.Kind}

	switch in.Kind {
	case "artist_cities", "artist_growth", "artist_alphabet":
		return buildSequenceRound(ctx, tx.Packs, in, r)
	}

	filter := in.pickFilter()
	used := append([]uuid.UUID{}, in.Used...)

	for i := range roundSize {
		var c domain.Candidate
		var err error
		if filter.UsesAudio() {
			c, err = tx.Packs.PickAudio(ctx, in.Audio, used, filter)
		} else {
			c, err = tx.Packs.Pick(ctx, used, filter)
		}
		if err != nil {
			return r, err
		}

		q, err := makeQuestion(in.Kind, c)
		if err != nil {
			return r, err
		}

		appendQuestion(&r, q, i)

		used = append(used, c.Artist.ID)
	}

	return r, nil
}

func appendQuestion(round *domain.QuizRound, q domain.Question, index int) {
	q.ID, q.RoundID, q.Number = uuid.New(), round.ID, (round.Number-1)*roundSize+index+1
	round.Questions = append(round.Questions, q)
}

type roundBuilder func(domain.Candidate) domain.Question

var roundBuilders = map[string]roundBuilder{
	"artist_by_track":  artistByTrack,
	"artist_by_cover":  artistByCover,
	"track_vowels":     trackVowels,
	"artist_by_logo":   artistByLogo,
	"artist_initial":   artistInitial,
	"artist_by_albums": artistByAlbums,
	"artist_cities":    artistByTrack,
	"artist_growth":    artistByTrack,
	"artist_alphabet":  artistByTrack,
}

func makeQuestion(kind string, c domain.Candidate) (domain.Question, error) {
	return makeTimedQuestion(kind, c, 30)
}

func makeTimedQuestion(kind string, c domain.Candidate, seconds int) (domain.Question, error) {
	builder, ok := roundBuilders[kind]
	if !ok {
		return domain.Question{}, fmt.Errorf("%w: неизвестный раунд", domain.ErrInvalid)
	}
	c.Artist.Name = cleanQuestionName(c.Artist.Name)
	c.Track.Name = cleanQuestionName(c.Track.Name)
	c.Album.Name = cleanQuestionName(c.Album.Name)
	if c.Artist.Name == "" || (kind == "track_vowels" && c.Track.Name == "") {
		return domain.Question{}, fmt.Errorf("%w: название после удаления скобок пустое", domain.ErrInvalid)
	}
	cleanAlbums := make([]string, 0, len(c.AlbumNames))
	albumRefs := make([]uuid.UUID, 0, len(c.AlbumIDs))
	albumPlays := make([]materialPlay, 0, len(c.AlbumNames))

	for i, name := range c.AlbumNames {
		name = cleanQuestionName(name)
		if name != "" && !slices.Contains(cleanAlbums, name) {
			cleanAlbums = append(cleanAlbums, name)
			metric := materialPlay{Kind: "album", Name: name}
			if i < len(c.AlbumPlays) {
				metric.YtPlays = c.AlbumPlays[i]
			}
			albumPlays = append(albumPlays, metric)

			if i < len(c.AlbumIDs) {
				albumRefs = append(albumRefs, c.AlbumIDs[i])
			}
		}
	}
	c.AlbumNames = cleanAlbums
	if kind == "artist_by_albums" && len(c.AlbumNames) == 0 {
		return domain.Question{}, fmt.Errorf("%w: нет названий альбомов после удаления скобок", domain.ErrInvalid)
	}

	q := builder(c)
	q.ArtistID = c.Artist.ID
	q.AnswerInfo = map[string]any{"artist": c.Artist.Name, "track": c.Track.Name, "album": c.Album.Name}
	switch kind {
	case "artist_by_albums":
		q.AnswerInfo["material_plays"] = albumPlays
	case "artist_by_cover":
		q.AnswerInfo["material_plays"] = []materialPlay{{Kind: "album", Name: c.Album.Name, YtPlays: c.Album.YtPlays}}
	case "artist_by_logo":
		q.AnswerInfo["material_plays"] = []materialPlay{{Kind: "artist", Name: c.Artist.Name, YtPlays: c.Artist.YtPlays}}
	default:
		q.AnswerInfo["material_plays"] = []materialPlay{{Kind: "track", Name: c.Track.Name, YtPlays: c.Track.YtPlays}}
	}

	if kind == "artist_by_cover" {
		q.AlbumID = &c.Album.ID
	}

	if kind == "artist_by_albums" {
		q.AlbumRefs = albumRefs
	}

	if kind == "artist_by_cover" || kind == "artist_by_logo" || kind == "artist_by_albums" {
		return q, nil
	}

	if c.Sound == nil {
		return q, domain.ErrNotFound
	}

	duration, ok := c.Sound.Meta["duration_seconds"].(float64)
	if !ok || duration <= 0 || math.IsInf(duration, 0) || math.IsNaN(duration) {
		return q, fmt.Errorf("%w: неизвестна длительность MP3", domain.ErrInvalid)
	}

	start, finish := clipBounds(duration, rand.Float64(), float64(seconds))
	q.TrackID = &c.Track.ID

	if c.Album.ID != uuid.Nil {
		q.AlbumRefs = []uuid.UUID{c.Album.ID}
	}
	q.SoundDownloadID, q.TrackStartSec, q.TrackFinishSec = &c.Sound.ID, &start, &finish

	return q, nil
}

type materialPlay struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	YtPlays *int64 `json:"yt_plays"`
}

func artistByAlbums(c domain.Candidate) domain.Question {
	return domain.Question{
		PrimaryText:   "Назовите исполнителя по альбомам",
		SecondaryText: strings.Join(c.AlbumNames, "\n"),
		Answer:        c.Artist.Name,
	}
}

// ClipBounds возвращает целую короткую запись или случайный интервал ровно 30 секунд.
func ClipBounds(duration, random float64) (float64, float64) {
	return clipBounds(duration, random, 30)
}

func clipBounds(duration, random, limit float64) (float64, float64) {
	if duration <= limit {
		return 0, duration
	}

	start := math.Floor(random * (duration - limit))

	return start, start + limit
}

func artistByTrack(c domain.Candidate) domain.Question {
	return domain.Question{PrimaryText: "Назовите исполнителя", Answer: c.Artist.Name}
}

func artistByCover(c domain.Candidate) domain.Question {
	return domain.Question{
		PrimaryText: "Назовите исполнителя по обложке альбома",
		Answer:      c.Artist.Name,
	}
}

func trackVowels(c domain.Candidate) domain.Question {
	return domain.Question{PrimaryText: "Назовите трек", SecondaryText: vowelHint(c.Track.Name), Answer: c.Track.Name}
}

var parenthetical = regexp.MustCompile(`\([^()]*\)`)

func cleanQuestionName(name string) string {
	for parenthetical.MatchString(name) {
		name = parenthetical.ReplaceAllString(name, "")
	}
	return strings.Join(strings.Fields(name), " ")
}

func vowelHint(name string) string {
	name = cleanQuestionName(name)
	hint := strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if r == '_' || (unicode.IsLetter(r) && !strings.ContainsRune("аеёиоуыэюяaeiouy", r)) {
			return -1
		}

		return r
	}, name)

	return strings.Join(strings.Fields(hint), " ")
}

func artistByLogo(c domain.Candidate) domain.Question {
	return domain.Question{
		PrimaryText: "Назовите исполнителя по изображению",
		Answer:      c.Artist.Name, ImageDownloadID: c.Artist.LogoDownloadID,
	}
}

func artistInitial(c domain.Candidate) domain.Question {
	return domain.Question{
		PrimaryText: "Назовите исполнителя", SecondaryText: initialHint(c.Artist.Name), Answer: c.Artist.Name,
	}
}

// PackPatch задаёт частичное изменение оформления пакета.
type PackPatch struct {
	Name        *string   `json:"name"`
	Description *string   `json:"description"`
	Tags        *[]string `json:"tags"`
	RemoveCover bool      `json:"remove_cover"`
}

// PatchPack сохраняет вопросы и выбранные интервалы при изменении оформления пакета.
func (a *App) PatchPack(ctx context.Context, id uuid.UUID, f PackPatch, cover io.Reader) (domain.QuizPack, error) {
	var (
		p     domain.QuizPack
		image domain.Download
	)

	if cover != nil {
		if f.RemoveCover {
			return p, fmt.Errorf("%w: выберите замену или удаление обложки", domain.ErrInvalid)
		}

		settings, err := a.Settings(ctx)
		if err != nil {
			return p, err
		}

		image, err = a.stageMediaUpload(ctx, settings, mediaUpload{resource: "quiz-packs", body: cover})
		if err != nil {
			return p, err
		}
	}

	err := a.uow.Transaction(ctx, func(tx *store.UnitOfWork) error {
		var err error

		p, err = tx.Packs.Get(ctx, id)
		if err != nil {
			return err
		}

		if f.Name != nil {
			p.Name = strings.TrimSpace(*f.Name)
		}

		if f.Description != nil {
			p.Description = *f.Description
		}

		if f.Tags != nil {
			p.Tags = *f.Tags
		}

		if err := validateCatalogName(p.Name); err != nil {
			return err
		}

		if cover != nil {
			if _, err := tx.Downloads.SaveUpload(ctx, image); err != nil {
				return err
			}

			p.CoverDownloadID = &image.ID
		} else if f.RemoveCover {
			p.CoverDownloadID = nil
		}
		return tx.Packs.Update(ctx, p)
	})
	if err != nil {
		if cover != nil {
			a.cleanupUpload(ctx, image)
		}
		return p, err
	}

	return a.uow.Packs.Get(ctx, id)
}
