package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestKeywordSearchIncludesAlbumsAndSongs(t *testing.T) {
	a, _, member := albumFixture(t)
	query := "Кубрик Джон Гарик"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != query {
			t.Errorf("query was not preserved: %q", r.URL.Query().Get("q"))
		}
		switch r.URL.Path {
		case "/search/track":
			send(w, 200, map[string]any{"data": []Track{makeTrack(1, "Song")}})
		case "/search/album":
			send(w, 200, map[string]any{"data": []map[string]any{{"id": 42, "title": "Album", "artist": map[string]string{"name": "Artist"}, "nb_tracks": 12}, {"id": 42, "title": "Duplicate", "artist": map[string]string{"name": "Artist"}}, {"id": 0, "title": "Invalid"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a.deezerURL = server.URL
	w := member.call("GET", "/api/v2/search?q="+url.QueryEscape(query)+"&details=1", "", "")
	expect(t, w, 200)
	var result struct {
		Tracks   []Track        `json:"tracks"`
		Albums   []AlbumSummary `json:"albums"`
		Warnings []string       `json:"warnings"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	if len(result.Tracks) != 1 || len(result.Albums) != 1 || result.Albums[0].ID != 42 || result.Albums[0].TrackCount != 12 || len(result.Warnings) != 0 {
		t.Fatalf("missing typed keyword results: %s", w.Body)
	}
	// Existing consumers without details continue receiving a track array.
	w = member.call("GET", "/api/v2/search?q="+url.QueryEscape(query), "", "")
	expect(t, w, 200)
	var tracks []Track
	if e := json.Unmarshal(w.Body.Bytes(), &tracks); e != nil || len(tracks) != 1 {
		t.Fatal("legacy search response changed", w.Body)
	}
}
func TestKeywordSearchPreservesPartialResults(t *testing.T) {
	a, _, member := albumFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if q == "both-down" || (q == "albums-down" && r.URL.Path == "/search/album") || (q == "songs-down" && r.URL.Path == "/search/track") {
			send(w, 200, map[string]any{"error": map[string]int{"code": 4}})
			return
		}
		if r.URL.Path == "/search/album" {
			send(w, 200, map[string]any{"data": []map[string]any{{"id": 42, "title": "Still available", "artist": map[string]string{"name": "Artist"}}}})
		} else {
			send(w, 200, map[string]any{"data": []Track{makeTrack(1, "Still available")}})
		}
	}))
	defer server.Close()
	a.deezerURL = server.URL
	for _, q := range []string{"songs-down", "albums-down"} {
		w := member.call("GET", "/api/v2/search?q="+q+"&details=1", "", "")
		expect(t, w, 200)
		var result struct {
			Tracks   []Track        `json:"tracks"`
			Albums   []AlbumSummary `json:"albums"`
			Warnings []string       `json:"warnings"`
		}
		json.Unmarshal(w.Body.Bytes(), &result)
		if len(result.Warnings) != 1 || len(result.Tracks)+len(result.Albums) != 1 || !strings.Contains(w.Body.String(), "Still available") {
			t.Fatal("partial results lost", w.Body)
		}
	}
	expect(t, member.call("GET", "/api/v2/search?q=both-down&details=1", "", ""), 502)
}

func TestKeywordSearchOmitsSingleTrackAlbums(t *testing.T) {
	a, _, member := albumFixture(t)
	single := makeTrack(1, "Single song")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/track":
			send(w, 200, map[string]any{"data": []Track{single}})
		case "/search/album":
			send(w, 200, map[string]any{"data": []map[string]any{
				{"id": 42, "title": "Album", "nb_tracks": 12},
				{"id": 43, "title": "Single release", "nb_tracks": 1},
				{"id": 44, "title": "Unknown track count"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a.deezerURL = server.URL
	w := member.call("GET", "/api/v2/search?q=single&details=1", "", "")
	expect(t, w, 200)
	var result struct {
		Albums []AlbumSummary `json:"albums"`
		Tracks []Track        `json:"tracks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Albums) != 2 || result.Albums[0].ID != 42 || result.Albums[1].ID != 44 || len(result.Tracks) != 1 || result.Tracks[0].ID != single.ID {
		t.Fatalf("single album should be omitted while its song remains: %s", w.Body)
	}
}

func TestOptInDeezerArtistSearchAndDetails(t *testing.T) {
	a, _, member := albumFixture(t)
	artist := deezerArtist{ID: 17, Name: "Cove", Picture: "https://art.example.com/cove.jpg"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/track", "/search/album", "/artist/17/top":
			http.Error(w, "unavailable", http.StatusBadGateway)
		case "/search/artist":
			send(w, 200, map[string][]deezerArtist{"data": {artist, artist}})
		case "/artist/17":
			send(w, 200, artist)
		case "/artist/17/albums":
			switch r.URL.Query().Get("index") {
			case "0":
				send(w, 200, map[string]any{
					"data": []map[string]any{
						{"id": 42, "title": "Blue", "record_type": "album", "cover_medium": "https://art.example.com/blue.jpg", "release_date": "2021-03-19"},
					},
					"next": "/artist/17/albums?index=1",
				})
			case "1":
				send(w, 200, map[string]any{
					"data": []map[string]any{
						{"id": 43, "title": "Tides", "record_type": "single"},
						{"id": 44, "title": "Coast", "record_type": "ep"},
					},
				})
			default:
				t.Errorf("unexpected discography page: %s", r.URL.RawQuery)
				http.NotFound(w, r)
			}
		default:
			t.Errorf("unexpected provider endpoint: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a.deezerURL = server.URL
	expect(t, member.call("GET", "/api/v2/search?q=Cove&details=1", "", ""), 502)
	w := member.call("GET", "/api/v2/search?q=Cove&details=1&artists=1", "", "")
	expect(t, w, 200)
	var search struct {
		Artists  []deezerArtist `json:"artists"`
		Warnings []string       `json:"warnings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &search); err != nil ||
		len(search.Artists) != 1 || search.Artists[0] != artist || len(search.Warnings) != 2 {
		t.Fatalf("unexpected artist search: %s (%v)", w.Body, err)
	}

	w = member.call("GET", "/api/v2/search?q=deezer%3Aartist%3A17&details=1", "", "")
	expect(t, w, 200)
	var detail struct {
		Artist   deezerArtist   `json:"artist"`
		Albums   []AlbumSummary `json:"albums"`
		Warnings []string       `json:"warnings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil ||
		detail.Artist != artist || len(detail.Albums) != 3 ||
		detail.Albums[0].Artist.Name != artist.Name || detail.Albums[0].ReleaseType != "album" ||
		detail.Albums[1].ReleaseType != "single" || detail.Albums[2].ReleaseType != "ep" || len(detail.Warnings) != 1 {
		t.Fatalf("unexpected artist detail: %s (%v)", w.Body, err)
	}
	expect(t, member.call("GET", "/api/v2/search?q=deezer%3Aartist%3A17%2Ftop&details=1", "", ""), 400)
}
