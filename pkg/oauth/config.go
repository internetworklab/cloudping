package oauth

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/internetworklab/cloudping/pkg/auth"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	// ClientID is the fixed public OAuth client used by CloudPing CLI.
	ClientID = "cloudping-cli"
	// Scope is the only scope issued by this service.
	Scope = "cloudping"

	defaultSessionCookieName = "jwt"
	defaultTokenTTL          = time.Hour
	defaultRequestTTL        = 10 * time.Minute
	defaultCodeTTL           = 5 * time.Minute
	defaultDeviceTTL         = 10 * time.Minute
	defaultPollInterval      = 5 * time.Second
)

// Config configures the OAuth authorization server. Origin is the externally
// visible site root, not a callback URL. Zero durations use the documented
// defaults; negative durations are rejected.
type Config struct {
	Client            *mongo.Client
	Database          string
	Origin            string
	IssuerID          string
	TokenIssuer       auth.JWTIssuer
	SessionValidator  auth.JWTValidator
	SessionCookieName string
	TokenTTL          time.Duration
	RequestTTL        time.Duration
	CodeTTL           time.Duration
	DeviceTTL         time.Duration
	PollInterval      time.Duration
}

// Service implements the routes below /oauth after the Hub strips /api.
type Service struct {
	config Config
	store  *Store
	clock  func() time.Time
	random io.Reader
}

// NewService constructs an OAuth service backed by MongoDB.
func NewService(config Config) (*Service, error) {
	if config.Client == nil {
		return nil, fmt.Errorf("OAuth MongoDB client is required")
	}
	config.Database = strings.TrimSpace(config.Database)
	if config.Database == "" {
		return nil, fmt.Errorf("OAuth MongoDB database is required")
	}
	origin, err := normalizeOrigin(config.Origin)
	if err != nil {
		return nil, err
	}
	config.Origin = origin
	config.IssuerID = strings.TrimSpace(config.IssuerID)
	if config.IssuerID == "" {
		return nil, fmt.Errorf("OAuth issuer ID is required")
	}
	if config.TokenIssuer == nil {
		return nil, fmt.Errorf("OAuth token issuer is required")
	}
	if config.SessionValidator == nil {
		return nil, fmt.Errorf("OAuth session validator is required")
	}
	if config.SessionCookieName == "" {
		config.SessionCookieName = defaultSessionCookieName
	}
	if !validCookieName(config.SessionCookieName) {
		return nil, fmt.Errorf("OAuth session cookie name is invalid")
	}
	durations := []struct {
		name       string
		value      *time.Duration
		defaultVal time.Duration
	}{
		{"token TTL", &config.TokenTTL, defaultTokenTTL},
		{"authorization request TTL", &config.RequestTTL, defaultRequestTTL},
		{"authorization code TTL", &config.CodeTTL, defaultCodeTTL},
		{"device authorization TTL", &config.DeviceTTL, defaultDeviceTTL},
		{"device poll interval", &config.PollInterval, defaultPollInterval},
	}
	for _, item := range durations {
		if *item.value < 0 {
			return nil, fmt.Errorf("OAuth %s cannot be negative", item.name)
		}
		if *item.value == 0 {
			*item.value = item.defaultVal
		}
	}
	return &Service{
		config: config,
		store:  NewStore(config.Client, config.Database),
		clock:  time.Now,
		random: rand.Reader,
	}, nil
}

// EnsureIndexes creates the unique and TTL indexes required by the service.
func (s *Service) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("OAuth service is not initialized")
	}
	return s.store.EnsureIndexes(ctx)
}

// Handler returns the service as an http.Handler for direct Hub mounting.
func (s *Service) Handler() http.Handler { return s }

func validCookieName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", r) {
			return false
		}
	}
	return true
}
