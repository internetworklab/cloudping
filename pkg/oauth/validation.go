package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxURLBytes            = 8192
	maxBodyBytes           = 16 * 1024
	maxStateBytes          = 512
	userCodeLength         = 10
	userCodeAlphabet       = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	authorizationCodeGrant = "authorization_code"
	deviceCodeGrant        = "urn:ietf:params:oauth:grant-type:device_code"
)

var (
	errAuthorizationNotPending = errors.New("OAuth authorization request is not pending")
	errDeviceNotPending        = errors.New("OAuth device authorization is not pending")
	errDeviceStateChanged      = errors.New("OAuth device authorization changed")
	errInvalidScope            = errors.New("scope is invalid")
	errUnsupportedResponseType = errors.New("response_type must be code")
)

type authorizeParams struct {
	RedirectURI   string
	State         string
	CodeChallenge string
}

func normalizeOrigin(raw string) (string, error) {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.Contains(raw, "#") {
		return "", fmt.Errorf("OAuth origin is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("OAuth origin must be an absolute HTTP(S) URL without userinfo")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("OAuth origin scheme must be http or https")
	}
	if (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("OAuth origin cannot contain a path, query, or fragment")
	}
	port := u.Port()
	if port != "" {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return "", fmt.Errorf("OAuth origin port is invalid")
		}
		if (u.Scheme == "https" && portNumber == 443) || (u.Scheme == "http" && portNumber == 80) {
			port = ""
		}
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", fmt.Errorf("OAuth origin hostname is required")
	}
	if u.Scheme == "http" && hostname != "localhost" {
		ip := net.ParseIP(hostname)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("OAuth HTTP origin must use a loopback host")
		}
	}
	if port != "" {
		u.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		u.Host = "[" + hostname + "]"
	} else {
		u.Host = hostname
	}
	u.Path, u.RawPath = "", ""
	return u.String(), nil
}

func validateLoopbackRedirect(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.Contains(raw, "#") {
		return errors.New("redirect_uri is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Opaque != "" || u.User != nil {
		return errors.New("redirect_uri must be an absolute URL without userinfo")
	}
	if u.Scheme != "http" || u.Host == "" {
		return errors.New("redirect_uri must use HTTP with an explicit loopback IP")
	}
	if u.Path != "/callback" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("redirect_uri must use exactly /callback without query or fragment")
	}
	hostname := u.Hostname()
	ip := net.ParseIP(hostname)
	if ip == nil || !ip.IsLoopback() || (hostname != "127.0.0.1" && hostname != "::1") {
		return errors.New("redirect_uri host must be 127.0.0.1 or ::1")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return errors.New("redirect_uri must have an explicit valid port")
	}
	return nil
}

func validPKCEValue(value string) bool {
	if len(value) < 43 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-._~", r)) {
			return false
		}
	}
	return true
}

func validateAuthorizeQuery(rawQuery string) (authorizeParams, error) {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return authorizeParams{}, errors.New("query string is invalid")
	}
	if len(values["client_id"]) != 1 || values.Get("client_id") != ClientID {
		return authorizeParams{}, errors.New("client_id is invalid")
	}
	if len(values["redirect_uri"]) != 1 || values.Get("redirect_uri") == "" {
		return authorizeParams{}, errors.New("redirect_uri must be present exactly once")
	}
	redirectURI := values.Get("redirect_uri")
	if err := validateLoopbackRedirect(redirectURI); err != nil {
		return authorizeParams{}, err
	}
	if len(values["state"]) != 1 || values.Get("state") == "" {
		return authorizeParams{}, errors.New("state must be present exactly once")
	}
	state := values.Get("state")
	if len(state) > maxStateBytes || !utf8.ValidString(state) {
		return authorizeParams{}, errors.New("state is invalid")
	}
	for _, r := range state {
		if unicode.IsControl(r) {
			return authorizeParams{}, errors.New("state cannot contain control characters")
		}
	}
	params := authorizeParams{RedirectURI: redirectURI, State: state}
	allowed := map[string]bool{"response_type": true, "client_id": true, "redirect_uri": true, "state": true, "scope": true, "code_challenge": true, "code_challenge_method": true}
	if err := rejectUnknownValues(values, allowed); err != nil {
		return params, err
	}
	required := []string{"response_type", "scope", "code_challenge", "code_challenge_method"}
	for _, key := range required {
		if len(values[key]) != 1 || values[key][0] == "" {
			return params, fmt.Errorf("%s must be present exactly once", key)
		}
	}
	if values.Get("response_type") != "code" {
		return params, errUnsupportedResponseType
	}
	if values.Get("scope") != Scope {
		return params, errInvalidScope
	}
	if values.Get("code_challenge_method") != "S256" {
		return params, errors.New("code_challenge_method must be S256")
	}
	if !validPKCEValue(values.Get("code_challenge")) {
		return params, errors.New("code_challenge must be a 43-128 character PKCE value")
	}
	params.CodeChallenge = values.Get("code_challenge")
	return params, nil
}

func rejectUnknownValues(values url.Values, allowed map[string]bool) error {
	for key := range values {
		if !allowed[key] {
			return errors.New("request contains an unsupported parameter")
		}
	}
	return nil
}

func requireSingleFormValue(values url.Values, key string) error {
	if len(values[key]) != 1 || values[key][0] == "" {
		return fmt.Errorf("%s must be present exactly once", key)
	}
	return nil
}

func validRequestID(id string) bool { return validRandomToken(id, 16) }

func validSecretToken(token string) bool { return validRandomToken(token, 32) }

func validRandomToken(token string, size int) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(decoded) == size && base64.RawURLEncoding.EncodeToString(decoded) == token
}

func normalizeUserCode(raw string) (string, error) {
	if raw == "" || len(raw) > 128 {
		return "", errors.New("user_code is invalid")
	}
	normalized := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(raw)), "-", "")
	if len(normalized) != userCodeLength {
		return "", errors.New("user_code is invalid")
	}
	for _, r := range normalized {
		if !strings.ContainsRune(userCodeAlphabet, r) {
			return "", errors.New("user_code is invalid")
		}
	}
	return normalized, nil
}

func displayUserCode(normalized string) string {
	return normalized[:5] + "-" + normalized[5:]
}

func randomToken(reader io.Reader, size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := io.ReadFull(reader, buffer); err != nil {
		return "", fmt.Errorf("read cryptographic randomness: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func randomUserCode(reader io.Reader) (string, error) {
	result := make([]byte, userCodeLength)
	buffer := []byte{0}
	for i := range result {
		for {
			if _, err := io.ReadFull(reader, buffer); err != nil {
				return "", fmt.Errorf("read cryptographic randomness: %w", err)
			}
			if int(buffer[0]) < 256-(256%len(userCodeAlphabet)) {
				result[i] = userCodeAlphabet[int(buffer[0])%len(userCodeAlphabet)]
				break
			}
		}
	}
	return string(result), nil
}

func secretHash(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}

func pkceS256(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func readJSONBody(w http.ResponseWriter, r *http.Request, target any) error {
	if err := requireContentType(r, "application/json"); err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("JSON request body is invalid")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("JSON request body must contain one object")
	}
	return nil
}

func readFormBody(w http.ResponseWriter, r *http.Request) (url.Values, error) {
	if err := requireContentType(r, "application/x-www-form-urlencoded"); err != nil {
		return nil, err
	}
	if r.URL.RawQuery != "" {
		return nil, errors.New("form parameters must be in the request body")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, errors.New("form request body is invalid or too large")
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, errors.New("form request body is invalid")
	}
	return values, nil
}

func requireContentType(r *http.Request, expected string) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != expected {
		return fmt.Errorf("Content-Type must be %s", expected)
	}
	return nil
}

func randomReaderOrDefault(reader io.Reader) io.Reader {
	if reader == nil {
		return rand.Reader
	}
	return reader
}
