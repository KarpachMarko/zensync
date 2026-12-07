package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var errReplacementReview = errors.New("Downloaded artist tags differ from the selected recording; review the downloaded audio in Cove")

type replacementArtistMismatch struct {
	path       string
	checksum   string
	downloaded replacementReviewMetadata
}

func (e *replacementArtistMismatch) Error() string {
	return "Downloaded tags differ from the selected track (artist); review is required"
}

type replacementReview struct {
	Original         replacementReviewMetadata `json:"original"`
	Downloaded       replacementReviewMetadata `json:"downloaded"`
	OriginalChecksum string                    `json:"originalChecksum"`
	Choice           string                    `json:"choice,omitempty"`
}

type replacementReviewMetadata struct {
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	AlbumArtist string `json:"albumArtist"`
	Track       string `json:"track"`
	Disc        string `json:"disc"`
	Date        string `json:"date"`
	Artwork     bool   `json:"artwork"`
}

func reviewMetadata(p probe) replacementReviewMetadata {
	tags := uploadTags(p)
	metadata := replacementReviewMetadata{
		Title: tags["title"], Artist: tags["artist"], Album: tags["album"],
		Track: tags["track"], Disc: tags["disc"], Date: tags["date"],
	}
	for _, key := range []string{"album_artist", "albumartist", "album artist"} {
		if metadata.AlbumArtist = tags[key]; metadata.AlbumArtist != "" {
			break
		}
	}
	for _, stream := range p.Streams {
		if stream.Disposition.AttachedPic == 1 {
			metadata.Artwork = true
			break
		}
	}
	return metadata
}

func (a *App) originalReplacementMetadata(ctx context.Context, c Credentials, song Song) (replacementReviewMetadata, string, error) {
	var metadata replacementReviewMetadata
	current, err := a.nav(ctx, c, "getSong", url.Values{"id": {song.ID}, "realPath": {"true"}})
	if err != nil {
		return metadata, "", err
	}
	if current.Song.ID != song.ID {
		return metadata, "", errors.New("Source recording is unavailable")
	}
	rel, checksum, err := a.deletionPath(ctx, c, current.Song)
	if err != nil {
		return metadata, "", err
	}
	path := filepath.Join(a.musicDir, rel)
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, a.ffprobePath, "-v", "error", "-show_format", "-show_streams", "-of", "json", path).Output()
	var p probe
	if err != nil || json.Unmarshal(out, &p) != nil {
		return metadata, "", errors.New("Cannot read the original recording’s metadata")
	}
	if actual, err := hashFile(path); err != nil || actual != checksum {
		return metadata, "", errors.New("Original recording changed while reading its metadata")
	}
	return reviewMetadata(p), checksum, nil
}

func usesDownloadedReplacementMetadata(change metadataChange) bool {
	input := change.Replacement
	return input != nil && input.Review != nil && input.Review.Choice == "downloaded"
}

func copyReviewedRecording(source, output string) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	destination, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(destination, file)
	return errors.Join(err, destination.Close())
}
