package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchAttachmentsVerifiesBytesAndPreservesExistingFiles(t *testing.T) {
	const good = "example attachment"
	const route = "/cli/notes/" + testGrantID
	item := attachment{
		ID: "Case-A", Kind: "image", State: "ready", Name: "../unsafe.png", MIME: "image/png",
		Size: int64(len(good)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(good))),
	}
	var valid atomic.Bool
	var transfers atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("a", 32) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("version") != "1" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch r.URL.Path {
		case "/api/v1" + route + "/media":
			_ = json.NewEncoder(w).Encode([]attachment{item})
		case "/api/v1" + route + "/media/Case-A/content":
			transfers.Add(1)
			body := strings.Repeat("x", len(good))
			if valid.Load() {
				body = good
			}
			fmt.Fprint(w, body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	p := testProfile(t, server.URL)
	saved, err := p.loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	saved.AccessExpires = time.Now().Add(time.Hour)
	if err := p.saveCredentials(saved); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	o := options{out: io.Discard, errOut: io.Discard, json: true}
	fetch := func() ([]attachment, error) {
		return o.fetchAttachments(t.Context(), p, route, dir, 1)
	}
	_, err = fetch()
	var failure *cliError
	if !errors.As(err, &failure) || failure.Code != "media_checksum_mismatch" {
		t.Fatalf("expected checksum failure, got %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("failed download left files: %v (%v)", files, err)
	}

	valid.Store(true)
	files, err := fetch()
	if err != nil || len(files) != 1 {
		t.Fatalf("expected verified attachment, got %v (%v)", files, err)
	}
	path := filepath.Join(dir, "media-_Case-_A.png")
	if files[0].LocalPath != path || files[0].Name != item.Name {
		t.Fatalf("unexpected attachment result: %v", files)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != good {
		t.Fatalf("invalid file: %q (%v)", data, err)
	}
	if _, err := fetch(); err != nil || transfers.Load() != 2 {
		t.Fatalf("verified file should be reused, got %d transfers (%v)", transfers.Load(), err)
	}
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = fetch()
	if !errors.As(err, &failure) || failure.Code != "media_file_exists" {
		t.Fatalf("expected file conflict, got %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep me" {
		t.Fatalf("existing file changed: %q (%v)", data, err)
	}
}

func TestDiaryRejectsInvalidDateFiltersBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{"--date", "2026-02-30"},
		{"--date", "2026-12-10", "--from", "2026-12-10"},
		{"--from", "2026-12-11", "--to", "2026-12-10"},
	} {
		o := options{out: io.Discard, errOut: io.Discard}
		cmd := newCommand(&o)
		cmd.SetArgs(append([]string{"diary", "list"}, args...))
		var failure *cliError
		err := cmd.Execute()
		if !errors.As(err, &failure) || failure.Code != "invalid_arguments" {
			t.Fatalf("%v: expected argument error, got %v", args, err)
		}
	}
}
