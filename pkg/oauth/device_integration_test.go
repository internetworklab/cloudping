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

	"go.mongodb.org/mongo-driver/v2/bson"
)

type testDeviceFlow struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int64  `json:"expires_in"`
	Interval                int64  `json:"interval"`
}

func createDeviceAuthorization(t *testing.T, env *oauthMongoTest) testDeviceFlow {
	t.Helper()
	values := url.Values{"client_id": []string{ClientID}, "scope": []string{Scope}}
	recorder := env.request(http.MethodPost, "/api/oauth/device_authorization", strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", false)
	if recorder.Code != http.StatusOK {
		t.Fatalf("device authorization status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	flow := decodeResponse[testDeviceFlow](t, recorder)
	if !validSecretToken(flow.DeviceCode) || flow.ExpiresIn != 600 || flow.Interval != 5 {
		t.Fatalf("unexpected device authorization: %+v", flow)
	}
	normalized, err := normalizeUserCode(flow.UserCode)
	if err != nil || flow.UserCode != displayUserCode(normalized) {
		t.Fatalf("unexpected user code %q: %v", flow.UserCode, err)
	}
	if flow.VerificationURI != "https://example.test/login/device" {
		t.Fatalf("verification URI = %q", flow.VerificationURI)
	}
	complete, err := url.Parse(flow.VerificationURIComplete)
	if err != nil || complete.Query().Get("user_code") != flow.UserCode {
		t.Fatalf("verification URI complete = %q: %v", flow.VerificationURIComplete, err)
	}
	return flow
}

func deviceStatus(env *oauthMongoTest, userCode string, session bool) *httptest.ResponseRecorder {
	return env.request(http.MethodGet, "/api/oauth/device?user_code="+url.QueryEscape(userCode), nil, "", session)
}

func deviceDecision(t *testing.T, env *oauthMongoTest, userCode, decision string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"user_code": userCode, "decision": decision})
	if err != nil {
		t.Fatal(err)
	}
	return env.request(http.MethodPost, "/api/oauth/device/decision", strings.NewReader(string(body)), "application/json", true)
}

func deviceTokenValues(flow testDeviceFlow) url.Values {
	return url.Values{
		"grant_type": []string{deviceCodeGrant}, "client_id": []string{ClientID}, "device_code": []string{flow.DeviceCode},
	}
}

func TestMongoOAuthDeviceFlow(t *testing.T) {
	env := newOAuthMongoTest(t)
	flow := createDeviceAuthorization(t, env)
	ctx := context.Background()
	var stored deviceAuthorization
	if err := env.store.devices.FindOne(ctx, bson.M{"_id": secretHash(flow.DeviceCode)}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	normalized, _ := normalizeUserCode(flow.UserCode)
	if stored.UserCodeHash != secretHash(normalized) || stored.DeviceCodeHash != secretHash(flow.DeviceCode) || stored.Status != statusPending {
		t.Fatalf("stored device hashes/status are wrong: %+v", stored)
	}
	assertNoRawSecretInDocument(t, stored, flow.DeviceCode, flow.UserCode, normalized)
	recorder := deviceStatus(env, flow.UserCode, false)
	response := decodeResponse[map[string]string](t, recorder)
	if recorder.Code != http.StatusOK || response["status"] != "login_required" || response["client_id"] != ClientID || response["scope"] != Scope {
		t.Fatalf("unexpected logged-out device status: %#v", response)
	}
	if strings.Contains(recorder.Body.String(), flow.DeviceCode) || strings.Contains(recorder.Body.String(), "integration-user") || strings.Contains(recorder.Body.String(), "test:subject") {
		t.Fatal("device status leaked a secret or identity")
	}
	response = decodeResponse[map[string]string](t, deviceStatus(env, strings.ToLower(normalized), true))
	if response["status"] != "approval_required" {
		t.Fatalf("normalized logged-in device status = %#v", response)
	}
	assertOAuthError(t, deviceStatus(env, "BBBBB-BBBBB", false), http.StatusNotFound, "invalid_request")
	wrongClient := deviceTokenValues(flow)
	wrongClient.Set("client_id", "unknown-client")
	assertOAuthError(t, tokenRequest(env, wrongClient), http.StatusBadRequest, "invalid_client")
	assertOAuthError(t, tokenRequest(env, deviceTokenValues(flow)), http.StatusBadRequest, "authorization_pending")
	assertOAuthError(t, tokenRequest(env, deviceTokenValues(flow)), http.StatusBadRequest, "slow_down")
	if err := env.store.devices.FindOne(ctx, bson.M{"_id": secretHash(flow.DeviceCode)}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.IntervalSeconds != 10 || stored.LastPollAt == nil {
		t.Fatalf("slow_down did not persist interval+5 and poll time: %+v", stored)
	}
	recorder = deviceDecision(t, env, strings.ToLower(normalized), "approve")
	if recorder.Code != http.StatusOK {
		t.Fatalf("device approve status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	response = decodeResponse[map[string]string](t, deviceStatus(env, flow.UserCode, false))
	if response["status"] != "completed" {
		t.Fatalf("approved device status = %#v", response)
	}
	recorder = tokenRequest(env, deviceTokenValues(flow))
	if recorder.Code != http.StatusOK {
		t.Fatalf("approved device token status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	tokenResponse := decodeResponse[map[string]any](t, recorder)
	if tokenResponse["token_type"] != "Bearer" || tokenResponse["scope"] != Scope || tokenResponse["expires_in"] != float64(3600) {
		t.Fatalf("unexpected device token response: %#v", tokenResponse)
	}
	if _, ok := tokenResponse["refresh_token"]; ok {
		t.Fatal("device grant returned a refresh token")
	}
	accessToken, _ := tokenResponse["access_token"].(string)
	registered, customAny, err := env.validator.ParseToken(ctx, accessToken)
	if err != nil || registered.Subject != "test:subject" || registered.Issuer != "oauth-test-issuer" || registered.ID == "original-session-id" {
		t.Fatalf("device access token claims invalid: %+v, %#v, %v", registered, customAny, err)
	}
	assertOAuthError(t, tokenRequest(env, deviceTokenValues(flow)), http.StatusBadRequest, "invalid_grant")
	assertOAuthError(t, deviceDecision(t, env, flow.UserCode, "approve"), http.StatusConflict, "invalid_grant")
}

func TestMongoOAuthDeviceDeniedAndExpired(t *testing.T) {
	env := newOAuthMongoTest(t)
	denied := createDeviceAuthorization(t, env)
	recorder := deviceDecision(t, env, denied.UserCode, "deny")
	if recorder.Code != http.StatusOK {
		t.Fatalf("device deny status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	response := decodeResponse[map[string]string](t, deviceStatus(env, denied.UserCode, false))
	if response["status"] != "denied" {
		t.Fatalf("denied device status = %#v", response)
	}
	assertOAuthError(t, tokenRequest(env, deviceTokenValues(denied)), http.StatusBadRequest, "access_denied")
	assertOAuthError(t, deviceDecision(t, env, denied.UserCode, "approve"), http.StatusConflict, "invalid_grant")
	expired := createDeviceAuthorization(t, env)
	env.clock.Advance(10 * time.Minute)
	response = decodeResponse[map[string]string](t, deviceStatus(env, expired.UserCode, false))
	if response["status"] != "expired" {
		t.Fatalf("expired device status = %#v", response)
	}
	assertOAuthError(t, tokenRequest(env, deviceTokenValues(expired)), http.StatusBadRequest, "expired_token")
	assertOAuthError(t, deviceDecision(t, env, expired.UserCode, "approve"), http.StatusConflict, "invalid_grant")
}

func TestMongoOAuthConcurrentDeviceDecisionAndExchange(t *testing.T) {
	env := newOAuthMongoTest(t)
	flow := createDeviceAuthorization(t, env)
	body, err := json.Marshal(map[string]string{"user_code": flow.UserCode, "decision": "approve"})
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
			decisions[index] = env.request(http.MethodPost, "/api/oauth/device/decision", strings.NewReader(string(body)), "application/json", true)
		}(i)
	}
	wait.Wait()
	successes := 0
	for _, recorder := range decisions {
		switch recorder.Code {
		case http.StatusOK:
			successes++
		case http.StatusConflict:
			assertOAuthError(t, recorder, http.StatusConflict, "invalid_grant")
		default:
			t.Fatalf("concurrent device decision status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent device approvals succeeded %d times", successes)
	}
	tokens := make([]*httptest.ResponseRecorder, workers)
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			tokens[index] = tokenRequest(env, deviceTokenValues(flow))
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
		t.Fatalf("concurrent device exchanges succeeded %d times", successes)
	}
}
