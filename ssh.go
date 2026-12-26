package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const sshNamespace = "ningbook-cli-auth-v1"

var sshFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

type sshChallenge struct {
	ID      string `json:"challenge_id"`
	Message string `json:"message"`
}

type sshChallengeMessage struct {
	Origin      string `json:"origin"`
	Purpose     string `json:"purpose"`
	GrantID     string `json:"grant_id"`
	Fingerprint string `json:"fingerprint"`
	Nonce       string `json:"nonce"`
	ExpiresAt   int64  `json:"expires_at"`
}

type sshSigningKey struct {
	key  ssh.PublicKey
	sign func([]byte) (*ssh.Signature, error)
}

func loadSSHKey(path string) (sshSigningKey, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return sshSigningKey{}, issue("ssh_key_unavailable", "Could not read the specified SSH key file.")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return sshSigningKey{}, issue("ssh_key_unavailable", "Could not read the specified SSH key file.")
	}
	if public, comment, options, rest, err := ssh.ParseAuthorizedKey(data); err == nil {
		if public.Type() != ssh.KeyAlgoED25519 || len(options) != 0 ||
			len(bytes.TrimSpace(rest)) != 0 || strings.ContainsAny(comment, "\r\n") {
			return sshSigningKey{}, issue("invalid_ssh_key", "Use one OpenSSH Ed25519 public key.")
		}
		return sshSigningKey{key: public}, nil
	}
	if err := checkPrivate(path, false); err != nil {
		return sshSigningKey{}, issue("ssh_key_unavailable", "The private key file needs private permissions. You can also use its .pub file with ssh-agent.")
	}
	signer, err := ssh.ParsePrivateKey(data)
	var passphrase *ssh.PassphraseMissingError
	if errors.As(err, &passphrase) {
		return sshSigningKey{}, issue("ssh_key_locked", "Load the private key into ssh-agent, then pass its .pub file with --key.")
	}
	if err != nil || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return sshSigningKey{}, issue("invalid_ssh_key", "Use an OpenSSH Ed25519 key.")
	}
	return sshSigningKey{key: signer.PublicKey(), sign: func(data []byte) (*ssh.Signature, error) {
		return signer.Sign(rand.Reader, data)
	}}, nil
}

func signWithAgent(ctx context.Context, key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := dialSSHAgent(ctx)
	if err != nil {
		return nil, issue("ssh_agent_unavailable", "Could not connect to ssh-agent.")
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, issue("ssh_agent_unavailable", "Could not set a deadline for ssh-agent.")
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	signature, err := agent.NewClient(conn).Sign(key, data)
	if err != nil {
		return nil, issue("ssh_sign_failed", "ssh-agent could not sign. Make sure it has unlocked this key.")
	}
	return signature, nil
}

func (s sshSigningKey) signChallenge(ctx context.Context, message []byte) (string, error) {
	hash := sha512.Sum512(message)
	const hashName = "sha512"
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace string
		Reserved  string
		Algorithm string
		Hash      []byte
	}{sshNamespace, "", hashName, hash[:]})...)
	var signature *ssh.Signature
	var err error
	if s.sign == nil {
		signature, err = signWithAgent(ctx, s.key, signed)
	} else {
		signature, err = s.sign(signed)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var failure *cliError
		if errors.As(err, &failure) {
			return "", err
		}
		return "", issue("ssh_sign_failed", "The local key could not sign the challenge.")
	}
	if signature.Format != ssh.KeyAlgoED25519 || s.key.Verify(signed, signature) != nil {
		return "", issue("ssh_sign_failed", "The signer returned an invalid Ed25519 signature.")
	}
	blob := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		Algorithm string
		Signature []byte
	}{1, s.key.Marshal(), sshNamespace, "", hashName, ssh.Marshal(signature)})...)
	encoded := base64.StdEncoding.EncodeToString(blob)
	var armored strings.Builder
	armored.WriteString("-----BEGIN SSH SIGNATURE-----\n")
	for len(encoded) > 70 {
		armored.WriteString(encoded[:70] + "\n")
		encoded = encoded[70:]
	}
	armored.WriteString(encoded + "\n-----END SSH SIGNATURE-----\n")
	return armored.String(), nil
}

func (a *api) sshToken(ctx context.Context, config profileConfig, key sshSigningKey) (credentials, error) {
	if ssh.FingerprintSHA256(key.key) != config.SSHFingerprint {
		return credentials{}, issue("ssh_key_changed", "The configured key fingerprint changed. Select the registered key.")
	}
	var challenge sshChallenge
	err := a.call(ctx, http.MethodPost, "/cli/auth/ssh/challenge", "", map[string]string{
		"grant_id": config.SSHGrant, "fingerprint": config.SSHFingerprint,
	}, &challenge)
	if err != nil {
		return credentials{}, sshAuthError(err)
	}
	var details sshChallengeMessage
	message, err := base64.StdEncoding.DecodeString(challenge.Message)
	if err != nil || len(message) > 4096 || json.Unmarshal(message, &details) != nil ||
		!tokenValue.MatchString(challenge.ID) || details.Nonce != challenge.ID ||
		details.Origin != a.server || details.Purpose != sshNamespace ||
		details.GrantID != config.SSHGrant || details.Fingerprint != config.SSHFingerprint ||
		details.ExpiresAt < time.Now().Add(-30*time.Second).Unix() ||
		details.ExpiresAt > time.Now().Add(2*time.Minute).Unix() {
		return credentials{}, issue("invalid_response", "NingBook returned an invalid SSH authorization challenge.")
	}
	signature, err := key.signChallenge(ctx, message)
	if err != nil {
		return credentials{}, err
	}
	var response tokenResponse
	err = a.call(ctx, http.MethodPost, "/cli/auth/ssh/exchange", "", map[string]string{
		"challenge_id": challenge.ID, "signature": signature,
	}, &response)
	if err != nil {
		return credentials{}, sshAuthError(err)
	}
	saved := credentials{
		AccessToken: response.AccessToken, GrantID: response.GrantID, Scope: response.Scope,
		GrantExpires: response.GrantExpires, AccessExpires: time.Now().Add(time.Duration(response.ExpiresIn) * time.Second),
	}
	if response.ExpiresIn <= 0 || response.ExpiresIn > 86400 || response.RefreshToken != "" ||
		response.TokenType != "Bearer" || saved.GrantID != config.SSHGrant ||
		!strings.HasPrefix(saved.AccessToken, "cs_") || !saved.valid() {
		return credentials{}, issue("invalid_response", "NingBook returned invalid SSH access credentials.")
	}
	return saved, nil
}

func sshAuthError(err error) error {
	var failure *cliError
	if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
		copy := *failure
		copy.Message = "The SSH authorization is unavailable. Check the grant and public key in NingBook's CLI access page."
		return &copy
	}
	return err
}

func (p *profile) configureSSH(ctx context.Context, grant, path string) (credentials, error) {
	if !uuid.MatchString(grant) || path == "" {
		return credentials{}, usage("Provide a grant UUID and a key file with --grant-id and --key.")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return credentials{}, usage("Could not resolve the SSH key path.")
	}
	key, err := loadSSHKey(path)
	if err != nil {
		return credentials{}, err
	}
	wanted := p.config
	wanted.SSHGrant = strings.ToLower(grant)
	wanted.SSHKey = path
	wanted.SSHFingerprint = ssh.FingerprintSHA256(key.key)
	if p.configured && p.config != wanted {
		return credentials{}, usage("Use a new profile or log out before changing this profile's SSH authorization.")
	}
	p.config = wanted
	unlock, err := p.lock(ctx)
	if err != nil {
		return credentials{}, err
	}
	defer unlock()
	if err := p.checkConfig(); err != nil {
		return credentials{}, err
	}
	saved, err := newAPI(p.config.Server).sshToken(ctx, p.config, key)
	if err != nil {
		return credentials{}, err
	}
	if err := p.saveConfig(); err != nil {
		return credentials{}, err
	}
	return saved, p.saveCredentials(saved)
}

func (p *profile) authorizeSSH(ctx context.Context, a *api, rejected credentials) (credentials, error) {
	reusable := func(saved credentials, err error) bool {
		return err == nil && saved.AccessToken != rejected.AccessToken &&
			saved.AccessExpires.After(time.Now().Add(10*time.Second))
	}
	if saved, err := p.loadCredentials(); reusable(saved, err) {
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
	if saved, err := p.loadCredentials(); reusable(saved, err) {
		return saved, nil
	}
	key, err := loadSSHKey(p.config.SSHKey)
	if err != nil {
		return credentials{}, err
	}
	saved, err := a.sshToken(ctx, p.config, key)
	if err != nil {
		return credentials{}, err
	}
	return saved, p.saveCredentials(saved)
}

func agentSocket() string {
	return os.Getenv("SSH_AUTH_SOCK")
}
