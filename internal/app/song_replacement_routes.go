package app

import (
	"database/sql"
	"net/http"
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
	if r.Method == "GET" {
		jid := strings.TrimPrefix(r.URL.Path, songReplacementPath+"/")
		var state string
		if len(jid) != 64 || strings.Trim(jid, "0123456789abcdef") != "" {
			fail(w, 404, "Song replacement not found")
			return
		}
		err := a.DB.QueryRowContext(r.Context(), "SELECT state FROM metadata_jobs JOIN song_replacement_receipts ON job_id=id WHERE id=? AND actor=?", jid, u.ID).Scan(&state)
		if err == sql.ErrNoRows {
			fail(w, 404, "Song replacement not found")
		} else if err != nil {
			a.internal(w, err)
		} else {
			send(w, 200, map[string]string{"id": jid, "state": state})
		}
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
