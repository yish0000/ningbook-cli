package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const testGrantID = "c80c4ce1-291a-45cd-ad51-5b37dcf41d16"

func testProfile(t *testing.T, server string) *profile {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "profile-")
	if err != nil {
		t.Fatal(err)
	}
	p := &profile{name: "test", dir: dir, config: profileConfig{Server: server, Store: "file"}}
	if err := p.saveConfig(); err != nil {
		t.Fatal(err)
	}
	if err := p.saveCredentials(credentials{
		AccessToken: strings.Repeat("a", 32), RefreshToken: strings.Repeat("r", 32),
		GrantID: testGrantID, Scope: "notes.read",
		AccessExpires: time.Now().Add(-time.Minute), GrantExpires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConcurrentReadsRotateRefreshOnce(t *testing.T) {
	access := strings.Repeat("b", 32)
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/auth/token":
			var payload map[string]string
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["refresh_token"] != strings.Repeat("r", 32) || refreshes.Add(1) != 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			time.Sleep(30 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(tokenResponse{
				AccessToken: access, RefreshToken: strings.Repeat("s", 32), ExpiresIn: 900,
				GrantID: testGrantID, GrantExpires: time.Now().Add(time.Hour),
				Scope: "notes.read", TokenType: "Bearer",
			})
		case "/api/v1/cli/notebooks":
			if r.Header.Get("Authorization") != "Bearer "+access {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"items":[],"next_after":null}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	p := testProfile(t, server.URL)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			var result collection
			if _, err := p.get(t.Context(), "/cli/notebooks", &result); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if refreshes.Load() != 1 {
		t.Fatalf("got %d refresh attempts, want 1", refreshes.Load())
	}
}

func TestRefreshWithUnknownResultCannotBeReplayed(t *testing.T) {
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshes.Add(1)
		fmt.Fprint(w, "{")
	}))
	defer server.Close()
	p := testProfile(t, server.URL)
	for range 2 {
		_, err := p.authorize(t.Context(), newAPI(server.URL), credentials{})
		var failure *cliError
		if !errors.As(err, &failure) || failure.Code != "auth_required" {
			t.Fatalf("got %v, want auth_required", err)
		}
	}
	if refreshes.Load() != 1 {
		t.Fatalf("got %d refresh attempts, want 1", refreshes.Load())
	}
}

func TestSecretRedirectAndVerificationOrigin(t *testing.T) {
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Store(true)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	a := newAPI(server.URL)
	_, err := a.exchange(context.Background(), "device_code", strings.Repeat("d", 32))
	if err == nil || followed.Load() {
		t.Fatal("the secret exchange should fail without following the redirect")
	}
	for _, address := range []string{target.URL + "/cli/", server.URL + "/cli/?code=example", server.URL + "/other/"} {
		if a.canOpenVerificationPage(address) {
			t.Fatalf("unexpected verification address %q accepted", address)
		}
	}
	if !a.canOpenVerificationPage(server.URL + "/cli/") {
		t.Fatal("valid verification page rejected")
	}
}

func TestUntrustedTerminalContentIsEscapedInJSON(t *testing.T) {
	const note = "example\n\x1b[31mred"
	if got := terminalText(note, true); got != "example\n [31mred" {
		t.Fatalf("unexpected terminal text: %q", got)
	}
	var out bytes.Buffer
	o := &options{out: &out, json: true}
	text := note
	if err := o.printJSON(noteContent{entry: entry{ID: "test"}, recordBody: recordBody{Text: &text}}); err != nil {
		t.Fatal(err)
	}
	var result map[string]string
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result["id"] != "test" ||
		result["text"] != note || bytes.Contains(out.Bytes(), []byte{27}) {
		t.Fatalf("JSON must preserve note content without raw escape characters: %q", out.String())
	}
}

func TestCredentialsBoundToServer(t *testing.T) {
	p := testProfile(t, "https://first.example")
	oldConfig := *p
	p.config.Server = "https://second.example"
	if err := p.saveConfig(); err != nil {
		t.Fatal(err)
	}
	if err := p.saveCredentials(credentials{
		AccessToken: strings.Repeat("b", 32), RefreshToken: strings.Repeat("s", 32),
		GrantID: testGrantID, Scope: "notes.read",
		AccessExpires: time.Now().Add(time.Minute), GrantExpires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	_, err := oldConfig.loadCredentials()
	var failure *cliError
	if !errors.As(err, &failure) || failure.Code != "profile_changed" {
		t.Fatalf("got %v, want profile_changed", err)
	}
}

func TestSSHDoesNotSignUnrelatedChallenge(t *testing.T) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := ssh.FingerprintSHA256(signer.PublicKey())
	var signed atomic.Bool
	key := sshSigningKey{key: signer.PublicKey(), sign: func([]byte) (*ssh.Signature, error) {
		signed.Store(true)
		return nil, errors.New("unexpected signing")
	}}
	nonce := strings.Repeat("n", 43)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cli/auth/ssh/challenge" {
			t.Error("unexpected request after challenge")
		}
		message, err := json.Marshal(sshChallengeMessage{
			Origin: "https://another.example", Purpose: sshNamespace,
			GrantID: testGrantID, Fingerprint: fingerprint, Nonce: nonce,
			ExpiresAt: time.Now().Add(time.Minute).Unix(),
		})
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(sshChallenge{
			ID: nonce, Message: base64.StdEncoding.EncodeToString(message),
		})
	}))
	defer server.Close()
	_, err = newAPI(server.URL).sshToken(t.Context(), profileConfig{
		Server: server.URL, SSHGrant: testGrantID, SSHFingerprint: fingerprint,
	}, key)
	var failure *cliError
	if !errors.As(err, &failure) || failure.Code != "invalid_response" || signed.Load() {
		t.Fatalf("unrelated challenge must be rejected before signing: %v", err)
	}
}
