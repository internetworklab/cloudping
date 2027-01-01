package oauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/auth"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoOAuthAuthorizationFlow(t *testing.T) {
	env := newOAuthMongoTest(t)
	flow := createAuthorizationRequest(t, env)
	statusTarget := "/api/oauth/authorize?request_id=" + url.QueryEscape(flow.RequestID)
	recorder := env.request(http.MethodGet, statusTarget, nil, "", false)
	status := decodeResponse[authorizeStatusResponse](t, recorder)
	if recorder.Code != http.StatusOK || status.Status != "login_required" || status.RequestID != flow.RequestID || status.ClientID != ClientID || status.Scope != Scope {
		t.Fatalf("unexpected logged-out status: %+v, HTTP %d", status, recorder.Code)
	}
	recorder = env.request(http.MethodGet, statusTarget, nil, "", true)
	status = decodeResponse[authorizeStatusResponse](t, recorder)
	if status.Status != "approval_required" {
		t.Fatalf("unexpected logged-in status: %+v", status)
	}
	code := approveAuthorization(t, env, flow)
	recorder = env.request(http.MethodGet, statusTarget, nil, "", false)
	status = decodeResponse[authorizeStatusResponse](t, recorder)
	if status.Status != "completed" || strings.Contains(recorder.Body.String(), code) {
		t.Fatalf("completed status leaked code or has wrong status: %+v", status)
	}
	ctx := context.Background()
	var storedCode authorizationCode
	if err := env.store.codes.FindOne(ctx, bson.M{"_id": secretHash(code)}).Decode(&storedCode); err != nil {
		t.Fatal(err)
	}
	if storedCode.CodeHash != secretHash(code) || storedCode.SessionClaims["sub"] != "test:subject" || storedCode.SessionClaims["username"] != "integration-user" {
		t.Fatalf("code hash or session snapshot is wrong: %+v", storedCode)
	}
	assertNoRawSecretInDocument(t, storedCode, code)
	var storedRequest authorizationRequest
	if err := env.store.requests.FindOne(ctx, bson.M{"_id": flow.RequestID}).Decode(&storedRequest); err != nil {
		t.Fatal(err)
	}
	if storedRequest.Status != statusApproved || storedRequest.SessionClaims["sub"] != "test:subject" {
		t.Fatalf("request decision/session snapshot missing: %+v", storedRequest)
	}
	assertNoRawSecretInDocument(t, storedRequest, code)
	assertOAuthError(t, authorizeDecision(t, env, flow.RequestID, "approve"), http.StatusConflict, "invalid_grant")
	count, err := env.store.codes.CountDocuments(ctx, bson.M{"request_id": flow.RequestID})
	if err != nil || count != 1 {
		t.Fatalf("code count=%d, err=%v", count, err)
	}
	wrongVerifier := codeTokenValues(flow, code)
	wrongVerifier.Set("code_verifier", strings.Repeat("b", 43))
	assertOAuthError(t, tokenRequest(env, wrongVerifier), http.StatusBadRequest, "invalid_grant")
	if err := env.store.codes.FindOne(ctx, bson.M{"_id": secretHash(code)}).Decode(&storedCode); err != nil {
		t.Fatal(err)
	}
	if storedCode.ConsumedAt != nil {
		t.Fatal("wrong PKCE verifier consumed the authorization code")
	}
	wrongRedirect := codeTokenValues(flow, code)
	wrongRedirect.Set("redirect_uri", "http://127.0.0.1:49153/callback")
	assertOAuthError(t, tokenRequest(env, wrongRedirect), http.StatusBadRequest, "invalid_grant")
	wrongClient := codeTokenValues(flow, code)
	wrongClient.Set("client_id", "unknown-client")
	assertOAuthError(t, tokenRequest(env, wrongClient), http.StatusBadRequest, "invalid_client")
	recorder = tokenRequest(env, codeTokenValues(flow, code))
	if recorder.Code != http.StatusOK {
		t.Fatalf("token exchange status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var tokenResponse map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &tokenResponse); err != nil {
		t.Fatal(err)
	}
	if tokenResponse["token_type"] != "Bearer" || tokenResponse["scope"] != Scope || tokenResponse["expires_in"] != float64(3600) {
		t.Fatalf("unexpected token response: %#v", tokenResponse)
	}
	if _, exists := tokenResponse["refresh_token"]; exists {
		t.Fatal("refresh token was issued")
	}
	accessToken, _ := tokenResponse["access_token"].(string)
	if accessToken == "" || strings.Contains(recorder.Body.String(), code) {
		t.Fatal("access token missing or authorization code echoed")
	}
	registered, customAny, err := env.validator.ParseToken(ctx, accessToken)
	if err != nil {
		t.Fatalf("issued token did not validate: %v", err)
	}
	custom, ok := customAny.(*auth.CustomClaimType)
	if !ok || custom.Username != "integration-user" {
		t.Fatalf("custom claims not preserved: %#v", customAny)
	}
	if registered.Issuer != "oauth-test-issuer" || registered.Subject != "test:subject" || registered.ID == "original-session-id" || !validRequestID(registered.ID) {
		t.Fatalf("registered claims are wrong: %+v", registered)
	}
	if len(registered.Audience) != 1 || registered.Audience[0] != auth.AudSession {
		t.Fatalf("token audience = %v", registered.Audience)
	}
	if registered.IssuedAt == nil || registered.NotBefore == nil || registered.ExpiresAt == nil || registered.ExpiresAt.Time.Sub(registered.IssuedAt.Time) != time.Hour || !registered.IssuedAt.Time.Equal(registered.NotBefore.Time) {
		t.Fatalf("token times are wrong: %+v", registered)
	}
	assertOAuthError(t, tokenRequest(env, codeTokenValues(flow, code)), http.StatusBadRequest, "invalid_grant")
}

func TestMongoOAuthAuthorizationDenyAndExpiry(t *testing.T) {
	env := newOAuthMongoTest(t)
	denied := createAuthorizationRequest(t, env)
	recorder := authorizeDecision(t, env, denied.RequestID, "deny")
	if recorder.Code != http.StatusOK {
		t.Fatalf("deny status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	response := decodeResponse[map[string]string](t, recorder)
	callback, err := url.Parse(response["redirect_uri"])
	if err != nil || callback.Query().Get("error") != "access_denied" || callback.Query().Get("state") != denied.State || callback.Query().Has("code") {
		t.Fatalf("invalid deny callback %q: %v", response["redirect_uri"], err)
	}
	count, err := env.store.codes.CountDocuments(context.Background(), bson.M{"request_id": denied.RequestID})
	if err != nil || count != 0 {
		t.Fatalf("deny created %d codes: %v", count, err)
	}
	recorder = env.request(http.MethodGet, "/api/oauth/authorize?request_id="+url.QueryEscape(denied.RequestID), nil, "", false)
	if got := decodeResponse[authorizeStatusResponse](t, recorder).Status; got != "denied" {
		t.Fatalf("denied request status=%q", got)
	}
	assertOAuthError(t, authorizeDecision(t, env, denied.RequestID, "approve"), http.StatusConflict, "invalid_grant")
	env.clock.Advance(10 * time.Minute)
	recorder = env.request(http.MethodGet, "/api/oauth/authorize?request_id="+url.QueryEscape(denied.RequestID), nil, "", false)
	if got := decodeResponse[authorizeStatusResponse](t, recorder).Status; got != "expired" {
		t.Fatalf("expired request status=%q", got)
	}
	expiredRequest := createAuthorizationRequest(t, env)
	env.clock.Advance(10 * time.Minute)
	assertOAuthError(t, authorizeDecision(t, env, expiredRequest.RequestID, "approve"), http.StatusConflict, "invalid_grant")
	expiringCode := createAuthorizationRequest(t, env)
	code := approveAuthorization(t, env, expiringCode)
	env.clock.Advance(5 * time.Minute)
	assertOAuthError(t, tokenRequest(env, codeTokenValues(expiringCode, code)), http.StatusBadRequest, "invalid_grant")
}

func TestMongoOAuthAuthorizationRejectsCrossOriginAndHostTrust(t *testing.T) {
	env := newOAuthMongoTest(t)
	flow := createAuthorizationRequest(t, env)
	body := strings.NewReader(`{"request_id":"` + flow.RequestID + `","decision":"approve"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/oauth/authorize/decision", body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://attacker.test")
	r.Host = "attacker.test"
	r.Header.Set("X-Forwarded-Host", "attacker.test")
	r.AddCookie(env.sessionCookie)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, r)
	assertOAuthError(t, recorder, http.StatusForbidden, "access_denied")
	body = strings.NewReader(`{"request_id":"` + flow.RequestID + `","decision":"approve"}`)
	r = httptest.NewRequest(http.MethodPost, "/api/oauth/authorize/decision", body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://example.test")
	r.Host = "attacker.test"
	r.Header.Set("X-Forwarded-Host", "attacker.test")
	r.AddCookie(env.sessionCookie)
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, r)
	if recorder.Code != http.StatusOK {
		t.Fatalf("same-origin approval failed: %d %s", recorder.Code, recorder.Body.String())
	}
	response := decodeResponse[map[string]string](t, recorder)
	callback, err := url.Parse(response["redirect_uri"])
	if err != nil || callback.Host != "127.0.0.1:49152" || strings.Contains(callback.String(), "attacker") {
		t.Fatalf("callback derived from untrusted host: %q", response["redirect_uri"])
	}
}

func TestMongoOAuthConcurrentAuthorizationDecisionAndExchange(t *testing.T) {
	env := newOAuthMongoTest(t)
	flow := createAuthorizationRequest(t, env)
	body, err := json.Marshal(map[string]string{"request_id": flow.RequestID, "decision": "approve"})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	decisions := make([]*httptest.ResponseRecorder, workers)
	var wait sync.WaitGroup
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			decisions[index] = env.request(http.MethodPost, "/api/oauth/authorize/decision", strings.NewReader(string(body)), "application/json", true)
		}(i)
	}
	wait.Wait()
	successes := 0
	var code string
	for _, recorder := range decisions {
		switch recorder.Code {
		case http.StatusOK:
			successes++
			response := decodeResponse[map[string]string](t, recorder)
			callback, err := url.Parse(response["redirect_uri"])
			if err != nil {
				t.Fatal(err)
			}
			code = callback.Query().Get("code")
		case http.StatusConflict:
			assertOAuthError(t, recorder, http.StatusConflict, "invalid_grant")
		default:
			t.Fatalf("concurrent decision status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	if successes != 1 || !validSecretToken(code) {
		t.Fatalf("concurrent approvals succeeded %d times", successes)
	}
	count, err := env.store.codes.CountDocuments(context.Background(), bson.M{"request_id": flow.RequestID})
	if err != nil || count != 1 {
		t.Fatalf("concurrent approvals stored %d codes: %v", count, err)
	}
	tokens := make([]*httptest.ResponseRecorder, workers)
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			tokens[index] = tokenRequest(env, codeTokenValues(flow, code))
		}(i)
	}
	wait.Wait()
	successes = 0
	for _, recorder := range tokens {
		if recorder.Code == http.StatusOK {
			successes++
		} else {
			assertOAuthError(t, recorder, http.StatusBadRequest, "invalid_grant")
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent code exchanges succeeded %d times", successes)
	}
}
