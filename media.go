package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var mediaID = regexp.MustCompile(`^[a-zA-Z0-9-]{1,80}$`)
var mediaChecksum = regexp.MustCompile(`^[0-9a-f]{64}$`)

type attachment struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
	Name      string `json:"name,omitempty"`
	MIME      string `json:"mime"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	LocalPath string `json:"local_path"`
}

var mediaExtensions = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"audio/wav": ".wav", "audio/mpeg": ".mp3", "audio/ogg": ".ogg", "audio/webm": ".webm",
	"audio/mp4": ".m4a", "font/ttf": ".ttf", "font/otf": ".otf",
	"font/woff": ".woff", "font/woff2": ".woff2",
}

func (item attachment) filename() string {
	extension := mediaExtensions[item.MIME]
	if extension == "" {
		extension = ".bin"
	}
	// An underscore before capital letters keeps distinct IDs distinct on case-insensitive disks.
	var name strings.Builder
	name.WriteString("media-")
	for _, c := range item.ID {
		if c >= 'A' && c <= 'Z' {
			name.WriteByte('_')
		}
		name.WriteRune(c)
	}
	name.WriteString(extension)
	return name.String()
}

func (o *options) fetchAttachments(ctx context.Context, p *profile, route, directory string, version int) ([]attachment, error) {
	if version < 1 {
		return nil, issue("invalid_response", "NingBook returned an invalid record version.")
	}
	query := "?version=" + strconv.Itoa(version)
	items := []attachment{}
	if _, err := p.get(ctx, route+"/media"+query, &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, issue("invalid_response", "NingBook returned an unreadable attachment list.")
	}
	if len(items) == 0 {
		return items, nil
	}
	for _, item := range items {
		if !mediaID.MatchString(item.ID) {
			return nil, issue("invalid_response", "NingBook returned an invalid attachment ID.")
		}
		if item.State == "pending" {
			return nil, issue("media_pending", "Attachment "+item.ID+" has not finished syncing. Try again once it is available.")
		}
		if item.State != "ready" || item.Size <= 0 || item.Size == math.MaxInt64 || !mediaChecksum.MatchString(item.SHA256) {
			return nil, issue("invalid_response", "NingBook returned invalid attachment metadata.")
		}
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, issue("media_output_error", fmt.Sprintf("Could not create attachment directory: %v", err))
	}
	for i := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := &items[i]
		destination := filepath.Join(directory, item.filename())
		if err := p.fetchAttachment(ctx, route+"/media/"+item.ID+"/content"+query, destination, *item); err != nil {
			return nil, err
		}
		item.LocalPath = destination
		if !o.json {
			fmt.Fprintln(o.errOut, "Attachment saved at", terminalText(destination, false))
		}
	}
	return items, nil
}

func (item attachment) verify(input io.Reader, output io.Writer) error {
	checksum := sha256.New()
	size, err := io.Copy(io.MultiWriter(output, checksum), io.LimitReader(input, item.Size+1))
	if err != nil {
		return err
	}
	if size != item.Size || hex.EncodeToString(checksum.Sum(nil)) != item.SHA256 {
		return issue("media_checksum_mismatch", "Attachment "+item.ID+" failed size or SHA-256 verification.")
	}
	return nil
}

func (item attachment) verifyExisting(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, issue("media_output_error", fmt.Sprintf("Could not inspect attachment destination: %v", err))
	}
	if info.Mode().IsRegular() && info.Size() == item.Size {
		file, err := os.Open(path)
		if err == nil {
			defer file.Close()
			opened, err := file.Stat()
			if err == nil && os.SameFile(info, opened) && item.verify(file, io.Discard) == nil {
				return true, nil
			}
		}
	}
	return false, issue("media_file_exists", "The attachment destination already exists: "+path)
}

func (p *profile) fetchAttachment(ctx context.Context, route, destination string, item attachment) error {
	if exists, err := item.verifyExisting(destination); exists || err != nil {
		return err
	}
	_, err := p.authorized(ctx, func(a *api, token string) error {
		client := *a.client
		client.Timeout = 5 * time.Minute
		download := api{server: a.server, client: &client}
		response, err := download.request(ctx, http.MethodGet, route, token, "*/*", nil)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		temp, err := os.CreateTemp(filepath.Dir(destination), ".ningbook-media-*")
		if err != nil {
			return issue("media_output_error", fmt.Sprintf("Could not open a temporary attachment file: %v", err))
		}
		defer os.Remove(temp.Name())
		verifyErr := item.verify(response.Body, temp)
		closeErr := temp.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if verifyErr != nil {
			var failure *cliError
			if errors.As(verifyErr, &failure) {
				return failure
			}
			return issue("media_transfer_error", fmt.Sprintf("Could not save attachment %s: %v", item.ID, verifyErr))
		}
		if closeErr != nil {
			return issue("media_output_error", fmt.Sprintf("Could not close attachment file: %v", closeErr))
		}
		// Publish the verified bytes atomically, with exclusive creation of the destination.
		if err := os.Link(temp.Name(), destination); err != nil {
			if errors.Is(err, os.ErrExist) {
				if exists, existingErr := item.verifyExisting(destination); exists || existingErr != nil {
					return existingErr
				}
			}
			return issue("media_output_error", fmt.Sprintf("Could not save attachment at %s: %v", destination, err))
		}
		return nil
	})
	return err
}
