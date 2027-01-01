package oauth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/auth"
)

// ServeHTTP handles /oauth/... paths after the Hub has stripped /api.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if len(r.URL.RequestURI()) > maxURLBytes {
		writeOAuthError(w, http.StatusRequestURITooLong, "invalid_request", "request URL is too long")
		return
	}
	switch r.URL.Path {
	case "/oauth/authorize":
		s.handleAuthorize(w, r)
	case "/oauth/authorize/decision":
		s.handleAuthorizeDecision(w, r)
	case "/oauth/device_authorization":
		s.handleDeviceAuthorization(w, r)
	case "/oauth/device":
		s.handleDeviceStatus(w, r)
	case "/oauth/device/decision":
		s.handleDeviceDecision(w, r)
	case "/oauth/token":
		s.handleToken(w, r)
	default:
		writeOAuthError(w, http.StatusNotFound, "invalid_request", "OAuth endpoint not found")
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	response := map[string]string{"error": code}
	if description != "" {
		response["error_description"] = description
	}
	writeJSON(w, status, response)
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "HTTP method is not allowed")
	return false
}

func (s *Service) now() time.Time {
	if s.clock == nil {
		return time.Now().UTC()
	}
	return s.clock().UTC()
}

func (s *Service) readSession(r *http.Request) (jwt.MapClaims, bool) {
	if s == nil || s.config.SessionValidator == nil {
		return nil, false
	}
	cookie, err := r.Cookie(s.config.SessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, false
	}
	registered, customAny, err := s.config.SessionValidator.ParseToken(r.Context(), cookie.Value)
	if err != nil || registered == nil || registered.Subject == "" || !slices.Contains(registered.Audience, auth.AudSession) {
		return nil, false
	}
	var custom *auth.CustomClaimType
	switch value := customAny.(type) {
	case *auth.CustomClaimType:
		custom = value
	case auth.CustomClaimType:
		copy := value
		custom = &copy
	case nil:
		custom = &auth.CustomClaimType{}
	default:
		return nil, false
	}
	if custom == nil {
		return nil, false
	}
	snapshot := *custom
	snapshot.RegisteredClaims = *registered
	claims, err := auth.NewMapClaims(&snapshot)
	if err != nil {
		return nil, false
	}
	return claims, true
}

func (s *Service) requireSameOrigin(r *http.Request) bool {
	if fetchSite := r.Header.Get("Sec-Fetch-Site"); fetchSite != "" && fetchSite != "same-origin" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 1 && !strings.Contains(origins[0], ",") {
		origin, err := normalizeOrigin(origins[0])
		return err == nil && origin == s.config.Origin
	}
	if len(origins) != 0 {
		return false
	}
	referer := r.Header.Get("Referer")
	if referer == "" {
		return false
	}
	u, err := url.Parse(referer)
	if err != nil || u == nil || u.User != nil || u.Host == "" {
		return false
	}
	origin, err := normalizeOrigin(u.Scheme + "://" + u.Host)
	return err == nil && origin == s.config.Origin
}

func durationSeconds(duration time.Duration) int64 {
	seconds := int64(duration / time.Second)
	if duration%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		return 1
	}
	return seconds
}
