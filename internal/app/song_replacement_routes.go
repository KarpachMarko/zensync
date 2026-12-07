package app

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const songReplacementPath = "/api/v2/song-replacements"

type songReplacementReceipt struct {
	ID, PayloadHash string
}

const songReplacementReceiptLookup = `SELECT payload_hash FROM song_replacement_receipts
 JOIN metadata_jobs ON metadata_jobs.id = job_id WHERE job_id=? AND actor=?`

func (a *App) songReplacementRoutes(w http.ResponseWriter, r *http.Request, u User) {
	if u.Role != "admin" {
		fail(w, 403, "Replacing song audio requires an administrator")
		return
	}
	if r.URL.Path != songReplacementPath {
		a.songReplacementJob(w, r, u)
		return
	}

	var in struct {
		Source            string `json:"source"`
		Target            string `json:"target"`
		ProviderTarget    string `json:"providerTarget"`
		AllowFormatChange bool   `json:"allowFormatChange"`
	}
	if !decodeLimit(w, r, &in, 64<<10) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) < 8 || len(key) > 128 {
		fail(w, 400, "An 8–128 character Idempotency-Key is required")
		return
	}
	if in.Source == "" || in.Source == in.Target || (in.Target == "") == (in.ProviderTarget == "") {
		fail(w, 400, "Choose one distinct replacement recording")
		return
	}
	// The receipt remains valid after a scan changes the source song ID.
	receipt := &songReplacementReceipt{ID: digest(mustJSON([]string{u.ID, key})), PayloadHash: digest(mustJSON(in))}
	var payloadHash string
	err := a.DB.QueryRowContext(r.Context(), songReplacementReceiptLookup, receipt.ID, u.ID).Scan(&payloadHash)
	if err == nil {
		if payloadHash != receipt.PayloadHash {
			fail(w, 409, "Idempotency-Key was already used for a different replacement")
			return
		}
		send(w, 202, map[string]any{"id": receipt.ID, "songs": 1})
		return
	}
	if err != sql.ErrNoRows {
		a.internal(w, err)
		return
	}
	a.applyMetadataMerge(w, r, u, metadataMergeInput{
		Kind: "song", SongOperation: "replace", Source: in.Source,
		Target: in.Target, ProviderTarget: in.ProviderTarget, AllowFormatChange: in.AllowFormatChange,
	}, receipt)
}

func (a *App) songReplacementJob(w http.ResponseWriter, r *http.Request, u User) {
	jid, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, songReplacementPath+"/"), "/")
	if len(jid) != 64 || strings.Trim(jid, "0123456789abcdef") != "" {
		fail(w, 404, "Song replacement not found")
		return
	}
	if action == "review" && (r.Method == "POST" || r.Method == "DELETE") {
		a.resolveReplacementReview(w, r, u, jid)
		return
	}
	if (action != "" || r.Method != "GET") && (action != "audio" || (r.Method != "GET" && r.Method != "HEAD")) {
		fail(w, 404, "Song replacement action not found")
		return
	}
	var state, raw string
	err := a.DB.QueryRowContext(r.Context(), replacementJobLookup, jid, u.ID).Scan(&state, &raw)
	if err == sql.ErrNoRows {
		fail(w, 404, "Song replacement not found")
		return
	}
	if err != nil {
		a.internal(w, err)
		return
	}
	changes, input, err := replacementReviewInput(raw)
	if err != nil {
		a.internal(w, err)
		return
	}
	pending := state == "failed" && input != nil && input.Review != nil && input.Review.Choice == ""
	if action == "audio" {
		if !pending || r.URL.Query().Get("checksum") != input.Checksum {
			fail(w, 404, "Recording review not found")
			return
		}
		path, err := a.replacementInputPath(input)
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeFile(w, r, path)
		return
	}
	response := map[string]any{"id": jid, "state": state}
	if pending {
		response["review"] = map[string]any{
			"checksum": input.Checksum, "selectedArtist": input.Track.Artist.Name,
			"original": input.Review.Original, "downloaded": input.Review.Downloaded,
		}
	}
	if state == "completed" && len(changes) == 1 && usesDownloadedReplacementMetadata(changes[0]) {
		response["replacementTitle"] = input.Review.Downloaded.Title
	}
	send(w, 200, response)
}

const replacementJobLookup = `SELECT state,changes FROM metadata_jobs
 JOIN song_replacement_receipts ON job_id=id WHERE id=? AND actor=?`

func replacementReviewInput(raw string) ([]metadataChange, *recordingReplacement, error) {
	var changes []metadataChange
	err := json.Unmarshal([]byte(raw), &changes)
	if err != nil || len(changes) != 1 {
		return changes, nil, err
	}
	return changes, changes[0].Replacement, nil
}

func (a *App) resolveReplacementReview(w http.ResponseWriter, r *http.Request, u User, jid string) {
	var decision struct {
		Checksum string `json:"checksum"`
		Metadata string `json:"metadata"`
	}
	if r.Method == "DELETE" {
		decision.Checksum, decision.Metadata = r.URL.Query().Get("checksum"), "discarded"
	} else {
		if !decodeLimit(w, r, &decision, 4<<10) {
			return
		}
		if decision.Metadata != "original" && decision.Metadata != "downloaded" {
			fail(w, 400, "Choose original or downloaded metadata")
			return
		}
	}
	tx, err := a.DB.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	var state, raw string
	err = tx.QueryRowContext(r.Context(), replacementJobLookup, jid, u.ID).Scan(&state, &raw)
	if err == sql.ErrNoRows {
		fail(w, 404, "Song replacement not found")
		return
	}
	if err != nil {
		a.internal(w, err)
		return
	}
	changes, input, err := replacementReviewInput(raw)
	if err != nil {
		a.internal(w, err)
		return
	}
	if input == nil || input.Review == nil || decision.Checksum != input.Checksum {
		fail(w, 409, "This recording is no longer awaiting review")
		return
	}
	if input.Review.Choice == decision.Metadata {
		send(w, 200, map[string]string{"id": jid, "state": state})
		return
	}
	if state != "failed" || input.Review.Choice != "" {
		fail(w, 409, "This recording is no longer awaiting review")
		return
	}

	next, message := "failed", "Recording review discarded"
	if decision.Metadata != "discarded" {
		if _, err := a.replacementInputPath(input); err != nil {
			fail(w, 409, err.Error())
			return
		}
		if err := metadataQueueConflict(tx, changes, jid); err != nil {
			fail(w, 409, err.Error())
			return
		}
		if err := consolidationDeletionConflict(tx, changes); err != nil {
			fail(w, 409, err.Error())
			return
		}
		next, message = "queued", "Reviewed recording queued for replacement"
	}
	input.Review.Choice = decision.Metadata
	if _, err := tx.ExecContext(r.Context(), "UPDATE metadata_jobs SET state=?,message=?,changes=? WHERE id=?", next, message, mustJSON(changes), jid); err != nil {
		a.internal(w, err)
		return
	}
	if err := audit(tx, u.ID, u.ID, "metadata.replacement-review."+decision.Metadata, jid); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	if decision.Metadata == "discarded" {
		if err := os.RemoveAll(filepath.Join(a.dataDir, "staging", jid)); err != nil {
			slog.Warn("Could not remove discarded replacement staging", "job_id", jid, "error", err)
		}
	}
	send(w, 200, map[string]string{"id": jid, "state": next})
}
