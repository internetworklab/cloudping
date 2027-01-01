package oauth

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func (s *Service) handleDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	values, err := readFormBody(w, r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := rejectUnknownValues(values, map[string]bool{"client_id": true, "scope": true}); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if requireSingleFormValue(values, "client_id") != nil || requireSingleFormValue(values, "scope") != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id and scope must be present exactly once")
		return
	}
	if values.Get("client_id") != ClientID {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "client_id is not recognized")
		return
	}
	if values.Get("scope") != Scope {
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "scope is not supported")
		return
	}
	now := s.now()
	reader := randomReaderOrDefault(s.random)
	for attempt := 0; attempt < 5; attempt++ {
		deviceCode, err := randomToken(reader, 32)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not generate device code")
			return
		}
		normalizedUserCode, err := randomUserCode(reader)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not generate user code")
			return
		}
		deviceHash := secretHash(deviceCode)
		device := deviceAuthorization{
			ID: deviceHash, DeviceCodeHash: deviceHash, UserCodeHash: secretHash(normalizedUserCode),
			ClientID: ClientID, Scope: Scope, Status: statusPending, IntervalSeconds: durationSeconds(s.config.PollInterval),
			CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(s.config.DeviceTTL),
		}
		err = s.store.createDevice(r.Context(), device)
		if mongo.IsDuplicateKeyError(err) {
			continue
		}
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not persist device authorization")
			return
		}
		userCode := displayUserCode(normalizedUserCode)
		verificationURI := s.config.Origin + "/login/device"
		writeJSON(w, http.StatusOK, map[string]any{
			"device_code": deviceCode, "user_code": userCode,
			"verification_uri":          verificationURI,
			"verification_uri_complete": verificationURI + "?" + url.Values{"user_code": []string{userCode}}.Encode(),
			"expires_in":                durationSeconds(s.config.DeviceTTL), "interval": durationSeconds(s.config.PollInterval),
		})
		return
	}
	writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not allocate device authorization")
}

func (s *Service) handleDeviceStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 || len(values["user_code"]) != 1 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "user_code must be present exactly once")
		return
	}
	userCode, err := normalizeUserCode(values.Get("user_code"))
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	device, err := s.store.deviceByUserCodeHash(r.Context(), secretHash(userCode))
	if errors.Is(err, mongo.ErrNoDocuments) {
		writeOAuthError(w, http.StatusNotFound, "invalid_request", "device authorization not found")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not read device authorization")
		return
	}
	status := "completed"
	if !s.now().Before(device.ExpiresAt) {
		status = "expired"
	} else if device.Status == statusDenied {
		status = "denied"
	} else if device.Status == statusPending {
		status = "login_required"
		if _, ok := s.readSession(r); ok {
			status = "approval_required"
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status, "client_id": device.ClientID, "scope": device.Scope})
}

func (s *Service) handleDeviceDecision(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.requireSameOrigin(r) {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "cross-origin request is not allowed")
		return
	}
	var input struct {
		UserCode string `json:"user_code"`
		Decision string `json:"decision"`
	}
	if err := readJSONBody(w, r, &input); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	userCode, err := normalizeUserCode(input.UserCode)
	if err != nil || (input.Decision != "approve" && input.Decision != "deny") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "user_code or decision is invalid")
		return
	}
	claims, ok := s.readSession(r)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "login_required", "a valid web session is required")
		return
	}
	now := s.now()
	storedDecision := statusDenied
	if input.Decision == "approve" {
		storedDecision = statusApproved
	}
	err = s.store.decideDevice(r.Context(), secretHash(userCode), storedDecision, claims, now)
	if errors.Is(err, errDeviceNotPending) {
		writeOAuthError(w, http.StatusConflict, "invalid_grant", "device authorization is already completed or expired")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not save device decision")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": storedDecision})
}

func devicePollIsSlow(device deviceAuthorization, now time.Time) bool {
	return device.LastPollAt != nil && now.Sub(*device.LastPollAt) < time.Duration(device.IntervalSeconds)*time.Second
}
