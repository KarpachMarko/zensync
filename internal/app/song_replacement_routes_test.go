package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopedSongReplacement(t *testing.T) {
	a, admin, songs := metadataLibraryFixture(t)
	newKey := func(owner client, scope string) string {
		t.Helper()
		w := owner.call("POST", "/api/v2/api-keys", mustJSON(map[string]any{"label": "Cove", "scopes": []string{scope}}), "")
		expect(t, w, 201)
		var key APIKey
		if err := json.Unmarshal(w.Body.Bytes(), &key); err != nil {
			t.Fatal(err)
		}
		return key.Token
	}
	call := func(token, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, admin.baseURL()+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", "replacement-test")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	const scope = "song-replacement:write"
	expect(t, admin.call("POST", "/api/v2/users", `{"username":"member","password":"test-password-long"}`, ""), 201)
	member := login(t, a, "member")
	const body = `{"source":"two","target":"one"}`
	memberKey := newKey(member, scope)
	expect(t, call(memberKey, "POST", songReplacementPath, body), 403)
	expect(t, call(newKey(admin, "search:read"), "POST", songReplacementPath, body), 403)
	key := newKey(admin, scope)
	expect(t, call(key, "POST", "/api/v2/metadata/merge", `{"kind":"song","songOperation":"merge","source":"two","target":"one"}`), 403)
	expect(t, call(key, "POST", songReplacementPath, `{"source":"two","target":"two"}`), 400)
	expect(t, call(key, "POST", songReplacementPath, `{"source":"two","target":"one","providerTarget":"deezer:track:12"}`), 400)

	targetPath := filepath.Join(a.musicDir, songs["one"].Path)
	if out, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=880:duration=1", "-c:a", "flac", targetPath).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	donorHash, err := metadataAudioHash(context.Background(), targetPath)
	if err != nil {
		t.Fatal(err)
	}

	first := call(key, "POST", songReplacementPath, body)
	expect(t, first, 202)
	var receipt struct{ ID string }
	if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil || len(receipt.ID) != 64 {
		t.Fatal(first.Body.String(), err)
	}
	path := songReplacementPath + "/" + receipt.ID
	if queued := call(key, "GET", path, ""); queued.Code != 200 || !strings.Contains(queued.Body.String(), `"state":"queued"`) {
		t.Fatal(queued.Code, queued.Body.String())
	}
	if _, err := a.DB.Exec("UPDATE users SET role='admin' WHERE username='member'"); err != nil {
		t.Fatal(err)
	}
	expect(t, call(memberKey, "GET", path, ""), 404)
	expect(t, call(key, "POST", songReplacementPath, `{"source":"one","target":"two"}`), 409)

	a.runMetadata(context.Background())
	if done := call(key, "GET", path, ""); done.Code != 200 || !strings.Contains(done.Body.String(), `"state":"completed"`) {
		t.Fatal(done.Code, done.Body.String())
	}
	actual, err := metadataAudioHash(context.Background(), filepath.Join(a.musicDir, songs["two"].Path))
	if err != nil || actual != donorHash {
		t.Fatal("Source did not receive donor audio", err)
	}
	retry := call(key, "POST", songReplacementPath, body)
	expect(t, retry, 202)
	if retry.Body.String() != first.Body.String() {
		t.Fatal("Retry queued a new job", retry.Body.String())
	}
	var count int
	if err := a.DB.QueryRow("SELECT count(*) FROM metadata_jobs").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
