package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/auth"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func (s *Service) handleToken(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	values, err := readFormBody(w, r)
	if err != nil {
		writeTokenError(w, "invalid_request", err.Error())
		return
	}
	if len(values["grant_type"]) != 1 || values.Get("grant_type") == "" {
		writeTokenError(w, "invalid_request", "grant_type must be present exactly once")
		return
	}
	switch values.Get("grant_type") {
	case authorizationCodeGrant:
		s.handleAuthorizationCodeToken(w, r, values)
	case deviceCodeGrant:
		s.handleDeviceCodeToken(w, r, values)
	default:
		writeTokenError(w, "unsupported_grant_type", "grant_type is not supported")
	}
}

func (s *Service) handleAuthorizationCodeToken(w http.ResponseWriter, r *http.Request, values url.Values) {
	allowed := map[string]bool{"grant_type": true, "client_id": true, "code": true, "redirect_uri": true, "code_verifier": true}
	if rejectUnknownValues(values, allowed) != nil {
		writeTokenError(w, "invalid_request", "request contains an unsupported parameter")
		return
	}
	for _, key := range []string{"client_id", "code", "redirect_uri", "code_verifier"} {
		if requireSingleFormValue(values, key) != nil {
			writeTokenError(w, "invalid_request", key+" must be present exactly once")
			return
		}
	}
	clientID := values.Get("client_id")
	rawCode := values.Get("code")
	redirectURI := values.Get("redirect_uri")
	verifier := values.Get("code_verifier")
	if clientID != ClientID {
		writeTokenError(w, "invalid_client", "client_id is not recognized")
		return
	}
	if !validSecretToken(rawCode) || !validPKCEValue(verifier) || validateLoopbackRedirect(redirectURI) != nil {
		writeTokenError(w, "invalid_request", "code, redirect_uri, or code_verifier is invalid")
		return
	}
	hash := secretHash(rawCode)
	code, err := s.store.codeByHash(r.Context(), hash)
	if errors.Is(err, mongo.ErrNoDocuments) {
		writeTokenError(w, "invalid_grant", "authorization code is invalid")
		return
	}
	if err != nil {
		writeTokenError(w, "server_error", "could not read authorization code")
		return
	}
	now := s.now()
	challenge := pkceS256(verifier)
	if code.ClientID != clientID {
		writeTokenError(w, "invalid_client", "client_id does not match the authorization code")
		return
	}
	if code.ConsumedAt != nil || !now.Before(code.ExpiresAt) || code.RedirectURI != redirectURI || code.CodeChallenge != challenge || code.CodeChallengeMethod != "S256" || code.Scope != Scope {
		writeTokenError(w, "invalid_grant", "authorization code or PKCE verification is invalid")
		return
	}
	token, err := s.issueAccessToken(r.Context(), code.SessionClaims)
	if err != nil {
		writeTokenError(w, "server_error", "could not issue access token")
		return
	}
	if err := s.store.consumeCode(r.Context(), hash, clientID, redirectURI, challenge, now); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			writeTokenError(w, "invalid_grant", "authorization code has already been used or expired")
			return
		}
		writeTokenError(w, "server_error", "could not consume authorization code")
		return
	}
	s.writeToken(w, token)
}

func (s *Service) handleDeviceCodeToken(w http.ResponseWriter, r *http.Request, values url.Values) {
	allowed := map[string]bool{"grant_type": true, "client_id": true, "device_code": true}
	if rejectUnknownValues(values, allowed) != nil {
		writeTokenError(w, "invalid_request", "request contains an unsupported parameter")
		return
	}
	if requireSingleFormValue(values, "client_id") != nil || requireSingleFormValue(values, "device_code") != nil {
		writeTokenError(w, "invalid_request", "client_id and device_code must be present exactly once")
		return
	}
	clientID := values.Get("client_id")
	deviceCode := values.Get("device_code")
	if clientID != ClientID {
		writeTokenError(w, "invalid_client", "client_id is not recognized")
		return
	}
	if !validSecretToken(deviceCode) {
		writeTokenError(w, "invalid_request", "device_code is invalid")
		return
	}
	hash := secretHash(deviceCode)
	for attempt := 0; attempt < 8; attempt++ {
		device, err := s.store.deviceByCodeHash(r.Context(), hash)
		if errors.Is(err, mongo.ErrNoDocuments) {
			writeTokenError(w, "invalid_grant", "device_code is invalid")
			return
		}
		if err != nil {
			writeTokenError(w, "server_error", "could not read device authorization")
			return
		}
		if device.ClientID != clientID {
			writeTokenError(w, "invalid_client", "client_id does not match the device authorization")
			return
		}
		now := s.now()
		if !now.Before(device.ExpiresAt) {
			writeTokenError(w, "expired_token", "device authorization has expired")
			return
		}
		switch device.Status {
		case statusDenied:
			writeTokenError(w, "access_denied", "device authorization was denied")
			return
		case statusConsumed:
			writeTokenError(w, "invalid_grant", "device_code has already been used")
			return
		case statusPending:
			slow := devicePollIsSlow(device, now)
			err := s.store.updateDevicePoll(r.Context(), device, slow, now)
			if errors.Is(err, errDeviceStateChanged) {
				continue
			}
			if err != nil {
				writeTokenError(w, "server_error", "could not update device polling state")
				return
			}
			if slow {
				writeTokenError(w, "slow_down", "polling interval increased by 5 seconds")
			} else {
				writeTokenError(w, "authorization_pending", "device authorization is pending")
			}
			return
		case statusApproved:
			token, err := s.issueAccessToken(r.Context(), device.SessionClaims)
			if err != nil {
				writeTokenError(w, "server_error", "could not issue access token")
				return
			}
			consumed, err := s.store.consumeDevice(r.Context(), hash, now)
			if errors.Is(err, mongo.ErrNoDocuments) {
				continue
			}
			if err != nil {
				writeTokenError(w, "server_error", "could not consume device authorization")
				return
			}
			if consumed.Scope != Scope {
				writeTokenError(w, "invalid_grant", "device authorization scope is invalid")
				return
			}
			s.writeToken(w, token)
			return
		default:
			writeTokenError(w, "invalid_grant", "device authorization is invalid")
			return
		}
	}
	writeTokenError(w, "server_error", "device authorization changed too frequently")
}

func (s *Service) issueAccessToken(ctx context.Context, snapshot jwt.MapClaims) (string, error) {
	claims := make(jwt.MapClaims, len(snapshot)+6)
	for key, value := range snapshot {
		claims[key] = value
	}
	if subject, ok := claims["sub"].(string); !ok || subject == "" {
		return "", errors.New("session snapshot has no subject")
	}
	jti, err := randomToken(randomReaderOrDefault(s.random), 16)
	if err != nil {
		return "", err
	}
	now := s.now()
	claims["iss"] = s.config.IssuerID
	claims["aud"] = []string{auth.AudSession}
	claims["jti"] = jti
	claims["iat"] = now.Unix()
	claims["nbf"] = now.Unix()
	claims["exp"] = now.Add(s.config.TokenTTL).Unix()
	return s.config.TokenIssuer.IssueToken(ctx, claims)
}

func (s *Service) writeToken(w http.ResponseWriter, token string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token, "token_type": "Bearer",
		"expires_in": durationSeconds(s.config.TokenTTL), "scope": Scope,
	})
}

func writeTokenError(w http.ResponseWriter, code, description string) {
	writeOAuthError(w, http.StatusBadRequest, code, description)
}
