package handler

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const (
	DefaultReturnToCookieKey = "login_return_to"
	maxReturnToLength        = 2048
	loginReturnToLifetime    = 10 * time.Minute
)

func validateLoginReturnTo(raw string) error {
	if raw == "" || len(raw) > maxReturnToLength || !utf8.ValidString(raw) {
		return fmt.Errorf("return_to must contain 1..%d bytes of valid UTF-8", maxReturnToLength)
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return fmt.Errorf("return_to must not contain control characters")
	}
	if strings.ContainsRune(raw, rune(92)) || strings.Contains(strings.ToLower(raw), "%5c") {
		return fmt.Errorf("return_to must not contain backslashes")
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return fmt.Errorf("return_to must be an absolute path with one leading slash")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse return_to: %w", err)
	}
	if parsed.IsAbs() || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil || parsed.Opaque != "" {
		return fmt.Errorf("return_to must not contain a scheme, host, userinfo, or opaque URI")
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("return_to must not contain a fragment")
	}
	if !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") || strings.ContainsRune(parsed.Path, rune(92)) {
		return fmt.Errorf("return_to has an ambiguous path")
	}
	if strings.IndexFunc(parsed.Path, unicode.IsControl) >= 0 {
		return fmt.Errorf("return_to path must not contain encoded control characters")
	}
	return nil
}

func loginReturnToCookie(value string, expires time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     DefaultReturnToCookieKey,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(loginReturnToLifetime / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
}

func clearLoginReturnTo(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     DefaultReturnToCookieKey,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// prepareLoginReturnTo validates and stores only a local absolute path.
// A fresh login without return_to clears any stale target from an abandoned flow.
func prepareLoginReturnTo(w http.ResponseWriter, r *http.Request) bool {
	values, present := r.URL.Query()["return_to"]
	if !present {
		clearLoginReturnTo(w)
		return true
	}
	if len(values) != 1 || validateLoginReturnTo(values[0]) != nil {
		clearLoginReturnTo(w)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "Invalid return_to; expected a same-origin absolute path"})
		return false
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(values[0]))
	http.SetCookie(w, loginReturnToCookie(encoded, time.Now().Add(loginReturnToLifetime)))
	return true
}

// redirectAfterLogin consumes the target before redirecting. Cookie contents
// are validated again because clients can send arbitrary cookies.
func redirectAfterLogin(w http.ResponseWriter, r *http.Request, fallback string) {
	redirectAfterLoginWithTarget(w, r, fallback, "")
}

// redirectAfterLoginWithTarget also supports visitor login, whose start and
// success response are the same request so a newly set cookie cannot be read.
func redirectAfterLoginWithTarget(w http.ResponseWriter, r *http.Request, fallback, validatedTarget string) {
	target := fallback
	if target == "" {
		target = "/"
	}
	if validatedTarget != "" && validateLoginReturnTo(validatedTarget) == nil {
		target = validatedTarget
	} else if cookie, err := r.Cookie(DefaultReturnToCookieKey); err == nil {
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(cookie.Value)
		if decodeErr == nil && validateLoginReturnTo(string(decoded)) == nil {
			target = string(decoded)
		}
	}
	clearLoginReturnTo(w)
	http.Redirect(w, r, target, http.StatusTemporaryRedirect)
}

func validatedRequestReturnTo(r *http.Request) string {
	values := r.URL.Query()["return_to"]
	if len(values) == 1 && validateLoginReturnTo(values[0]) == nil {
		return values[0]
	}
	return ""
}
