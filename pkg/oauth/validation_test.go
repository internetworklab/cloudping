package oauth

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeOrigin(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "https root", input: "https://example.test", want: "https://example.test"},
		{name: "https root slash normalized", input: "https://EXAMPLE.test/", want: "https://example.test"},
		{name: "https default port", input: "https://EXAMPLE.test:443/", want: "https://example.test"},
		{name: "https default port with leading zeros", input: "https://example.test:0443", want: "https://example.test"},
		{name: "https nondefault port", input: "https://example.test:80", want: "https://example.test:80"},
		{name: "http default port", input: "http://localhost:80", want: "http://localhost"},
		{name: "http nondefault port", input: "http://localhost:443", want: "http://localhost:443"},
		{name: "http ipv4 loopback", input: "http://127.0.0.1:8082", want: "http://127.0.0.1:8082"},
		{name: "http ipv6 loopback", input: "http://[::1]:8082", want: "http://[::1]:8082"},
		{name: "http ipv6 default port", input: "http://[::1]:80", want: "http://[::1]"},
		{name: "http localhost", input: "http://localhost:8082", want: "http://localhost:8082"},
		{name: "http remote", input: "http://example.test", wantErr: true},
		{name: "path", input: "https://example.test/api", wantErr: true},
		{name: "query", input: "https://example.test?x=1", wantErr: true},
		{name: "empty query", input: "https://example.test?", wantErr: true},
		{name: "fragment", input: "https://example.test#x", wantErr: true},
		{name: "empty fragment", input: "https://example.test#", wantErr: true},
		{name: "userinfo", input: "https://user@example.test", wantErr: true},
		{name: "scheme", input: "ftp://example.test", wantErr: true},
		{name: "relative", input: "/", wantErr: true},
		{name: "empty", input: "", wantErr: true},
		{name: "bad port", input: "https://example.test:0", wantErr: true},
		{name: "port overflow", input: "https://example.test:65536", wantErr: true},
		{name: "surrounding space", input: " https://example.test", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeOrigin(test.input)
			if test.wantErr {
				if err == nil {
					t.Fatalf("normalizeOrigin(%q) = %q, want error", test.input, got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("normalizeOrigin(%q) = %q, %v; want %q", test.input, got, err, test.want)
			}
		})
	}
}

func TestValidateLoopbackRedirect(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:1/callback",
		"http://127.0.0.1:65535/callback",
		"http://[::1]:43210/callback",
	}
	for _, input := range valid {
		if err := validateLoopbackRedirect(input); err != nil {
			t.Errorf("valid redirect %q rejected: %v", input, err)
		}
	}
	invalid := []string{
		"",
		"https://127.0.0.1:1234/callback",
		"http://localhost:1234/callback",
		"http://127.0.0.2:1234/callback",
		"http://192.0.2.1:1234/callback",
		"http://[::2]:1234/callback",
		"http://[0:0:0:0:0:0:0:1]:1234/callback",
		"http://[::ffff:127.0.0.1]:1234/callback",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:0/callback",
		"http://127.0.0.1:65536/callback",
		"http://127.0.0.1:http/callback",
		"http://127.0.0.1:1234/",
		"http://127.0.0.1:1234/callback/",
		"http://127.0.0.1:1234/%63allback",
		"http://127.0.0.1:1234/callback?x=1",
		"http://127.0.0.1:1234/callback?",
		"http://127.0.0.1:1234/callback#x",
		"http://127.0.0.1:1234/callback#",
		"http://user@127.0.0.1:1234/callback",
		"http:127.0.0.1:1234/callback",
		" http://127.0.0.1:1234/callback",
	}
	for _, input := range invalid {
		if err := validateLoopbackRedirect(input); err == nil {
			t.Errorf("invalid redirect %q accepted", input)
		}
	}
}

func validAuthorizeValues() url.Values {
	return url.Values{
		"response_type":         []string{"code"},
		"client_id":             []string{ClientID},
		"redirect_uri":          []string{"http://127.0.0.1:49152/callback"},
		"state":                 []string{"random-state-123"},
		"scope":                 []string{Scope},
		"code_challenge":        []string{strings.Repeat("A", 43)},
		"code_challenge_method": []string{"S256"},
	}
}

func TestValidateAuthorizeQuery(t *testing.T) {
	params, err := validateAuthorizeQuery(validAuthorizeValues().Encode())
	if err != nil {
		t.Fatal(err)
	}
	if params.RedirectURI != "http://127.0.0.1:49152/callback" || params.State != "random-state-123" || params.CodeChallenge != strings.Repeat("A", 43) {
		t.Fatalf("unexpected parsed parameters: %+v", params)
	}
	tests := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "unknown parameter", mutate: func(v url.Values) { v.Set("extra", "x") }},
		{name: "response type", mutate: func(v url.Values) { v.Set("response_type", "token") }},
		{name: "client", mutate: func(v url.Values) { v.Set("client_id", "other") }},
		{name: "scope", mutate: func(v url.Values) { v.Set("scope", "other") }},
		{name: "challenge method", mutate: func(v url.Values) { v.Set("code_challenge_method", "plain") }},
		{name: "short challenge", mutate: func(v url.Values) { v.Set("code_challenge", strings.Repeat("A", 42)) }},
		{name: "long challenge", mutate: func(v url.Values) { v.Set("code_challenge", strings.Repeat("A", 129)) }},
		{name: "invalid challenge character", mutate: func(v url.Values) { v.Set("code_challenge", strings.Repeat("A", 42)+"+") }},
		{name: "empty state", mutate: func(v url.Values) { v.Set("state", "") }},
		{name: "control state", mutate: func(v url.Values) { v.Set("state", "bad\nstate") }},
		{name: "long state", mutate: func(v url.Values) { v.Set("state", strings.Repeat("x", maxStateBytes+1)) }},
		{name: "duplicate state", mutate: func(v url.Values) { v["state"] = []string{"one", "two"} }},
		{name: "localhost redirect", mutate: func(v url.Values) { v.Set("redirect_uri", "http://localhost:1234/callback") }},
	}
	for _, key := range []string{"response_type", "client_id", "redirect_uri", "state", "scope", "code_challenge", "code_challenge_method"} {
		key := key
		tests = append(tests, struct {
			name   string
			mutate func(url.Values)
		}{name: "missing " + key, mutate: func(v url.Values) { v.Del(key) }})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values := validAuthorizeValues()
			test.mutate(values)
			if _, err := validateAuthorizeQuery(values.Encode()); err == nil {
				t.Fatal("invalid authorization query accepted")
			}
		})
	}
	if _, err := validateAuthorizeQuery("state=%zz"); err == nil {
		t.Fatal("malformed query accepted")
	}
}

func TestPKCEValidationAndS256(t *testing.T) {
	for _, size := range []int{43, 64, 128} {
		if !validPKCEValue(strings.Repeat("a", size)) {
			t.Errorf("valid PKCE length %d rejected", size)
		}
	}
	for _, value := range []string{"", strings.Repeat("a", 42), strings.Repeat("a", 129), strings.Repeat("a", 42) + "=", strings.Repeat("a", 42) + "+"} {
		if validPKCEValue(value) {
			t.Errorf("invalid PKCE value accepted: %q", value)
		}
	}
	verifier := strings.Repeat("a", 43)
	digest := pkceS256(verifier)
	if len(digest) != 43 || strings.ContainsAny(digest, "+=/") {
		t.Fatalf("S256 is not raw base64url SHA-256: %q", digest)
	}
	if _, err := base64.RawURLEncoding.DecodeString(digest); err != nil {
		t.Fatal(err)
	}
}

func TestUserCodeNormalizationAndGeneration(t *testing.T) {
	for _, input := range []string{"ABCDE-FGHJK", "abcde-fghjk", "ABCDEFGHJK", "a-b-c-d-e-f-g-h-j-k", "  ABCDE-FGHJK  "} {
		got, err := normalizeUserCode(input)
		if err != nil || got != "ABCDEFGHJK" {
			t.Errorf("normalizeUserCode(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "ABCDE", "ABCDE-FGHIJ0", "ABCDE-FGHJO", "ABCDE-FGHJI", "ABCDE-FGHJ1", "ABCDE_FGHJK", strings.Repeat("A", 129)} {
		if _, err := normalizeUserCode(input); err == nil {
			t.Errorf("invalid user code %q accepted", input)
		}
	}
	code, err := randomUserCode(bytes.NewReader(append([]byte{255, 255}, make([]byte, 32)...)))
	if err != nil {
		t.Fatal(err)
	}
	if code != "99AAAAAAAA" || displayUserCode(code) != "99AAA-AAAAA" {
		t.Fatalf("unexpected deterministic user code %q", code)
	}
	if _, err := randomUserCode(bytes.NewReader(nil)); err == nil {
		t.Fatal("random source failure ignored")
	}
}

func TestRandomTokenShapeAndHashing(t *testing.T) {
	requestID, err := randomToken(bytes.NewReader(make([]byte, 16)), 16)
	if err != nil || !validRequestID(requestID) || len(requestID) != 22 {
		t.Fatalf("invalid request ID %q, %v", requestID, err)
	}
	secret, err := randomToken(bytes.NewReader(make([]byte, 32)), 32)
	if err != nil || !validSecretToken(secret) || len(secret) != 43 {
		t.Fatalf("invalid secret token %q, %v", secret, err)
	}
	if validSecretToken(requestID) || validRequestID(secret) || validSecretToken(secret+"=") {
		t.Fatal("token length or canonical encoding check failed")
	}
	if secretHash(secret) == secret || len(secretHash(secret)) != 64 {
		t.Fatal("secret was not hashed with SHA-256")
	}
}

func TestReadFormBodyValidation(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		target      string
		body        string
	}{
		{name: "wrong content type", contentType: "application/json", target: "/oauth/token", body: "{}"},
		{name: "query parameters", contentType: "application/x-www-form-urlencoded", target: "/oauth/token?client_id=x", body: "client_id=x"},
		{name: "bad escaping", contentType: "application/x-www-form-urlencoded", target: "/oauth/token", body: "client_id=%zz"},
		{name: "too large", contentType: "application/x-www-form-urlencoded", target: "/oauth/token", body: "x=" + strings.Repeat("a", maxBodyBytes)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, test.target, strings.NewReader(test.body))
			r.Header.Set("Content-Type", test.contentType)
			if _, err := readFormBody(httptest.NewRecorder(), r); err == nil {
				t.Fatal("invalid form accepted")
			}
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader("client_id=cloudping-cli&scope=cloudping"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	values, err := readFormBody(httptest.NewRecorder(), r)
	if err != nil || values.Get("client_id") != ClientID || values.Get("scope") != Scope {
		t.Fatalf("valid form rejected: %v, %v", values, err)
	}
}
