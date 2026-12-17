package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type replacementAccount struct {
	Key, Username string
	Starred       bool
	Rating        int
	Playlists     map[string][]string
}

func (a *App) replacementPlaylist(ctx context.Context, c Credentials, id string) ([]string, error) {
	out, err := a.nav(ctx, c, "getPlaylist", mapValues("id", id))
	if err != nil {
		return nil, err
	}
	p := out.Playlist
	ids := playlistIDs(p)
	if p.ID != id || p.Readonly || !strings.EqualFold(p.Owner, c.Username) || slices.Contains(ids, "") || (p.SongCount > 0 && p.SongCount != len(ids)) {
		return nil, fmt.Errorf("Cannot safely read editable playlist %s", id)
	}
	return ids, nil
}

// Capture positions before the scan can drop missing entries. Only account
// keys are stored, so a retry still requires the original linked credentials.
func (a *App) snapshotReplacementReferences(ctx context.Context, shared Credentials, jid, source string) error {
	keys, err := a.playlistAccountKeys()
	if err != nil {
		return err
	}
	var accounts []replacementAccount
	seen := map[string]bool{}
	for _, key := range keys {
		var c Credentials
		if err := a.unseal(key, &c); err != nil {
			return err
		}
		c.URL = shared.URL
		if seen[c.Username] {
			continue
		}
		seen[c.Username] = true
		song, err := a.nav(ctx, c, "getSong", mapValues("id", source))
		if err != nil {
			return fmt.Errorf("Cannot check favorites for %s: %w", c.Username, err)
		}
		if song.Song.ID != source {
			return errors.New("Original song unavailable while checking references")
		}
		ref := replacementAccount{Key: key, Username: c.Username, Starred: song.Song.Starred != "", Rating: song.Song.UserRating, Playlists: map[string][]string{}}
		lists, err := a.nav(ctx, c, "getPlaylists", nil)
		if err != nil {
			return err
		}
		for _, p := range lists.Playlists.Items {
			if p.Readonly || !strings.EqualFold(p.Owner, c.Username) {
				continue
			}
			ids, err := a.replacementPlaylist(ctx, c, p.ID)
			if err != nil {
				return err
			}
			if slices.Contains(ids, source) {
				ref.Playlists[p.ID] = ids
			}
		}
		if ref.Starred || ref.Rating > 0 || len(ref.Playlists) > 0 {
			accounts = append(accounts, ref)
		}
	}
	if len(accounts) == 0 {
		_, err = a.DB.Exec("DELETE FROM replacement_references WHERE job_id=?", jid)
	} else {
		_, err = a.DB.Exec("INSERT OR REPLACE INTO replacement_references(job_id,accounts) VALUES(?,?)", jid, mustJSON(accounts))
	}
	return err
}

// Return to the worker between scan checks instead of holding the operation
// locks while Navidrome indexes the new extension.
func (a *App) scanAndRestoreReferences(ctx context.Context, c Credentials, jid string, changes []metadataChange) error {
	var raw string
	var started int64
	err := a.DB.QueryRow("SELECT accounts,scan_started FROM replacement_references WHERE job_id=?", jid).Scan(&raw, &started)
	if err == sql.ErrNoRows {
		return a.scanMetadataChanges(ctx, c, jid)
	}
	if err != nil {
		return err
	}
	var accounts []replacementAccount
	if len(changes) != 1 || json.Unmarshal([]byte(raw), &accounts) != nil || len(accounts) == 0 {
		return errors.New("Invalid replacement reference journal")
	}
	if started == 0 {
		if err = a.scanMetadataChanges(ctx, c, jid); err != nil {
			return err
		}
		started = time.Now().Unix()
		if _, err = a.DB.Exec("UPDATE replacement_references SET scan_started=? WHERE job_id=?", started, jid); err != nil {
			return err
		}
	}
	status, err := a.nav(ctx, c, "getScanStatus", nil)
	if err != nil {
		return err
	}
	change := changes[0]
	var target, rel, checksum string
	if err = a.DB.QueryRow("SELECT f.new_path,m.after_hash FROM metadata_format_changes f JOIN metadata_files m USING(job_id,song_id) WHERE f.job_id=? AND f.song_id=? AND f.state='completed'", jid, change.Song.ID).Scan(&rel, &checksum); err != nil {
		return err
	}
	if !status.Scan.Scanning {
		title := change.Edit.Title
		if usesDownloadedReplacementMetadata(change) {
			title = change.Replacement.Review.Downloaded.Title
		}
		target, err = a.indexedReplacement(ctx, c, title, rel, checksum)
		if err != nil {
			return err
		}
	}
	if target == "" {
		if time.Since(time.Unix(started, 0)) > 5*time.Minute {
			return errors.New("Waiting for Navidrome to index the replacement; retry to restore saved references")
		}
		return errMetadataScanBusy
	}
	for _, ref := range accounts {
		if err = a.restoreReplacementAccount(ctx, c.URL, ref, change.Song.ID, target); err != nil {
			return fmt.Errorf("Restoring Navidrome references for %s: %w", ref.Username, err)
		}
	}
	slog.Info("Verified replacement references", "job_id", jid, "source_song_id", change.Song.ID, "replacement_song_id", target, "accounts", len(accounts))
	return nil
}

// A title match alone may be the donor or another edition of the same song.
func (a *App) indexedReplacement(ctx context.Context, c Credentials, title, rel, checksum string) (string, error) {
	if !safeRelativePath(rel) {
		return "", errors.New("Invalid replacement path")
	}
	info, err := os.Stat(filepath.Join(a.musicDir, rel))
	if err != nil {
		return "", err
	}
	for offset := 0; offset < navIndexLimit; offset += 100 {
		var count int
		songs, err := a.navSearch(ctx, c, title, offset, &count)
		if err != nil {
			return "", err
		}
		for _, s := range songs {
			if s.ID == "" || (s.Size > 0 && s.Size != info.Size()) {
				continue
			}
			out, err := a.nav(ctx, c, "getSong", url.Values{"id": {s.ID}, "realPath": {"true"}})
			if err != nil {
				return "", err
			}
			path := strings.ReplaceAll(out.Song.Path, "\\", "/")
			if out.Song.ID != s.ID || (path != rel && !strings.HasSuffix(path, "/"+rel)) {
				continue
			}
			same, err := a.sameRemoteAudioHash(ctx, c, s.ID, info.Size(), checksum)
			if err != nil {
				return "", err
			}
			if same {
				return s.ID, nil
			}
		}
		if count < 100 {
			break
		}
	}
	return "", nil
}

func (a *App) restoreReplacementAccount(ctx context.Context, server string, ref replacementAccount, source, target string) error {
	var c Credentials
	if a.unseal(ref.Key, &c) != nil || c.Username != ref.Username {
		return errors.New("Reconnect the original playlist account")
	}
	c.URL = server
	song, err := a.nav(ctx, c, "getSong", mapValues("id", target))
	if err != nil || song.Song.ID != target {
		return errors.New("Replacement unavailable to playlist owner")
	}
	if ref.Starred && song.Song.Starred == "" {
		if _, err = a.nav(ctx, c, "star", mapValues("id", target)); err != nil {
			return err
		}
	}
	if ref.Rating > 0 && song.Song.UserRating == 0 {
		if _, err = a.nav(ctx, c, "setRating", url.Values{"id": {target}, "rating": {strconv.Itoa(ref.Rating)}}); err != nil {
			return err
		}
	}
	if ref.Starred || ref.Rating > 0 {
		verified, err := a.nav(ctx, c, "getSong", mapValues("id", target))
		if err != nil || verified.Song.ID != target || (ref.Starred && verified.Song.Starred == "") || (ref.Rating > 0 && verified.Song.UserRating != ref.Rating) {
			return errors.New("Could not verify replacement favorite or rating")
		}
	}
	for id, before := range ref.Playlists {
		after := slices.Clone(before)
		for i, s := range after {
			if s == source {
				after[i] = target
			}
		}
		current, err := a.replacementPlaylist(ctx, c, id)
		if err != nil {
			return err
		}
		if slices.Equal(current, after) {
			continue
		}
		// Navidrome may already have removed every occurrence of the old ID.
		without := slices.DeleteFunc(slices.Clone(before), func(s string) bool { return s == source })
		if !slices.Equal(current, before) && !slices.Equal(current, without) {
			return fmt.Errorf("Playlist %s changed during replacement; review before retrying", id)
		}
		if _, err = a.nav(ctx, c, "createPlaylist", url.Values{"playlistId": {id}, "songId": after}); err != nil {
			return err
		}
		verified, err := a.replacementPlaylist(ctx, c, id)
		if err != nil || !slices.Equal(verified, after) {
			return fmt.Errorf("Could not verify replacement in playlist %s", id)
		}
	}
	return nil
}
