package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestHitmoSongReplacementReview(t *testing.T) {
	for _, choice := range []string{"original", "downloaded", "discard", "wrong-title", "wrong-duration"} {
		t.Run(choice, func(t *testing.T) {
			a, admin, songs := metadataLibraryFixture(t)
			original := filepath.Join(a.musicDir, songs["two"].Path)
			before, err := hashFile(original)
			if err != nil {
				t.Fatal(err)
			}
			title, duration := "Song & Melody", "2"
			if choice == "wrong-title" {
				title = "Unrelated song"
			}
			if choice == "wrong-duration" {
				duration = "5"
			}

			donor := filepath.Join(t.TempDir(), "donor.mp3")
			out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=880:duration="+duration,
				"-b:a", "128k", "-metadata", "title="+title, "-metadata", "artist=Different artist",
				"-metadata", "track=7", "-metadata", "comment=Downloaded comment", donor).CombinedOutput()
			if err != nil {
				t.Fatalf("%v %s", err, out)
			}
			data, err := os.ReadFile(donor)
			if err != nil {
				t.Fatal(err)
			}
			downloads := 0
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/song/42":
					io.WriteString(w, hitmoFixture)
				case "/get/music/20260506/Artist_-_Song_42.mp3":
					downloads++
					w.Header().Set("Content-Type", "audio/mpeg")
					w.Write(data)
				default:
					t.Errorf("Unexpected provider endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer provider.Close()
			target, _ := url.Parse(provider.URL)
			a.HTTP = &http.Client{Transport: metadataTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "eu.hitmoz.com" {
					return (losslessTransport{target}).RoundTrip(r)
				}
				return http.DefaultTransport.RoundTrip(r)
			})}

			key := admin.call("POST", "/api/v2/api-keys", `{"label":"Cove","scopes":["song-replacement:write"]}`, "")
			expect(t, key, 201)
			var apiKey APIKey
			if err := json.Unmarshal(key.Body.Bytes(), &apiKey); err != nil {
				t.Fatal(err)
			}
			call := func(method, path, body, byteRange string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, admin.baseURL()+path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+apiKey.Token)
				r.Header.Set("Idempotency-Key", "replacement-review")
				if byteRange != "" {
					r.Header.Set("Range", byteRange)
				}
				w := httptest.NewRecorder()
				a.Handler().ServeHTTP(w, r)
				return w
			}
			queued := call("POST", songReplacementPath, `{"source":"two","providerTarget":"hitmo:track:42","allowFormatChange":true}`, "")
			expect(t, queued, 202)
			var receipt struct{ ID string }
			if err := json.Unmarshal(queued.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}

			a.runMetadata(context.Background())
			path := songReplacementPath + "/" + receipt.ID
			status := call("GET", path, "", "")
			expect(t, status, 200)
			if checksum, _ := hashFile(original); checksum != before {
				t.Fatal("Unapproved replacement changed the original file")
			}
			var state struct {
				State  string
				Review *struct {
					Checksum             string
					SelectedArtist       string
					Original, Downloaded replacementReviewMetadata
				}
			}
			if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil || state.State != "failed" {
				t.Fatal(status.Body.String(), err)
			}
			if choice == "wrong-title" || choice == "wrong-duration" {
				if state.Review != nil {
					t.Fatal("Non-artist mismatch was allowed for review", status.Body.String())
				}
				return
			}
			review := state.Review
			if review == nil || review.SelectedArtist != "Artist" || review.Original.Artist != "band" ||
				review.Original.Album != "Album!" || review.Downloaded.Artist != "Different artist" ||
				review.Downloaded.Album != "" || review.Downloaded.Track != "7" {
				t.Fatal(status.Body.String())
			}
			audio := path + "/audio?checksum=" + review.Checksum
			preview := call("GET", audio, "", "bytes=32-63")
			expect(t, preview, 206)
			if !bytes.Equal(preview.Body.Bytes(), data[32:64]) {
				t.Fatal("Preview did not play the staged file")
			}
			head := call("HEAD", audio, "", "")
			expect(t, head, 200)
			if head.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
				t.Fatal("Missing preview length", head.Header())
			}
			expect(t, call("GET", path+"/audio?checksum=wrong", "", ""), 404)
			expect(t, admin.call("POST", "/api/v2/metadata/jobs", mustJSON(map[string]string{"id": receipt.ID}), ""), 409)
			if choice == "discard" {
				discard := path + "/review?checksum=" + review.Checksum
				expect(t, call("DELETE", discard, "", ""), 200)
				expect(t, call("DELETE", discard, "", ""), 200)
				expect(t, call("GET", audio, "", ""), 404)
				if _, err := os.Stat(filepath.Join(a.dataDir, "staging", receipt.ID)); !os.IsNotExist(err) {
					t.Fatal("Discarded staging retained", err)
				}
				return
			}

			decision := func(checksum, metadata string) string {
				return mustJSON(map[string]string{"checksum": checksum, "metadata": metadata})
			}
			expect(t, call("POST", path+"/review", decision("wrong", choice), ""), 409)
			body := decision(review.Checksum, choice)
			staged := filepath.Join(a.dataDir, "staging", receipt.ID, "hitmo", "audio.mp3")
			if err := os.WriteFile(staged, []byte("Changed after preview"), 0600); err != nil {
				t.Fatal(err)
			}
			expect(t, call("POST", path+"/review", body, ""), 409)
			if err := os.WriteFile(staged, data, 0600); err != nil {
				t.Fatal(err)
			}
			expect(t, call("POST", path+"/review", body, ""), 200)
			expect(t, call("POST", path+"/review", body, ""), 200)
			expect(t, call("GET", audio, "", ""), 404)

			a.runMetadata(context.Background())
			done := call("GET", path, "", "")
			expect(t, done, 200)
			if !strings.Contains(done.Body.String(), `"state":"completed"`) || downloads != 1 {
				t.Fatal(done.Body.String(), downloads)
			}
			result := strings.TrimSuffix(original, ".flac") + ".mp3"
			if _, err := os.Stat(original); !os.IsNotExist(err) {
				t.Fatal("Original format remains after publishing", err)
			}
			if choice == "downloaded" {
				if actual, err := os.ReadFile(result); err != nil || !bytes.Equal(actual, data) {
					t.Fatal("Downloaded tags or audio were rewritten", err)
				}
				if !strings.Contains(done.Body.String(), "replacementTitle") {
					t.Fatal("Cove cannot discover the renamed replacement", done.Body.String())
				}
				return
			}
			p, err := a.probeUpload(result, "mp3")
			if err != nil || reviewMetadata(p) != review.Original {
				t.Fatalf("Original metadata not preserved: %+v, want %+v (%v)", reviewMetadata(p), review.Original, err)
			}
			want, _ := metadataAudioHash(context.Background(), donor)
			if got, err := metadataAudioHash(context.Background(), result); err != nil || got != want {
				t.Fatal("Replacement audio differed from preview", err)
			}
		})
	}
}
