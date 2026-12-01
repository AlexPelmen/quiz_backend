import json
import re
import sys
import time
import unicodedata
from decimal import Decimal

from ytmusicapi import YTMusic
from ytmusicapi.exceptions import YTMusicUserError


def retry(call, *args, **kwargs):
    for delay in (1, 2, 3):
        try:
            return call(*args, **kwargs)
        except YTMusicUserError:
            raise
        except Exception:
            time.sleep(delay)
    return call(*args, **kwargs)


def normalized(text):
    return " ".join(unicodedata.normalize("NFKC", text).casefold().split())


def count(value):
    if value is None:
        return None
    match = re.fullmatch(r"([0-9]+(?:\.[0-9]+)?)\s*([KMB])?(?:\s+(?:plays?|views?|subscribers?|monthly listeners?))?",
                         str(value).replace(",", "").strip(), re.IGNORECASE)
    if not match:
        return None
    scale = {"": 1, "K": 1000, "M": 1000000, "B": 1000000000}
    number = int(Decimal(match[1]) * scale[(match[2] or "").upper()])
    return number if number <= 2**63 - 1 else None


def monthly_listeners(artist):
    monthly = count(artist.get("monthlyListeners"))
    if monthly is None:
        monthly = count(artist.get("monthlyListenerCount"))
    subscribers = count(artist.get("subscribers"))
    return monthly if monthly is not None else (subscribers * 2 if subscribers is not None and subscribers <= (2**63 - 1) // 2 else None)


def thumbnail(row):
    images = row.get("thumbnails") or row.get("thumbnail") or []
    return max(images, key=lambda image: image.get("width") or 0, default={}).get("url", "")


def duration(row):
    seconds = count(row.get("duration_seconds") or row.get("lengthSeconds"))
    if seconds:
        return seconds
    text = str(row.get("duration") or "")
    if re.fullmatch(r"\d+(?::\d{1,2}){1,2}", text):
        seconds = 0
        for part in text.split(":"):
            seconds = seconds * 60 + int(part)
        return seconds or None
    return None


def limit_for(subs):
    return 1 + sum((subs or 0) >= boundary for boundary in
                   (100_000, 300_000, 500_000, 1_000_000, 2_000_000, 5_000_000, 10_000_000))


def plays_for(row):
    for field in ("views", "viewCount", "playCount", "plays"):
        plays = count(row.get(field))
        if plays is not None:
            return plays
    return None


def fill_song(yt, track, warnings):
    video = track["yt_music_id"]
    if track.get("yt_plays") is not None and track.get("duration_seconds") is not None:
        return
    try:
        details = retry(yt.get_song, video).get("videoDetails") or {}
        if track.get("yt_plays") is None:
            track["yt_plays"] = plays_for(details)
        if track.get("duration_seconds") is None:
            track["duration_seconds"] = duration(details)
    except Exception as exc:
        warnings.append(f"YouTube Music song {video}: {type(exc).__name__}")


def album_name(row):
    album = row.get("album")
    if isinstance(album, dict):
        return album.get("name") or ""
    return album or ""


def resolve_songs(yt, lookup):
    catalog = {"tracks": [], "warnings": []}
    artist_name = lookup["name"]
    for track in lookup["tracks"]:
        try:
            if not track.get("yt_music_id"):
                query = f'{artist_name} {track["title"]}'
                rows = retry(yt.search, query, filter="songs", limit=8)
                matches = {}
                for row in rows:
                    if not row.get("videoId") or normalized(row.get("title") or "") != normalized(track["title"]):
                        continue
                    if not any(normalized(a.get("name") or "") == normalized(artist_name)
                               or lookup.get("artist_id") and a.get("id") == lookup["artist_id"]
                               for a in (row.get("artists") or [])):
                        continue
                    expected = track.get("duration_seconds")
                    actual = duration(row)
                    if expected and actual and abs(expected - actual) > 1:
                        continue
                    matches[row["videoId"]] = row
                if len(matches) > 1 and album_name(track):
                    album = normalized(album_name(track))
                    matches = {video: row for video, row in matches.items()
                               if normalized(album_name(row)) == album}
                if len(matches) != 1:
                    catalog["warnings"].append(f'YouTube Music: no unique match for {track["title"]}')
                    continue
                video, row = next(iter(matches.items()))
                track["yt_music_id"] = video
                if track.get("yt_plays") is None:
                    track["yt_plays"] = plays_for(row)
                if track.get("duration_seconds") is None:
                    track["duration_seconds"] = duration(row)
            fill_song(yt, track, catalog["warnings"])
            catalog["tracks"].append(track)
        except Exception as exc:
            catalog["warnings"].append(f'YouTube Music search {track["title"]}: {type(exc).__name__}')
    return catalog


def load_album_plays(yt, lookup):
    catalog = {"albums": [], "warnings": []}
    top_songs = {song["yt_music_id"]: song.get("yt_plays") for song in lookup.get("top_songs") or []}
    playlist = lookup.get("top_songs_playlist")
    for album in lookup["albums"]:
        album_id = album["yt_music_id"]
        try:
            tracks = retry(yt.get_album, album_id).get("tracks") or []
            counts = [plays for track in tracks if (plays := plays_for(track)) is not None]
            if counts:
                catalog["albums"].append({"yt_music_id": album_id, "yt_plays": max(counts)})
                continue

            videos = {track.get("videoId") for track in tracks if track.get("videoId")}
            video = next((video for video in top_songs if video in videos), None)
            if video is None and videos and playlist:
                try:
                    rows = retry(yt.get_playlist, playlist, limit=100).get("tracks") or []
                    for row in rows:
                        video_id = row.get("videoId")
                        if video_id and top_songs.get(video_id) is None:
                            top_songs[video_id] = plays_for(row)
                except Exception as exc:
                    catalog["warnings"].append(f"YouTube Music top songs: {type(exc).__name__}")
                playlist = None
                video = next((video for video in top_songs if video in videos), None)

            plays = top_songs.get(video)
            if video and plays is None:
                details = retry(yt.get_song, video).get("videoDetails") or {}
                plays = plays_for(details)
                top_songs[video] = plays
            if plays is None:
                reason = "play count unavailable" if video else "no album track in the artist's top songs"
                catalog["warnings"].append(f"YouTube Music album {album_id}: {reason}")
            else:
                catalog["albums"].append({"yt_music_id": album_id, "yt_plays": plays})
        except Exception as exc:
            catalog["warnings"].append(f"YouTube Music album {album_id}: {type(exc).__name__}")
    return catalog


def load_catalog(yt, lookup):
    name = lookup["name"]
    artist_id = lookup.get("artist_id")
    artist = None
    if not artist_id:
        rows = retry(yt.search, name, filter="artists")
        if not rows or not rows[0].get("browseId"):
            raise ValueError("artist not found")
        artist_id = rows[0]["browseId"]
    if artist is None:
        artist = retry(yt.get_artist, artist_id)
    subs = count(artist.get("subscribers"))
    plays = monthly_listeners(artist)
    catalog = {"yt_music_id": artist_id, "name": artist.get("name") or name, "logo_url": thumbnail(artist),
               "yt_subs": subs, "yt_plays": plays, "albums": [], "tracks": [], "warnings": []}

    songs = artist.get("songs") or {}
    rows = songs.get("results") or []
    playlist = (songs.get("browseId") or "").removeprefix("VL")
    selected = set()
    known_subs = lookup.get("yt_subs")
    use_subs = known_subs if lookup.get("keep_subs") or subs is None else subs
    limit = limit_for(use_subs)
    if len({row.get("videoId") for row in rows if row.get("videoId") and row.get("title")}) < limit and playlist:
        try:
            extra = retry(yt.get_playlist, playlist, limit=limit).get("tracks") or []
            rows = rows + extra
        except Exception as exc:
            catalog["warnings"].append(f"YouTube Music top songs: {type(exc).__name__}")
    top_songs = {}
    for row in rows:
        if row.get("videoId"):
            top_songs.setdefault(row["videoId"], {"yt_music_id": row["videoId"], "yt_plays": plays_for(row)})
    catalog["top_songs"] = list(top_songs.values())
    catalog["top_songs_playlist"] = playlist
    cached = {row["yt_music_id"]: row for row in lookup.get("saved_tracks") or [] if row.get("yt_music_id")}
    for row in rows:
        video = row.get("videoId")
        title = row.get("title")
        if not video or not title or video in selected:
            continue
        selected.add(video)
        release = row.get("album") or {}
        track = {"yt_music_id": video, "title": title, "yt_plays": plays_for(row),
                 "duration_seconds": duration(row)}
        saved = cached.get(video, {})
        for field in ("yt_plays", "duration_seconds"):
            if saved.get(field) is not None:
                track[field] = saved[field]
        fill_song(yt, track, catalog["warnings"])
        if saved.get("yt_plays") is None:
            top_songs[video]["yt_plays"] = track["yt_plays"]
        if isinstance(release, dict) and release.get("name"):
            track["album"] = {"yt_music_id": release.get("id"), "name": release["name"]}
        elif isinstance(release, str) and release:
            track["album"] = {"name": release}
        catalog["tracks"].append(track)
        if len(selected) >= limit:
            break

    albums = artist.get("albums") or {}
    rows = albums.get("results") or []
    if albums.get("browseId") and albums.get("params"):
        try:
            rows = retry(yt.get_artist_albums, albums["browseId"], albums["params"], limit=20, order="Popularity")
            catalog["albums_ranked"] = True
        except Exception as exc:
            catalog["warnings"].append(f"YouTube Music top albums: {type(exc).__name__}")
    for row in rows[:20]:
        album_id = row.get("browseId")
        if album_id and row.get("title"):
            catalog["albums"].append({"yt_music_id": album_id, "name": row["title"], "type": row.get("type") or "",
                                      "cover_art_url": thumbnail(row), "release_date": str(row.get("year") or "")})
    return catalog


def remove_headerless_carousels(value):
    if isinstance(value, list):
        value[:] = [item for item in value if not (isinstance(item, dict)
                    and "musicCarouselShelfRenderer" in item
                    and "header" not in item["musicCarouselShelfRenderer"])]
        for item in value:
            remove_headerless_carousels(item)
    elif isinstance(value, dict):
        for item in value.values():
            remove_headerless_carousels(item)


def playlist_play_counts(value, result):
    if isinstance(value, list):
        for item in value:
            playlist_play_counts(item, result)
    elif isinstance(value, dict):
        row = value.get("musicResponsiveListItemRenderer")
        if isinstance(row, dict):
            video = (row.get("playlistItemData") or {}).get("videoId")
            for column in row.get("flexColumns") or []:
                runs = (column.get("musicResponsiveListItemFlexColumnRenderer") or {}).get("text", {}).get("runs") or []
                for run in runs:
                    text = run.get("text") or ""
                    if video and re.search(r"\bplays?\s*$", text, re.IGNORECASE):
                        value_count = count(text)
                        if value_count is not None:
                            result[video] = value_count
        for item in value.values():
            playlist_play_counts(item, result)


class MusicClient(YTMusic):
    def get_artist(self, channelId):
        self._artist_counts = {}
        self._reading_artist = True
        try:
            artist = super().get_artist(channelId)
        finally:
            self._reading_artist = False
        for track in (artist.get("songs") or {}).get("results") or []:
            video = track.get("videoId")
            if video in self._artist_counts:
                track["plays"] = self._artist_counts[video]
        return artist

    def get_playlist(self, playlistId, *args, **kwargs):
        self._playlist_counts = {}
        self._reading_playlist = True
        try:
            playlist = super().get_playlist(playlistId, *args, **kwargs)
        finally:
            self._reading_playlist = False
        for track in playlist.get("tracks") or []:
            video = track.get("videoId")
            if video in self._playlist_counts:
                track["plays"] = self._playlist_counts[video]
        return playlist

    def _send_request(self, endpoint, body, *args, **kwargs):
        response = super()._send_request(endpoint, body, *args, **kwargs)
        if getattr(self, "_reading_artist", False) and endpoint == "browse":
            # ytmusicapi 1.12.3 expects every artist carousel to have a header.
            remove_headerless_carousels(response)
            playlist_play_counts(response, self._artist_counts)
        if getattr(self, "_reading_playlist", False) and endpoint == "browse":
            playlist_play_counts(response, self._playlist_counts)
        return response


def music_client():
    from requests import Session

    class PacedSession(Session):
        next_request = 0.0

        def send(self, request, **kwargs):
            time.sleep(max(0, self.next_request - time.monotonic()))
            self.next_request = time.monotonic() + 1
            if kwargs.get("timeout") is None:
                kwargs["timeout"] = 10
            return super().send(request, **kwargs)

    return MusicClient(language="en", requests_session=PacedSession())


def parse_songs(rows):
    result = []
    for row in rows:
        video, title = row.get("videoId"), row.get("title")
        if not video or not title:
            continue
        song = {"yt_music_id": video, "title": title, "duration_seconds": duration(row),
                "yt_plays": plays_for(row), "artists": row.get("artists") or []}
        release = row.get("album")
        if isinstance(release, dict) and (release.get("name") or release.get("id")):
            song["album"] = {"yt_music_id": release.get("id"), "name": release.get("name") or ""}
        elif isinstance(release, str) and release:
            song["album"] = {"name": release}
        result.append(song)
    return result


def parse_albums(rows):
    return [{"yt_music_id": row["browseId"], "name": row["title"], "type": row.get("type") or "",
             "cover_art_url": thumbnail(row), "release_date": str(row.get("year") or ""),
             "artists": row.get("artists") or []}
            for row in rows if row.get("browseId") and row.get("title")]


def artist_album_page(yt, key, continuation=False):
    from ytmusicapi.continuations import get_continuation_contents, get_continuation_params, get_reloadable_continuation_params
    from ytmusicapi.navigation import (
        CAROUSEL_CONTENTS, CONTENT, GRID, GRID_ITEMS, HEADER_SIDE, MULTI_SELECT, SECTION, SECTION_LIST_CONTINUATION,
        SECTION_LIST_ITEM, SINGLE_COLUMN_TAB, TITLE_TEXT, nav,
    )
    from ytmusicapi.parsers.library import parse_albums as parse_rows

    browse_id, params, *cursor = key.split("\n", 2)
    body = {"browseId": browse_id, "params": params}
    ranked = False
    if continuation:
        response = yt._send_request("browse", body, cursor[0])
        grid = nav(response, ["continuationContents", "gridContinuation"], True)
        if grid is None:
            raise ValueError("страница продолжения дискографии недоступна")
        rows = get_continuation_contents(grid, parse_rows)
    else:
        response = yt._send_request("browse", body)
        sort_options = nav(response, SINGLE_COLUMN_TAB + SECTION + HEADER_SIDE +
                           ["endItems", 0, "musicSortFilterButtonRenderer", "menu", "musicMultiSelectMenuRenderer", "options"],
                           True) or []
        section = None
        for option in sort_options:
            if (nav(option, MULTI_SELECT + TITLE_TEXT, True) or "").lower() == "popularity":
                section = nav(option, [*MULTI_SELECT, "selectedCommand", "commandExecutorCommand", "commands", -1,
                                       "browseSectionListReloadEndpoint"], True)
                break
        if section:
            ranked = True
            query = get_reloadable_continuation_params({"continuations": [section["continuation"]]})
            response = yt._send_request("browse", body, query)
            results = nav(response, SECTION_LIST_CONTINUATION + CONTENT)
        else:
            results = nav(response, SINGLE_COLUMN_TAB + SECTION_LIST_ITEM)
        rows = parse_rows(nav(results, GRID_ITEMS, True) or nav(results, CAROUSEL_CONTENTS))
        grid = nav(results, GRID, True) or {}

    next_page = ""
    if grid.get("continuations"):
        next_page = f"{browse_id}\n{params}\n{get_continuation_params(grid)}"
    return {"albums": parse_albums(rows), "album_continuation": next_page, "albums_ranked": ranked}


def album_details(album, key):
    tracks = parse_songs(album.get("tracks") or [])
    plays = max((row["yt_plays"] for row in tracks if row["yt_plays"] is not None), default=None)
    return {"albums": [{"yt_music_id": key, "name": album.get("title") or "", "type": album.get("type") or "",
                        "release_date": str(album.get("year") or ""), "cover_art_url": thumbnail(album),
                        "artists": album.get("artists") or [], "yt_plays": plays}], "tracks": tracks}


def parse_request(yt, lookup):
    operation = lookup["operation"]
    key = lookup.get("key")
    name = lookup["name"]
    if operation == "resolve_artist_url":
        response = yt._send_request("navigation/resolve_url", {"url": key})
        browse = (response.get("endpoint") or {}).get("browseEndpoint") or {}
        config = (browse.get("browseEndpointContextSupportedConfigs") or {}).get("browseEndpointContextMusicConfig") or {}
        artist_id = browse.get("browseId") or ""
        if config.get("pageType") != "MUSIC_PAGE_TYPE_ARTIST" or not re.fullmatch(r"UC[\w-]{22}", artist_id):
            raise ValueError("URL does not resolve to an artist")
        return {"yt_music_id": artist_id}
    if operation == "search_artist":
        rows = yt.search(name, filter="artists")
        return {"yt_music_id": rows[0].get("browseId")} if rows else {}
    if operation == "artist":
        artist = yt.get_artist(key or lookup["artist_id"])
        albums, songs = artist.get("albums") or {}, artist.get("songs") or {}
        return {"name": artist.get("name") or name, "logo_url": thumbnail(artist),
                "yt_subs": count(artist.get("subscribers")),
                "yt_plays": monthly_listeners(artist),
                "album_browse_id": albums.get("browseId") or "", "album_params": albums.get("params") or "",
                "albums": parse_albums(albums.get("results") or []),
                "tracks": parse_songs(songs.get("results") or []),
                "top_songs_playlist": (songs.get("browseId") or "").removeprefix("VL")}
    if operation in ("albums_page", "albums_next"):
        return artist_album_page(yt, key, continuation=operation == "albums_next")
    if operation == "playlist":
        tracks = parse_songs((yt.get_playlist(key, limit=20).get("tracks") or [])[:20])
        tracks = list({track["yt_music_id"]: track for track in reversed(tracks)}.values())[::-1]
        return {"tracks": tracks}
    if operation == "album":
        return album_details(yt.get_album(key), key)
    if operation == "track_metadata":
        rows = yt.get_watch_playlist(videoId=key, limit=1).get("tracks") or []
        return {"tracks": parse_songs([row for row in rows if row.get("videoId") == key][:1])}
    if operation == "search_album":
        rows = yt.search(f'{name} {key}', filter="albums", limit=8)
        matches = {row["browseId"]: row for row in rows if row.get("browseId")
                   and normalized(row.get("title") or "") == normalized(key)
                   and any(normalized(a.get("name") or "") == normalized(name)
                           or lookup.get("artist_id") and a.get("id") == lookup["artist_id"]
                           for a in row.get("artists") or [])}
        return {"albums": parse_albums(matches.values())} if len(matches) == 1 else {}
    if operation == "song":
        row = yt.get_song(key).get("videoDetails") or {}
        return {"tracks": [{"yt_music_id": key, "title": row.get("title") or "",
                            "yt_plays": plays_for(row), "duration_seconds": duration(row)}]}
    if operation == "search_song":
        track = lookup["tracks"][0]
        rows = yt.search(f'{name} {track["title"]}', filter="songs", limit=8)
        matches = {}
        for row in rows:
            if not row.get("videoId") or normalized(row.get("title") or "") != normalized(track["title"]):
                continue
            if not any(normalized(a.get("name") or "") == normalized(name)
                       or lookup.get("artist_id") and a.get("id") == lookup["artist_id"]
                       for a in row.get("artists") or []):
                continue
            expected, actual = track.get("duration_seconds"), duration(row)
            if expected and actual and abs(expected - actual) > 1:
                continue
            matches[row["videoId"]] = row
        if len(matches) > 1 and album_name(track):
            matches = {video: row for video, row in matches.items()
                       if normalized(album_name(row)) == normalized(album_name(track))}
        return {"tracks": parse_songs(list(matches.values()))} if len(matches) == 1 else {}
    raise ValueError("unknown operation")


if __name__ == "__main__":
    try:
        lookup = json.load(sys.stdin)
        yt = music_client()
        if lookup.get("operation"):
            try:
                result = parse_request(yt, lookup)
            except Exception as exc:
                response = getattr(exc, "response", None)
                status = getattr(response, "status_code", None)
                if status is None:
                    match = re.search(r"HTTP\s+(?:Error\s+)?([45][0-9]{2})\b", str(exc), re.IGNORECASE)
                    status = int(match[1]) if match else 0
                kind = type(exc).__name__
                if lookup.get("operation") == "resolve_artist_url" and isinstance(exc, ValueError):
                    kind = "ссылка не ведёт на карточку исполнителя"
                elif lookup.get("operation") == "playlist" and isinstance(exc, ValueError):
                    kind = str(exc)
                result = {"failure": {"kind": kind, "status": status}}
        elif lookup.get("albums"):
            result = load_album_plays(yt, lookup)
        elif lookup.get("tracks"):
            result = resolve_songs(yt, lookup)
        else:
            result = load_catalog(yt, lookup)
        print(json.dumps(result, ensure_ascii=True))
    except Exception as exc:
        sys.exit(f"YouTube Music: {type(exc).__name__}: {exc}")
