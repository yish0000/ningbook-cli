package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/zalando/go-keyring"
)

var shortCode = regexp.MustCompile("^[A-Z0-9]{4}-[A-Z0-9]{4}$")
var tokenValue = regexp.MustCompile("^[a-zA-Z0-9_-]{20,128}$")

type deviceAuthorization struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type tokenResponse struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresIn    int       `json:"expires_in"`
	GrantExpires time.Time `json:"grant_expires_at"`
	GrantID      string    `json:"grant_id"`
	Scope        string    `json:"scope"`
	TokenType    string    `json:"token_type"`
}

func (c credentials) valid() bool {
	return tokenValue.MatchString(c.AccessToken) &&
		(c.RefreshToken == "" || tokenValue.MatchString(c.RefreshToken)) &&
		uuid.MatchString(c.GrantID) && c.Scope == "notes.read" &&
		!c.AccessExpires.IsZero() && (!c.GrantExpires.IsZero() || strings.HasPrefix(c.AccessToken, "cs_"))
}

func (a *api) exchange(ctx context.Context, field, secret string) (credentials, error) {
	var response tokenResponse
	err := a.call(ctx, http.MethodPost, "/cli/auth/token", "", map[string]string{field: secret}, &response)
	if err != nil {
		return credentials{}, err
	}
	now := time.Now()
	c := credentials{
		AccessToken: response.AccessToken, RefreshToken: response.RefreshToken,
		GrantExpires: response.GrantExpires, GrantID: response.GrantID, Scope: response.Scope,
	}
	if response.ExpiresIn <= 0 || response.ExpiresIn > 86400 || c.RefreshToken == "" ||
		!strings.EqualFold(response.TokenType, "Bearer") || !c.GrantExpires.After(now) {
		return credentials{}, issue("invalid_response", "NingBook returned invalid token metadata.")
	}
	c.AccessExpires = now.Add(time.Duration(response.ExpiresIn) * time.Second)
	if !c.valid() {
		return credentials{}, issue("invalid_response", "NingBook returned invalid credentials.")
	}
	return c, nil
}

func (a *api) canOpenVerificationPage(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.EscapedPath() != "/cli/" {
		return false
	}
	u.Path, u.RawPath = "", ""
	origin, err := serverOrigin(u.String())
	return err == nil && origin == a.server
}

func (p *profile) login(ctx context.Context, out io.Writer, name string, noBrowser bool) (credentials, error) {
	if p.config.SSHGrant != "" {
		return credentials{}, usage("Use a different profile or log out before switching to browser authorization.")
	}
	unlock, err := p.lock(ctx)
	if err != nil {
		return credentials{}, err
	}
	defer unlock()
	if err := p.checkConfig(); err != nil {
		return credentials{}, err
	}
	if p.config.Store == "keyring" {
		if _, err := keyring.Get(keyringService, p.keyringEntry()); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return credentials{}, p.storeError()
		}
	}
	a := newAPI(p.config.Server)
	var device deviceAuthorization
	err = a.call(ctx, http.MethodPost, "/cli/auth/device", "", map[string]string{"device_name": name}, &device)
	if err != nil {
		return credentials{}, err
	}
	if !tokenValue.MatchString(device.DeviceCode) || !shortCode.MatchString(device.UserCode) ||
		device.ExpiresIn <= 0 || device.ExpiresIn > 3600 || device.Interval <= 0 ||
		device.Interval > device.ExpiresIn || !a.canOpenVerificationPage(device.VerificationURL) {
		return credentials{}, issue("invalid_response", "NingBook returned an invalid device authorization.")
	}
	fmt.Fprintf(out, "Open %s and enter code %s.\n", device.VerificationURL, device.UserCode)
	if !noBrowser {
		openBrowser(device.VerificationURL)
	}
	pollCtx, cancel := context.WithTimeout(ctx, time.Duration(device.ExpiresIn)*time.Second)
	defer cancel()
	saved, err := a.pollDevice(pollCtx, device)
	if err != nil {
		return credentials{}, err
	}
	if err := p.saveConfig(); err != nil {
		return credentials{}, err
	}
	if err := p.saveCredentials(saved); err != nil {
		return credentials{}, err
	}
	return saved, nil
}

func (a *api) pollDevice(ctx context.Context, device deviceAuthorization) (credentials, error) {
	interval := time.Duration(device.Interval) * time.Second
	wait := time.Duration(0)
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return credentials{}, issue("expired_token", "The code expired. Run ningbook-cli auth login again.")
			}
			return credentials{}, ctx.Err()
		case <-timer.C:
		}
		result, err := a.exchange(ctx, "device_code", device.DeviceCode)
		if err == nil {
			return result, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return credentials{}, issue("expired_token", "The code expired. Run ningbook-cli auth login again.")
		}
		var failure *cliError
		if !errors.As(err, &failure) {
			return credentials{}, err
		}
		switch {
		case failure.Code == "authorization_pending":
			wait = interval
		case failure.Code == "slow_down":
			interval = max(interval+5*time.Second, failure.RetryIn)
			wait = interval
		case failure.Status == http.StatusTooManyRequests:
			wait = max(interval, failure.RetryIn)
		case failure.Code == "access_denied":
			failure.Message = "The browser declined the authorization."
			return credentials{}, failure
		case failure.Code == "expired_token":
			failure.Message = "The code expired or was already used. Run ningbook-cli auth login again."
			return credentials{}, failure
		default:
			return credentials{}, err
		}
	}
}

func openBrowser(address string) {
	var args []string
	switch runtime.GOOS {
	case "windows":
		args = []string{"rundll32", "url.dll,FileProtocolHandler", address}
	case "darwin":
		args = []string{"open", address}
	default:
		if _, err := exec.LookPath("wslview"); err == nil && os.Getenv("WSL_DISTRO_NAME") != "" {
			args = []string{"wslview", address}
		} else {
			args = []string{"xdg-open", address}
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func (p *profile) authorize(ctx context.Context, a *api, rejected credentials) (credentials, error) {
	if !p.configured {
		return credentials{}, needLogin()
	}
	if p.config.SSHGrant != "" {
		return p.authorizeSSH(ctx, a, rejected)
	}
	saved, err := p.loadCredentials()
	if err != nil {
		return credentials{}, err
	}
	if rejected.GrantID != "" && rejected.GrantID != saved.GrantID {
		return credentials{}, issue("profile_changed", "The profile authorization changed. Retry the command.")
	}
	if saved.GrantExpires.After(time.Now()) && saved.AccessExpires.After(time.Now().Add(10*time.Second)) &&
		saved.AccessToken != rejected.AccessToken {
		return saved, nil
	}
	unlock, err := p.lock(ctx)
	if err != nil {
		return credentials{}, err
	}
	defer unlock()
	if err := p.checkConfig(); err != nil {
		return credentials{}, err
	}
	latest, err := p.loadCredentials()
	if err != nil {
		return credentials{}, err
	}
	if latest.GrantID != saved.GrantID {
		return credentials{}, issue("profile_changed", "The profile authorization changed. Retry the command.")
	}
	saved = latest
	if !saved.GrantExpires.After(time.Now()) {
		return credentials{}, needLogin()
	}
	if saved.AccessExpires.After(time.Now().Add(10*time.Second)) && saved.AccessToken != rejected.AccessToken {
		return saved, nil
	}
	if saved.RefreshToken == "" {
		return credentials{}, needLogin()
	}
	// A refresh token is single-use. Clear it before the request so an interrupted
	// process cannot replay it after the server has rotated the token.
	pending := saved
	pending.RefreshToken = ""
	if err := p.saveCredentials(pending); err != nil {
		return credentials{}, err
	}
	fresh, err := a.exchange(ctx, "refresh_token", saved.RefreshToken)
	if err != nil {
		var failure *cliError
		if errors.As(err, &failure) && failure.Status == http.StatusTooManyRequests {
			// The rate limiter runs before token rotation.
			if err := p.saveCredentials(saved); err != nil {
				return credentials{}, err
			}
			return credentials{}, failure
		}
		if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
			required := needLogin()
			required.RequestID = failure.RequestID
			return credentials{}, required
		}
		if ctx.Err() != nil {
			return credentials{}, ctx.Err()
		}
		return credentials{}, issue("auth_required", "Refresh could not be confirmed. Run ningbook-cli auth login again.")
	}
	if fresh.GrantID != saved.GrantID {
		return credentials{}, issue("auth_required", "The authorization changed. Run ningbook-cli auth login again.")
	}
	if err := p.saveCredentials(fresh); err != nil {
		return credentials{}, err
	}
	return fresh, nil
}

func (p *profile) get(ctx context.Context, path string, data any) (credentials, error) {
	return p.authorized(ctx, func(a *api, token string) error {
		return a.call(ctx, http.MethodGet, path, token, nil, data)
	})
}

func (p *profile) authorized(ctx context.Context, call func(*api, string) error) (credentials, error) {
	a := newAPI(p.config.Server)
	saved, err := p.authorize(ctx, a, credentials{})
	if err != nil {
		return credentials{}, err
	}
	err = call(a, saved.AccessToken)
	var failure *cliError
	if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
		saved, err = p.authorize(ctx, a, saved)
		if err != nil {
			return credentials{}, err
		}
		err = call(a, saved.AccessToken)
	}
	return saved, err
}
