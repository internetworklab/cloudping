package oauth

import (
	"errors"
	"net/http"
	"net/url"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

type authorizeStatusResponse struct {
	Status    string `json:"status"`
	RequestID string `json:"request_id"`
	ClientID  string `json:"client_id"`
	Scope     string `json:"scope"`
}

func (s *Service) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	if r.URL.Query().Has("request_id") {
		s.handleAuthorizeStatus(w, r)
		return
	}
	params, err := validateAuthorizeQuery(r.URL.RawQuery)
	if err != nil {
		errorCode := "invalid_request"
		switch {
		case errors.Is(err, errInvalidScope):
			errorCode = "invalid_scope"
		case errors.Is(err, errUnsupportedResponseType):
			errorCode = "unsupported_response_type"
		}
		if params.RedirectURI != "" {
			redirectAuthorizeError(w, r, params, errorCode)
		} else {
			writeOAuthError(w, http.StatusBadRequest, errorCode, err.Error())
		}
		return
	}
	now := s.now()
	reader := randomReaderOrDefault(s.random)
	for attempt := 0; attempt < 5; attempt++ {
		requestID, err := randomToken(reader, 16)
		if err != nil {
			redirectAuthorizeError(w, r, params, "server_error")
			return
		}
		request := authorizationRequest{
			ID: requestID, RequestID: requestID, ClientID: ClientID, RedirectURI: params.RedirectURI,
			State: params.State, Scope: Scope, CodeChallenge: params.CodeChallenge, CodeChallengeMethod: "S256",
			Status: statusPending, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(s.config.RequestTTL),
		}
		err = s.store.createRequest(r.Context(), request)
		if mongo.IsDuplicateKeyError(err) {
			continue
		}
		if err != nil {
			redirectAuthorizeError(w, r, params, "server_error")
			return
		}
		location := "/login/authorize?" + url.Values{"request_id": []string{requestID}}.Encode()
		http.Redirect(w, r, location, http.StatusSeeOther)
		return
	}
	redirectAuthorizeError(w, r, params, "server_error")
}

func redirectAuthorizeError(w http.ResponseWriter, r *http.Request, params authorizeParams, errorCode string) {
	callback, err := url.Parse(params.RedirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "validated redirect URI could not be parsed")
		return
	}
	query := callback.Query()
	query.Set("error", errorCode)
	query.Set("state", params.State)
	callback.RawQuery = query.Encode()
	http.Redirect(w, r, callback.String(), http.StatusFound)
}

func (s *Service) handleAuthorizeStatus(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 || len(values["request_id"]) != 1 || !validRequestID(values.Get("request_id")) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "request_id is invalid")
		return
	}
	request, err := s.store.requestByID(r.Context(), values.Get("request_id"))
	if errors.Is(err, mongo.ErrNoDocuments) {
		writeOAuthError(w, http.StatusNotFound, "invalid_request", "authorization request not found")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not read authorization request")
		return
	}
	status := s.authorizationRequestStatus(r, request)
	writeJSON(w, http.StatusOK, authorizeStatusResponse{Status: status, RequestID: request.RequestID, ClientID: request.ClientID, Scope: request.Scope})
}

func (s *Service) authorizationRequestStatus(r *http.Request, request authorizationRequest) string {
	if !s.now().Before(request.ExpiresAt) {
		return "expired"
	}
	switch request.Status {
	case statusDenied:
		return "denied"
	case statusPending:
		if _, ok := s.readSession(r); ok {
			return "approval_required"
		}
		return "login_required"
	default:
		return "completed"
	}
}
func (s *Service) handleAuthorizeDecision(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if !s.requireSameOrigin(r) {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "cross-origin request is not allowed")
		return
	}
	var input struct {
		RequestID string `json:"request_id"`
		Decision  string `json:"decision"`
	}
	if err := readJSONBody(w, r, &input); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !validRequestID(input.RequestID) || (input.Decision != "approve" && input.Decision != "deny") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "request_id or decision is invalid")
		return
	}
	claims, ok := s.readSession(r)
	if !ok {
		writeOAuthError(w, http.StatusUnauthorized, "login_required", "a valid web session is required")
		return
	}
	now := s.now()
	var codeDocument *authorizationCode
	var rawCode string
	var err error
	if input.Decision == "approve" {
		rawCode, err = randomToken(randomReaderOrDefault(s.random), 32)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not generate authorization code")
			return
		}
	}
	request, err := s.store.requestByID(r.Context(), input.RequestID)
	if errors.Is(err, mongo.ErrNoDocuments) {
		writeOAuthError(w, http.StatusNotFound, "invalid_request", "authorization request not found")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not read authorization request")
		return
	}
	if request.Status != statusPending || !now.Before(request.ExpiresAt) {
		writeOAuthError(w, http.StatusConflict, "invalid_grant", "authorization request is already completed or expired")
		return
	}
	if rawCode != "" {
		hash := secretHash(rawCode)
		codeDocument = &authorizationCode{
			ID: hash, CodeHash: hash, RequestID: request.RequestID, ClientID: request.ClientID,
			RedirectURI: request.RedirectURI, Scope: request.Scope, CodeChallenge: request.CodeChallenge,
			CodeChallengeMethod: request.CodeChallengeMethod, SessionClaims: claims,
			CreatedAt: now, ExpiresAt: now.Add(s.config.CodeTTL),
		}
	}
	storedDecision := statusDenied
	if input.Decision == "approve" {
		storedDecision = statusApproved
	}
	request, err = s.store.decideAuthorization(r.Context(), input.RequestID, storedDecision, claims, codeDocument, now)
	if errors.Is(err, errAuthorizationNotPending) {
		writeOAuthError(w, http.StatusConflict, "invalid_grant", "authorization request is already completed or expired")
		return
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "could not save authorization decision")
		return
	}
	callback, err := url.Parse(request.RedirectURI)
	if err != nil || validateLoopbackRedirect(request.RedirectURI) != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "stored redirect URI is invalid")
		return
	}
	query := callback.Query()
	if input.Decision == "approve" {
		query.Set("code", rawCode)
	} else {
		query.Set("error", "access_denied")
	}
	query.Set("state", request.State)
	callback.RawQuery = query.Encode()
	writeJSON(w, http.StatusOK, map[string]string{"redirect_uri": callback.String()})
}
