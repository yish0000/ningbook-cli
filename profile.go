package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/gofrs/flock"
	"github.com/zalando/go-keyring"
)

const keyringService = "ningbook-cli"

var profileName = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")

type profileConfig struct {
	Server         string `json:"server"`
	Store          string `json:"credential_store"`
	SSHGrant       string `json:"ssh_grant_id,omitempty"`
	SSHKey         string `json:"ssh_key_path,omitempty"`
	SSHFingerprint string `json:"ssh_fingerprint,omitempty"`
}

type profile struct {
	name       string
	dir        string
	config     profileConfig
	configured bool
}

type credentials struct {
	Server        string    `json:"server"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	AccessExpires time.Time `json:"access_expires_at"`
	GrantExpires  time.Time `json:"grant_expires_at"`
	GrantID       string    `json:"grant_id"`
	Scope         string    `json:"scope"`
}

func selectProfile(name, server, store string) (*profile, error) {
	if !profileName.MatchString(name) {
		return nil, usage("Use a profile name with lowercase letters, digits, underscores or hyphens.")
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, storageFailure("Could not locate the user configuration directory.")
	}
	p := &profile{name: name, dir: filepath.Join(root, "ningbook-cli", "profile-"+name)}
	if err = p.readConfig(); err != nil {
		return nil, err
	}
	if server != "" {
		server, err = serverOrigin(server)
		if err != nil {
			return nil, err
		}
		if p.configured && p.config.Server != server {
			return nil, usage("This profile is configured for another server. Use a different profile.")
		}
		p.config.Server = server
	}
	if store != "" {
		if !validStore(store) {
			return nil, usage("Choose keyring or file for --credential-store.")
		}
		if p.configured && p.config.Store != store {
			return nil, usage("This profile uses another credential store. Log out or use a different profile.")
		}
		p.config.Store = store
	}
	return p, nil
}

func validStore(value string) bool {
	return value == "file" || value == "keyring"
}

func storageFailure(message string) *cliError {
	return issue("credential_storage", message)
}

func (p *profile) readConfig() error {
	raw, err := readPrivateFile(p.dir, "profile.json")
	if errors.Is(err, os.ErrNotExist) {
		p.config = profileConfig{Server: defaultServer, Store: "keyring"}
		p.configured = false
		return nil
	}
	if err != nil {
		return storageFailure("Could not read the profile configuration.")
	}
	if json.Unmarshal(raw, &p.config) != nil || !validStore(p.config.Store) {
		return storageFailure("The profile configuration is invalid.")
	}
	if p.config.SSHGrant != "" || p.config.SSHKey != "" || p.config.SSHFingerprint != "" {
		if !uuid.MatchString(p.config.SSHGrant) || !filepath.IsAbs(p.config.SSHKey) ||
			!sshFingerprint.MatchString(p.config.SSHFingerprint) {
			return storageFailure("The profile SSH configuration is invalid.")
		}
	}
	origin, err := serverOrigin(p.config.Server)
	if err != nil || origin != p.config.Server {
		return storageFailure("The profile contains an invalid server origin.")
	}
	p.configured = true
	return nil
}

func (p *profile) lock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(p.dir, 0700); err != nil || checkPrivate(p.dir, true) != nil {
		return nil, storageFailure("Could not open a private configuration directory.")
	}
	lock := flock.New(filepath.Join(p.dir, "profile.lock"))
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	locked, err := lock.TryLockContext(wait, 100*time.Millisecond)
	if !locked || err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, issue("profile_busy", "Another command is updating this profile. Try again.")
		}
		return nil, storageFailure("Could not lock the profile.")
	}
	return func() { _ = lock.Unlock() }, nil
}

func (p *profile) checkConfig() error {
	current := &profile{dir: p.dir}
	if err := current.readConfig(); err != nil {
		return err
	}
	if (current.configured && current.config != p.config) || (p.configured && !current.configured) {
		return issue("profile_changed", "The profile changed during this command. Retry the command.")
	}
	return nil
}

func (p *profile) saveConfig() error {
	raw, err := json.Marshal(p.config)
	if err != nil || writePrivateFile(p.dir, "profile.json", raw) != nil {
		return storageFailure("Could not save the profile configuration.")
	}
	p.configured = true
	return nil
}

func (p *profile) keyringEntry() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(p.dir+"\x00"+p.config.Server)))
}

func (p *profile) loadCredentials() (credentials, error) {
	var raw []byte
	var err error
	if p.config.Store == "file" {
		raw, err = readPrivateFile(p.dir, "credentials.json")
	} else {
		value, failure := keyring.Get(keyringService, p.keyringEntry())
		raw, err = []byte(value), failure
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, keyring.ErrNotFound) {
		return credentials{}, needLogin()
	}
	if err != nil {
		return credentials{}, p.storeError()
	}
	var saved credentials
	if json.Unmarshal(raw, &saved) != nil || !saved.valid() {
		return credentials{}, storageFailure("Credentials are invalid. Run ningbook-cli auth login again.")
	}
	if saved.Server != p.config.Server {
		return credentials{}, issue("profile_changed", "The profile changed during this command. Retry the command.")
	}
	if p.config.SSHGrant != "" && saved.GrantID != p.config.SSHGrant {
		return credentials{}, issue("profile_changed", "The profile SSH authorization changed. Retry the command.")
	}
	return saved, nil
}

func (p *profile) saveCredentials(saved credentials) error {
	saved.Server = p.config.Server
	raw, err := json.Marshal(saved)
	if err != nil {
		return p.storeError()
	}
	if p.config.Store == "file" {
		if err := writePrivateFile(p.dir, "credentials.json", raw); err != nil {
			return p.storeError()
		}
	} else if err := keyring.Set(keyringService, p.keyringEntry(), string(raw)); err != nil {
		return p.storeError()
	}
	return nil
}

func (p *profile) removeCredentials() error {
	var err error
	if p.config.Store == "file" {
		err = os.Remove(filepath.Join(p.dir, "credentials.json"))
	} else {
		err = keyring.Delete(keyringService, p.keyringEntry())
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, keyring.ErrNotFound) {
		return p.storeError()
	}
	if err := os.Remove(filepath.Join(p.dir, "profile.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return storageFailure("Could not remove the profile configuration.")
	}
	return nil
}

func (p *profile) storeError() error {
	if p.config.Store == "file" {
		return storageFailure("Could not access the private credential file. Check its owner and permissions.")
	}
	return storageFailure("Could not access the system keyring. On a headless machine use auth login --credential-store file with a new profile.")
}

func checkPrivate(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) ||
		(runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return os.ErrPermission
	}
	return nil
}

func readPrivateFile(dir, name string) ([]byte, error) {
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if err := checkPrivate(path, false); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func writePrivateFile(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".ningbook-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	return replaceFile(tmp.Name(), filepath.Join(dir, name))
}
