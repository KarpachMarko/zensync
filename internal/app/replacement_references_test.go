package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFormatChangeRestoresReferencesAfterScan(t *testing.T) {
	f := newPreserveFixture(t)
	a := f.a
	donor := f.songs["one"]
	donor.Path = "one.mp3"
	f.songs["one"] = donor
	if err := os.WriteFile(filepath.Join(a.musicDir, donor.Path), nativeFixtureAudio(t, "libmp3lame", "128k", ".mp3"), 0644); err != nil {
		t.Fatal(err)
	}
	source := f.songs["two"]
	source.Starred = "2026-01-01T00:00:00Z"
	source.UserRating = 4
	f.songs["two"] = source
	expect(t, f.admin.call("POST", "/api/v2/metadata/merge", `{"kind":"song","source":"two","target":"one","allowFormatChange":true}`, ""), 202)
	run := func(want string) {
		t.Helper()
		a.runMetadata(context.Background())
		var state, msg string
		if err := a.DB.QueryRow("SELECT state,message FROM metadata_jobs").Scan(&state, &msg); err != nil || state != want {
			t.Fatalf("%v %s: %s", err, state, msg)
		}
	}
	run("queued")
	if f.scans != 1 || len(f.writes) != 0 {
		t.Fatal("did not wait for new ID")
	}
	f.scanning = true
	f.songs["new"] = Song{ID: "new", Path: "two.mp3", Title: source.Title}
	delete(f.songs, "two")
	f.ids["service-list"] = []string{"one", "one"}
	run("queued")
	if f.scans != 1 || len(f.writes) != 0 {
		t.Fatal("restarted scan or wrote before it finished")
	}
	f.scanning = false
	f.failWrite = true
	run("failed")
	if len(f.writes) != 1 {
		t.Fatal(f.writes)
	}
	f.failWrite = false
	var jid string
	if err := a.DB.QueryRow("SELECT id FROM metadata_jobs").Scan(&jid); err != nil {
		t.Fatal(err)
	}
	expect(t, f.admin.call("POST", "/api/v2/metadata/jobs", mustJSON(map[string]string{"id": jid}), ""), 200)
	run("completed")
	if len(f.writes) != 2 || !slices.Equal(f.ids["service-list"], []string{"new", "one", "new", "one"}) || !slices.Equal(f.ids["personal-list"], []string{"one", "new", "one"}) {
		t.Fatal(f.writes, f.ids)
	}
	if s := f.songs["new"]; s.Starred == "" || s.UserRating != 4 {
		t.Fatal(s)
	}
}

func TestReplacementRejectsConcurrentPlaylistEdit(t *testing.T) {
	f := newPreserveFixture(t)
	c, _ := f.a.shared()
	ref := replacementAccount{Key: "navidrome", Username: c.Username, Playlists: map[string][]string{"service-list": {"two", "one"}}}
	if err := f.a.restoreReplacementAccount(context.Background(), c.URL, ref, "two", "one"); err == nil || len(f.writes) != 0 {
		t.Fatal("overwrote concurrent edit")
	}
}

func TestReplacementUnchangedIDSkipsIntactPlaylist(t *testing.T) {
	f := newPreserveFixture(t)
	c, err := f.a.shared()
	if err != nil {
		t.Fatal(err)
	}
	ref := replacementAccount{Key: "navidrome", Username: c.Username, Playlists: map[string][]string{"service-list": slices.Clone(f.ids["service-list"])}}
	if err := f.a.restoreReplacementAccount(context.Background(), c.URL, ref, "two", "two"); err != nil || len(f.writes) != 0 {
		t.Fatalf("unnecessary update: %v %v", f.writes, err)
	}
}

func TestReplacementSnapshotFailureRetainsOriginal(t *testing.T) {
	f := newPreserveFixture(t)
	donor := f.songs["one"]
	donor.Path = "one.mp3"
	f.songs["one"] = donor
	if err := os.WriteFile(filepath.Join(f.a.musicDir, donor.Path), nativeFixtureAudio(t, "libmp3lame", "128k", ".mp3"), 0644); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(f.a.musicDir, f.songs["two"].Path)
	before, err := hashFile(original)
	if err != nil {
		t.Fatal(err)
	}
	f.ids["personal-list"] = []string{"two", ""}
	expect(t, f.admin.call("POST", "/api/v2/metadata/merge", `{"kind":"song","source":"two","target":"one","allowFormatChange":true}`, ""), 202)
	f.a.runMetadata(context.Background())
	var state string
	if err := f.a.DB.QueryRow("SELECT state FROM metadata_jobs").Scan(&state); err != nil || state != "failed" {
		t.Fatalf("expected failure: %s %v", state, err)
	}
	if after, err := hashFile(original); err != nil || after != before || f.scans != 0 {
		t.Fatal("original changed after incomplete playlist read")
	}
	if _, err := os.Stat(filepath.Join(f.a.musicDir, "two.mp3")); !os.IsNotExist(err) {
		t.Fatal("unexpected file publication")
	}
}
