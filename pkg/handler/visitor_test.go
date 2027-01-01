package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
)

type immediateVisitorTicket struct{}

func (immediateVisitorTicket) GetTicket(context.Context) (string, error) { return "test-ticket", nil }

func TestVisitorReturnToAndRandomIdentityClaims(t *testing.T) {
	keys := pkgauth.NewStaticSecretProvider([]byte("visitor-test-signing-key"))
	handler := &VisitorLoginHandler{
		JWTIssuer: pkgauth.NewStaticKeyJWTIssuer(keys, "visitor-test"),
		Validity:  time.Hour, TicketGenerator: immediateVisitorTicket{}, ProviderID: "visitor",
	}
	const target = "/login/device?user_code=WDJB-MJHT"
	req := httptest.NewRequest(http.MethodGet, "https://hub.example/api/login/as/visitor?return_to="+url.QueryEscape(target), nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusTemporaryRedirect || recorder.Header().Get("Location") != target {
		t.Fatalf("visitor redirect = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
	var tokenValue string
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == DefaultJWTCookieKey {
			tokenValue = cookie.Value
		}
	}
	claims := &pkgauth.CustomClaimType{}
	token, err := jwt.ParseWithClaims(tokenValue, claims, keys.GetSecret, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !token.Valid {
		t.Fatalf("parse visitor token: %v", err)
	}
	if claims.IdpID != "visitor" || claims.ExternalSubject == "" || claims.Subject != pkgauth.VisitorSubjectPrefix+claims.ExternalSubject || !strings.HasPrefix(claims.Username, "visitor-") {
		t.Fatalf("visitor identity semantics changed: %+v", claims)
	}
	assertReturnToCleared(t, recorder)
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "https://hub.example/api/login/as/visitor", nil))
	if second.Header().Get("Location") != "/" {
		t.Fatalf("visitor default redirect = %q", second.Header().Get("Location"))
	}
}
