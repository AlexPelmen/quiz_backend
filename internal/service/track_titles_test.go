package service

import (
	"slices"
	"testing"

	"devkeeper.com/quiz/internal/source"
)

func TestUniqueTrackTitles(t *testing.T) {
	tracks := []source.Song{{Title: "TrackName"}, {Title: "trackname (Right Version)"}, {Title: "TrackName (Extended version)"}, {Title: "TrackName (Life in Berlin 1945)"}, {Title: "Other (Live)"}, {Title: "Other"}}
	got := uniqueTrackTitles(tracks)
	if len(got) != 2 || got[0].Title != "TrackName" || got[1].Title != "Other (Live)" {
		t.Fatalf("unexpected tracks: %+v", got)
	}
	if trackTitleKey("A (live) B") != trackTitleKey("a b") {
		t.Fatal("parenthesized part was not removed")
	}
}

func TestCatalogTitleAndReleaseFields(t *testing.T) {
	title := analyzeCatalogTitle(`La Bebe (Live in Mexico) (Remix) (feat. Liro Shaq и Secreto "El Famoso Biberon")`)
	if !title.excluded || !title.live || !slices.Equal(title.featured, []string{`Liro Shaq и Secreto "El Famoso Biberon"`}) {
		t.Fatalf("пометки во всех скобках: %+v", title)
	}
	if title := analyzeCatalogTitle("Remix (delivery) (remixed)"); title.excluded || title.live {
		t.Fatalf("совпали части слов или текст вне скобок: %+v", title)
	}
	for _, term := range []string{"Tribute", "микс", "ремикс", "Mashup", "мэшап", "Karaoke", "караоке", "Sped  Up", "Slowed"} {
		if !analyzeCatalogTitle("Запись (" + term + ")").excluded {
			t.Errorf("пропущена пометка %q", term)
		}
	}
	id, otherID := "release-id", "other-id"
	tracks := []source.Song{{Album: &source.Album{YTMusicID: &id, Name: "Same name"}}, {Album: &source.Album{Name: "Same name"}}}
	if !fillTrackReleases(tracks, []source.Album{{YTMusicID: &otherID, Name: "Same name"}}) {
		t.Fatal("совпадение имени не заменяет ID")
	}
	if fillTrackReleases(tracks, []source.Album{{YTMusicID: &id, Name: "Correct release", ReleaseDate: "1998"}}) ||
		tracks[0].AlbumName == nil || *tracks[0].AlbumName != "Correct release" ||
		tracks[0].ReleaseYear == nil || *tracks[0].ReleaseYear != 1998 || tracks[1].AlbumName != nil {
		t.Fatalf("метаданные релизов: %+v", tracks)
	}
}

func TestYouTubeReleaseLookupReadsAtMostThreePages(t *testing.T) {
	second, third, missing := "second", "third", "fourth"
	tracks := []source.Song{
		{Album: &source.Album{YTMusicID: &second}},
		{Album: &source.Album{YTMusicID: &third}},
		{Album: &source.Album{YTMusicID: &missing}},
	}
	pages := []source.Catalog{
		{Albums: []source.Album{{YTMusicID: &second, Name: "Second", ReleaseDate: "2002"}}, AlbumContinuation: "page3"},
		{Albums: []source.Album{{YTMusicID: &third, Name: "Third", ReleaseDate: "2003"}}, AlbumContinuation: "page4"},
	}
	wantCursor := "page2"
	albums, ok, err := readYTReleasePages(tracks, []source.Album{{Name: "Top ranked"}}, wantCursor, 0,
		func(page int, cursor string) (source.Catalog, bool, error) {
			if len(pages) == 0 || page != 4-len(pages) || cursor != wantCursor {
				t.Fatalf("неожиданная страница %d", page)
			}
			next := pages[0]
			pages, wantCursor = pages[1:], next.AlbumContinuation
			return next, true, nil
		})
	if !ok || err != nil || len(pages) != 0 || len(albums) != 3 ||
		tracks[0].ReleaseYear == nil || *tracks[0].ReleaseYear != 2002 ||
		tracks[1].ReleaseYear == nil || *tracks[1].ReleaseYear != 2003 || tracks[2].AlbumName != nil {
		t.Fatalf("альбомы %d, треки %+v, ошибка %v", len(albums), tracks, err)
	}
	selected := pickStudioAlbums(albums, nil, 1)
	if len(selected) != 1 || selected[0].Name != "Top ranked" {
		t.Fatalf("изменился лимит сохранения альбомов: %+v", selected)
	}
}

func TestYouTubeTrackFiltersApplyBeforePopularityAndDuplicates(t *testing.T) {
	p := providerParser{}
	plays := int64(12)
	songs := []source.Song{
		{Title: "Tune (Remix) (feat. Guest)"},
		{Title: "Tune", YtPlays: &plays},
	}

	selected, ranked, err := p.selectYouTubeTracks(t.Context(), songs, "")
	if err != nil || !ranked || len(selected) != 1 || selected[0].Title != "Tune" {
		t.Fatalf("выбор после фильтрации: %+v, ranked=%t, %v", selected, ranked, err)
	}
}
