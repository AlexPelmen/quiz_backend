package service

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/source"
	"devkeeper.com/quiz/internal/store"
)

var (
	excludedTitleWords = regexp.MustCompile(`(?i)(^|[^\pL\pN_])(mix|remix|трибьют|tribute|микс|ремикс|mashup|мэшап|karaoke|караоке|sped up|slowed)([^\pL\pN_]|$)`)
	liveTitleWord      = regexp.MustCompile(`(?i)(^|[^\pL\pN_])live([^\pL\pN_]|$)`)
	featuredPrefix     = regexp.MustCompile(`(?i)^feat\.\s*`)
	creditSeparator    = regexp.MustCompile(`(?i)\s*,\s*|\s+и\s+`)
	ytArtistID         = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
)

type catalogTitle struct {
	excluded bool
	live     bool
	featured []string
}

func analyzeCatalogTitle(title string) catalogTitle {
	var result catalogTitle
	var starts []int
	for i, char := range title {
		if char == '(' {
			starts = append(starts, i+1)
		} else if char == ')' && len(starts) > 0 {
			start := starts[len(starts)-1]
			starts = starts[:len(starts)-1]
			group := strings.TrimSpace(title[start:i])
			words := strings.Join(strings.Fields(group), " ")
			result.excluded = result.excluded || excludedTitleWords.MatchString(words)
			result.live = result.live || liveTitleWord.MatchString(words)
			if prefix := featuredPrefix.FindStringIndex(group); prefix != nil {
				result.featured = append(result.featured, group[prefix[1]:])
			}
		}
	}
	return result
}

func knownCredit(ctx context.Context, tx *store.UnitOfWork, name string, credits []source.Credit) (bool, error) {
	if slices.ContainsFunc(credits, func(credit source.Credit) bool { return sameTitle(credit.Name, name) }) {
		return true, nil
	}
	_, err := tx.Artists.FindIdentity(ctx, nil, name)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func featuredArtists(ctx context.Context, tx *store.UnitOfWork, featured string, credits []source.Credit) ([]source.Credit, error) {
	var result []source.Credit
	for group := strings.TrimSpace(featured); group != ""; {
		separators := creditSeparator.FindAllStringIndex(group, -1)
		end, next := len(group), len(group)
		for i := len(separators); i > 0; i-- {
			known, err := knownCredit(ctx, tx, strings.TrimSpace(group[:end]), credits)
			if err != nil {
				return nil, err
			}
			if known {
				break
			}
			end, next = separators[i-1][0], separators[i-1][1]
		}
		result = append(result, source.Credit{Name: strings.TrimSpace(group[:end])})
		group = strings.TrimSpace(group[next:])
	}
	return result, nil
}

func (p *providerParser) linkCredits(ctx context.Context, tx *store.UnitOfWork, owner domain.Artist,
	credits []source.Credit, link func(context.Context, uuid.UUID, uuid.UUID) error, id uuid.UUID, titles ...string,
) error {
	list := slices.Clone(credits)
	for _, title := range titles {
		for _, featured := range analyzeCatalogTitle(title).featured {
			names, err := featuredArtists(ctx, tx, featured, credits)
			if err != nil {
				return err
			}
			list = append(list, names...)
		}
	}

	for _, credit := range list {
		name := strings.TrimSpace(credit.Name)
		if validateCatalogName(name) != nil || strings.ContainsRune(name, 0) {
			continue
		}
		ytID := credit.YTMusicID
		if ytID != nil && !ytArtistID.MatchString(*ytID) {
			ytID = nil
		}
		if owner.YTMusicID != nil && ytID != nil && *owner.YTMusicID == *ytID ||
			(owner.YTMusicID == nil || ytID == nil) && sameTitle(owner.Name, name) {
			continue
		}
		if ytID == nil && slices.ContainsFunc(credits, func(candidate source.Credit) bool {
			return candidate.YTMusicID != nil && ytArtistID.MatchString(*candidate.YTMusicID) && sameTitle(candidate.Name, name)
		}) {
			continue
		}

		blocked, err := tx.IsBlacklisted(ctx, domain.BlacklistEntry{Resource: "artists", Name: name, YTMusicID: ytID})
		if err != nil {
			return err
		}
		if blocked {
			continue
		}

		artist, err := tx.Artists.FindOrCreateCredit(ctx, name, ytID)
		if errors.Is(err, domain.ErrConflict) {
			p.event(ctx, "Соавтор · "+name, err.Error())
			continue
		}
		if err != nil {
			return err
		}
		if artist.ID != owner.ID {
			if err = link(ctx, id, artist.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// trackTitleKey removes balanced parenthesized parts for duplicate detection.
func trackTitleKey(title string) string {
	var result strings.Builder
	var group strings.Builder
	depth := 0
	for _, r := range title {
		switch r {
		case '(':
			group.WriteRune(r)
			depth++
		case ')':
			if depth > 0 {
				depth--
				group.WriteRune(r)
				if depth == 0 {
					group.Reset()
				}
			} else {
				result.WriteRune(r)
			}
		default:
			if depth == 0 {
				result.WriteRune(unicode.ToLower(r))
			} else {
				group.WriteRune(unicode.ToLower(r))
			}
		}
	}
	result.WriteString(group.String())
	return strings.Join(strings.Fields(result.String()), " ")
}

func uniqueTrackTitles(tracks []source.Song) []source.Song {
	seen := make(map[string]bool)
	result := make([]source.Song, 0, len(tracks))
	for _, track := range tracks {
		key := trackTitleKey(track.Title)
		if key != "" && seen[key] {
			continue
		}
		if key != "" {
			seen[key] = true
		}
		result = append(result, track)
	}
	return result
}
