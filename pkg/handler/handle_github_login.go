package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkggithub "github.com/internetworklab/cloudping/pkg/github"
	"github.com/internetworklab/cloudping/pkg/sso"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type GithubOAuthLoginNonceState struct {
	SessionId   string
	CurrentPage string
}

type GithubOAuthLoginHandler struct {
	SessionLifespan time.Duration

	// Must be specified, get it from Github OAuth app settings page
	GithubOAuthClientId string

	// Must be specified, get it from Github OAuth app settings page
	GithubOAuthAppSecret string

	// Must be specified, get it from Github OAuth app settings page
	GithubOAuthRedirURL string

	// If this is empty, we would use default value (see github docs) for it.
	GithubOAuthLoginPage string

	// If this is empty, we would use default value ("read:user")) for it.
	GithubOAuthScope string

	// If this is empty, we would use default value (see github docs) for it.
	GithubOAuthTokenEndpoint string

	// Optional profile and revocation endpoints. Empty values preserve the public GitHub defaults.
	GithubOAuthUserInfoURL   string
	GithubOAuthRevocationURL string
	AdditionalSubjectPrefix  string
	ProviderID               string
	ClaimMapping             sso.ClaimMapping

	LoginSuccessRedirectURL string

	TokenIssuer pkgauth.JWTIssuer
	NonceIssuer pkgauth.NonceIssuer
}

func (h *GithubOAuthLoginHandler) getGithubLoginPage() string {
	if h.GithubOAuthLoginPage != "" {
		return h.GithubOAuthLoginPage
	}
	return "https://github.com/login/oauth/authorize"
}

func (h *GithubOAuthLoginHandler) getGithubTokenEndpoint() string {
	if h.GithubOAuthTokenEndpoint != "" {
		return h.GithubOAuthTokenEndpoint
	}
	return "https://github.com/login/oauth/access_token"
}

func (h *GithubOAuthLoginHandler) getGithubOAuthScope() string {
	if h.GithubOAuthScope != "" {
		return h.GithubOAuthScope
	}
	scopes := []string{"read:user"}
	return strings.Join(scopes, " ")
}

func (h *GithubOAuthLoginHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if url := r.URL; url != nil {
		if strings.HasSuffix(url.Path, "/start") {
			h.handleStart(w, r)
			return
		} else if strings.HasSuffix(url.Path, "/auth") {
			h.handleAuthorizationCode(w, r)
			return
		}
	}
	h.handleNotFoundForThis(w, r)
}

func (h *GithubOAuthLoginHandler) getGithubOAuthRedirectURL(nonce string) string {
	urlVals := url.Values{}
	urlVals.Set("client_id", h.GithubOAuthClientId)
	urlVals.Set("redirect_uri", h.GithubOAuthRedirURL)
	urlVals.Set("scope", h.getGithubOAuthScope())
	urlVals.Set("state", nonce)
	urlObj, err := url.Parse(h.getGithubLoginPage())
	if err != nil {
		log.New(os.Stderr, "LoginHandler", 0).Println("Invalid github login page url:", err)
		return ""
	}
	urlObj.RawQuery = urlVals.Encode()
	return urlObj.String()
}

func (h *GithubOAuthLoginHandler) handleStart(w http.ResponseWriter, r *http.Request) {
	if !prepareLoginReturnTo(w, r) {
		return
	}
	ctx := r.Context()
	nonce, err := h.NonceIssuer.IssueNonce(ctx)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Failed to issue nonce"})
		return
	}

	cookieObj := h.BuildCookieFromToken(DefaultNonceCookieKey, nonce)
	http.SetCookie(w, cookieObj)

	redirURL := h.getGithubOAuthRedirectURL(nonce)
	if redirURL == "" {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Failed to determine redir url (internal error)"})
		return
	}
	http.Redirect(w, r, redirURL, http.StatusTemporaryRedirect)
}

func (h *GithubOAuthLoginHandler) handleAuthorizationCode(w http.ResponseWriter, r *http.Request) {
	// See rfc6749 section-4.1.2 and section-4.1.2.1
	// https://datatracker.ietf.org/doc/html/rfc6749#section-4.1.2.1
	if err := r.URL.Query().Get("error"); err != "" {
		errDesc := r.URL.Query().Get("error_description")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("%s: %s", err, errDesc)})
		return
	}

	ctx := r.Context()
	nonce := r.URL.Query().Get("state")
	nonceFromCookie, err := r.Cookie(DefaultNonceCookieKey)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Sprintf("Nonce is not found from the cookies: %v", err)})
		return
	}
	if nonceFromCookie == nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Sprintf("Nonce is not found from the cookies")})
		return
	}

	if nonceFromCookie.Value != nonce {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Sprintf("Nonce from the cookie does not match the nonce in the request")})
		return
	}

	valid, err := h.NonceIssuer.ValidateNonce(ctx, nonce)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Invalid nonce: %v", err)})
		return
	}
	if !valid {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Invalid nonce"})
		return
	}

	authZCode := r.URL.Query().Get("code")
	if authZCode == "" {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "No authorization code is found in the request"})
		return
	}

	bodyVals := url.Values{}
	bodyVals.Set("client_id", h.GithubOAuthClientId)
	bodyVals.Set("client_secret", h.GithubOAuthAppSecret)
	bodyVals.Set("code", authZCode)
	bodyVals.Set("redirect_uri", h.GithubOAuthRedirURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.getGithubTokenEndpoint(), strings.NewReader(bodyVals.Encode()))
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Failed to create request to github token endpoint"})
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	cli := http.DefaultClient
	resp, err := cli.Do(req)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Failed to get token from github: %+v", err)})
		return
	}
	defer resp.Body.Close()

	tokenResp := new(pkggithub.GithubTokenResponse)
	if err := json.NewDecoder(resp.Body).Decode(tokenResp); err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Failed to decode github token api response"})
		return
	}
	if h.GithubOAuthRevocationURL == "" {
		defer revokeGithubToken(h.GithubOAuthClientId, h.GithubOAuthAppSecret, tokenResp.AccessToken)
	} else {
		defer revokeGithubTokenAtURL(h.GithubOAuthClientId, h.GithubOAuthAppSecret, tokenResp.AccessToken, h.GithubOAuthRevocationURL)
	}

	userInfoURL := h.GithubOAuthUserInfoURL
	if userInfoURL == "" {
		userInfoURL = "https://api.github.com/user"
	}
	profile, err := fetchRawUserInfo(ctx, userInfoURL, tokenResp.AccessToken)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Failed to get Github user profile: %v", err)})
		return
	}

	providerID := h.ProviderID
	if providerID == "" {
		providerID = "github"
	}
	identity, err := sso.NormalizeIdentity(providerID, sso.ProviderTypeGitHub, h.ClaimMapping, profile)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: "Failed to normalize GitHub user identity"})
		return
	}
	subjectId := sessionSubject(sso.ProviderTypeGitHub, providerID, h.AdditionalSubjectPrefix, identity.ExternalSubject)

	claims, err := h.GetIdentityMapClaims(r, identity, subjectId)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Failed to get claims: %v", err)})
		return
	}

	token, err := h.TokenIssuer.IssueToken(ctx, claims)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Failed to issue token: %v", err)})
		return
	}

	cookieObj := h.BuildCookieFromToken(DefaultJWTCookieKey, token)
	http.SetCookie(w, cookieObj)

	log.Printf("User %s from github provider %q has been successfully logged in", identity.Username, providerID)
	redirectAfterLogin(w, r, h.LoginSuccessRedirectURL)
}

func (h *GithubOAuthLoginHandler) BuildCookieFromToken(name, value string) *http.Cookie {
	cookieObj := &http.Cookie{}
	cookieObj.HttpOnly = true
	cookieObj.Secure = true
	cookieObj.SameSite = http.SameSiteLaxMode
	cookieObj.Path = "/"
	cookieObj.Name = name
	cookieObj.Value = value
	return cookieObj
}

func (h *GithubOAuthLoginHandler) GetMapClaims(r *http.Request, subjectId string, username string) (jwt.MapClaims, error) {
	return newSessionMapClaims(sso.Identity{ProviderID: h.ProviderID, Username: username}, subjectId, h.SessionLifespan)
}

func (h *GithubOAuthLoginHandler) GetIdentityMapClaims(r *http.Request, identity sso.Identity, subjectID string) (jwt.MapClaims, error) {
	return newSessionMapClaims(identity, subjectID, h.SessionLifespan)
}

func revokeGithubToken(cliId, cliSec, token string) error {
	return revokeGithubTokenAtURL(cliId, cliSec, token, "")
}

func revokeGithubTokenAtURL(cliId, cliSec, token string, revocationURL string) error {
	u := revocationURL
	if u == "" {
		u = fmt.Sprintf("https://api.github.com/applications/%s/token", cliId)
	}
	var reqBody bytes.Buffer
	if err := json.NewEncoder(&reqBody).Encode(map[string]string{"access_token": token}); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, u, &reqBody)
	if err != nil {
		return err
	}
	req.SetBasicAuth(cliId, cliSec)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("failed to revoke token: status code %d", resp.StatusCode)
	}
	return nil
}

func (h *GithubOAuthLoginHandler) handleNotFoundForThis(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	json.NewEncoder(w).Encode(&pkgutils.ErrorResponse{Error: fmt.Sprintf("Path %s has no handler attached", r.URL.Path)})
}
