package app

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type deezerArtist struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Picture string `json:"picture_big"`
}

func (a *App) searchDeezerArtists(ctx context.Context, query string) ([]deezerArtist, error) {
	out := []deezerArtist{}
	if query == "" {
		return out, nil
	}
	var response struct {
		Data []deezerArtist `json:"data"`
	}
	if err := a.deezer(ctx, "/search/artist?limit=12&q="+url.QueryEscape(query), &response); err != nil {
		return out, err
	}
	seen := map[int64]bool{}
	for _, artist := range response.Data {
		if artist.ID > 0 && strings.TrimSpace(artist.Name) != "" && !seen[artist.ID] {
			out = append(out, artist)
			seen[artist.ID] = true
		}
	}
	return out, nil
}

func (a *App) deezerArtistDetails(w http.ResponseWriter, r *http.Request, id string) {
	if !digits.MatchString(id) {
		fail(w, 400, "Invalid Deezer artist ID")
		return
	}
	path := "/artist/" + id
	var artist deezerArtist
	if err := a.deezer(r.Context(), path, &artist); err != nil ||
		strconv.FormatInt(artist.ID, 10) != id || strings.TrimSpace(artist.Name) == "" {
		fail(w, 502, "Could not load this Deezer artist")
		return
	}
	var top struct {
		Data []Track `json:"data"`
	}
	var discography struct {
		Data []struct {
			ID          int64  `json:"id"`
			Title       string `json:"title"`
			Artwork     string `json:"cover_medium"`
			ReleaseDate string `json:"release_date"`
		} `json:"data"`
	}
	warnings := []string{}
	tracks := []Track{}
	albums := []AlbumSummary{}
	if err := a.deezer(r.Context(), path+"/top?limit=8", &top); err != nil {
		warnings = append(warnings, "Top songs are temporarily unavailable.")
	} else {
		for _, track := range top.Data {
			if track.ID > 0 && track.Title != "" {
				tracks = append(tracks, track)
			}
		}
	}
	if err := a.deezer(r.Context(), path+"/albums?limit=30", &discography); err != nil {
		warnings = append(warnings, "Releases are temporarily unavailable.")
	} else {
		seen := map[int64]bool{}
		for _, album := range discography.Data {
			if album.ID > 0 && album.Title != "" && !seen[album.ID] {
				albums = append(albums, AlbumSummary{
					ID: album.ID, Title: album.Title, Artist: Artist{Name: artist.Name},
					Artwork: album.Artwork, ReleaseDate: album.ReleaseDate,
				})
				seen[album.ID] = true
			}
		}
	}
	send(w, 200, map[string]any{"artist": artist, "tracks": tracks, "albums": albums, "warnings": warnings})
}
