package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/sso"
)

const maxUserInfoResponseSize = 2 << 20

// sessionSubject preserves every legacy owner namespace except for the
// ambiguous default GitHub/Google case where the raw external ID contains a colon.
func sessionSubject(providerType sso.ProviderType, providerID, additionalPrefix, externalSubject string) string {
	switch providerType {
	case sso.ProviderTypeGitHub, sso.ProviderTypeGoogle:
		if additionalPrefix != "" {
			return additionalPrefix + ":" + externalSubject
		}
		defaultID := string(providerType)
		if providerID == "" {
			providerID = defaultID
		}
		if providerID != defaultID {
			return fmt.Sprintf("%s:%s:%s", providerType, providerID, externalSubject)
		}
		if strings.Contains(externalSubject, ":") {
			return fmt.Sprintf("sso2:%s:%s", providerType, base64.RawURLEncoding.EncodeToString([]byte(externalSubject)))
		}
		return fmt.Sprintf("%s:%s", providerType, externalSubject)
	case sso.ProviderTypeGenericOIDC:
		if providerID == "" {
			providerID = "oidc"
		}
		return fmt.Sprintf("oidc-%s:%s", providerID, externalSubject)
	case sso.ProviderTypeEntraID:
		if providerID == "" {
			providerID = "entra"
		}
		return fmt.Sprintf("entraid-%s:%s", providerID, externalSubject)
	default:
		return ""
	}
}

func newSessionMapClaims(identity sso.Identity, subject string, lifespan time.Duration) (jwt.MapClaims, error) {
	now := time.Now()
	customClaims := &pkgauth.CustomClaimType{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			Subject:   subject,
			Audience:  jwt.ClaimStrings{pkgauth.AudSession},
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(lifespan)),
		},
		Username:        identity.Username,
		IdpID:           identity.ProviderID,
		ExternalSubject: identity.ExternalSubject,
		Email:           identity.Email,
		Organization:    identity.Organization,
		OrganizationID:  identity.OrganizationID,
	}
	return pkgauth.NewMapClaims(customClaims)
}

// fetchRawUserInfo retains every JSON claim and avoids float64 ID coercion.
func fetchRawUserInfo(ctx context.Context, endpoint, accessToken string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch userinfo: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("userinfo endpoint returned status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUserInfoResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("read userinfo: %w", err)
	}
	if len(raw) > maxUserInfoResponseSize {
		return nil, fmt.Errorf("userinfo response exceeds %d bytes", maxUserInfoResponseSize)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var claims map[string]any
	if err := decoder.Decode(&claims); err != nil {
		return nil, fmt.Errorf("decode userinfo: %w", err)
	}
	if claims == nil {
		return nil, fmt.Errorf("decode userinfo: expected a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode userinfo: trailing JSON data")
	}
	return claims, nil
}

// decodeVerifiedRawTokenClaims decodes claims only after the enclosing
// provider library has validated the ID token and returned it as trusted.
func decodeVerifiedRawTokenClaims(rawToken string) (map[string]any, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("ID token must have three segments")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode ID token payload: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var claims map[string]any
	if err := decoder.Decode(&claims); err != nil {
		return nil, fmt.Errorf("decode ID token claims: %w", err)
	}
	if claims == nil {
		return nil, fmt.Errorf("ID token claims must be a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("ID token claims contain trailing JSON data")
	}
	return claims, nil
}
