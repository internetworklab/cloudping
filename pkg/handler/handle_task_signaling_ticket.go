package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const defaultTaskSignalingTicketTTL = 2 * time.Minute

// TaskSignalingTicketHandler exchanges an existing browser session for a
// short-lived JWT suitable for WebTransport, which does not carry cookies.
type TaskSignalingTicketHandler struct {
	JWTIssuer pkgauth.JWTIssuer
	Validator pkgauth.JWTValidator
	TTL       time.Duration
}

func (handler *TaskSignalingTicketHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	claims, _, err := handler.Validator.ParseToken(r.Context(), extractJWTFromRequest(r))
	if err != nil || claims == nil || claims.Subject == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "a valid browser session is required"})
		return
	}
	ttl := handler.TTL
	if ttl <= 0 {
		ttl = defaultTaskSignalingTicketTTL
	}
	now := time.Now()
	ticketClaims, err := pkgauth.NewMapClaims(&pkgauth.CustomClaimType{RegisteredClaims: jwt.RegisteredClaims{
		ID: uuid.NewString(), Subject: claims.Subject, Audience: jwt.ClaimStrings{pkgauth.AudSession},
		NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
	}})
	if err != nil {
		http.Error(w, "failed to prepare Task signaling ticket", http.StatusInternalServerError)
		return
	}
	token, err := handler.JWTIssuer.IssueToken(r.Context(), ticketClaims)
	if err != nil {
		http.Error(w, "failed to issue Task signaling ticket", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}{Token: token, ExpiresAt: now.Add(ttl).UTC()})
}
