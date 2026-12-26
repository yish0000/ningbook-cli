package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const defaultServer = "https://ningbook.1ning.online"

var errorCode = regexp.MustCompile("^[a-z][a-z0-9_]{0,79}$")
var uuid = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

type cliError struct {
	Code           string        `json:"code"`
	Message        string        `json:"message"`
	RequestID      string        `json:"request_id,omitempty"`
	WriteRequestID string        `json:"write_request_id,omitempty"`
	Status         int           `json:"-"`
	RetryIn        time.Duration `json:"-"`
}

func (e *cliError) Error() string {
	return e.Message
}

func issue(code, message string) *cliError {
	return &cliError{Code: code, Message: message}
}

func usage(message string) *cliError {
	return issue("invalid_arguments", message)
}

func needLogin() *cliError {
	return issue("auth_required", "Run ningbook-cli auth login for this profile.")
}

func reportError(out io.Writer, asJSON bool, err error) int {
	var failure *cliError
	if !errors.As(err, &failure) {
		failure = issue("invalid_arguments", err.Error())
	} else {
		copy := *failure
		failure = &copy
	}
	if errors.Is(err, context.Canceled) {
		failure = issue("cancelled", "Operation cancelled.")
	}
	var writeError *writeFailure
	if errors.As(err, &writeError) {
		failure.WriteRequestID = writeError.requestID
	}
	failure.Message = terminalText(failure.Message, false)
	if asJSON {
		_ = json.NewEncoder(out).Encode(struct {
			Error *cliError `json:"error"`
		}{failure})
	} else {
		fmt.Fprintf(out, "%s: %s", failure.Code, failure.Message)
		if failure.RequestID != "" {
			fmt.Fprintf(out, " (request %s)", failure.RequestID)
		}
		fmt.Fprintln(out)
		if failure.WriteRequestID != "" {
			fmt.Fprintln(out, "Write request ID:", failure.WriteRequestID)
		}
	}
	switch {
	case failure.Code == "invalid_arguments":
		return 2
	case failure.Code == "auth_required", failure.Code == "access_denied",
		failure.Code == "expired_token", failure.Status == http.StatusUnauthorized:
		return 3
	case failure.Status == http.StatusNotFound, failure.Status == http.StatusForbidden:
		return 4
	case failure.Code == "cancelled":
		return 130
	default:
		return 1
	}
}

type api struct {
	server string
	client *http.Client
}

func serverOrigin(value string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return "", usage("Use a server origin such as " + defaultServer + ".")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost")) {
		return "", usage("The server must use HTTPS. HTTP is supported for local loopback only.")
	}
	hostPort := strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		hostPort = strings.TrimSuffix(hostPort, ":"+u.Port())
	}
	return u.Scheme + "://" + hostPort, nil
}

func newAPI(server string) *api {
	return &api{server: server, client: &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (a *api) call(ctx context.Context, method, path, token string, payload, data any) error {
	resp, err := a.request(ctx, method, path, token, "application/json", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	const maxResponseBytes = 64 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes || json.Unmarshal(raw, data) != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return issue("invalid_response", "NingBook returned an unreadable response.")
	}
	return nil
}

func (a *api) request(ctx context.Context, method, path, token, accept string, payload any) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, issue("invalid_request", "Could not encode the request.")
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.server+"/api/v1"+path, body)
	if err != nil {
		return nil, usage("Could not construct the request URL.")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "ningbook-cli/"+version)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, issue("network_error", "Could not reach NingBook. Check the server URL and connection.")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, responseError(resp)
	}
	return resp, nil
}

func responseError(resp *http.Response) *cliError {
	failure := issue("http_"+strconv.Itoa(resp.StatusCode), "NingBook returned HTTP "+strconv.Itoa(resp.StatusCode)+".")
	failure.Status = resp.StatusCode
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		failure.Message = needLogin().Message
	case http.StatusNotFound:
		failure.Message = "The resource is unavailable within the current authorization."
	case http.StatusTooManyRequests:
		failure.Message = "Too many requests. Try again later."
	}
	seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32)
	if err == nil && seconds > 0 {
		failure.RetryIn = time.Duration(seconds) * time.Second
	}
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&envelope) == nil {
		if errorCode.MatchString(envelope.Error.Code) {
			failure.Code = envelope.Error.Code
		}
		if uuid.MatchString(envelope.Error.RequestID) {
			failure.RequestID = envelope.Error.RequestID
		}
	}
	switch failure.Code {
	case "cli_diary_not_granted":
		failure.Message = "This CLI grant cannot read diaries. Enable diary access in a new authorization."
	case "cli_media_not_granted":
		failure.Message = "This CLI grant cannot download attachments. Enable attachment access in a new authorization."
	case "cli_record_changed":
		failure.Message = "The record changed during download. Run the command again for its current version."
	case "cli_markdown_too_large":
		failure.Message = "The Markdown output is too large. Retry with --format text."
	case "cli_write_not_granted":
		failure.Message = "Grant this operation in the browser CLI authorization page."
	case "cli_invalid_media_reference":
		failure.Message = "The input can reuse only attachments already referenced by the target record."
	case "cli_unsupported_document":
		failure.Message = "This operation is available for text records."
	case "cli_invalid_block_index":
		failure.Message = "The block number is outside the selected record version."
	case "version_conflict":
		failure.Message = "The record changed. Read the current version before retrying."
	case "cli_request_conflict":
		failure.Message = "This write request ID was already used for different input."
	case "media_pending":
		failure.Message = "An attachment has not finished syncing. Try again once it is available."
	}
	return failure
}
