package cli

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/internetworklab/cloudping/pkg/webstatic"
	webassets "github.com/internetworklab/cloudping/web"
)

func isPublicAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

func isWebAuthExemptPath(path string, whitelist []string) bool {
	if path == "/login" || path == "/login/" || path == "/_next" || strings.HasPrefix(path, "/_next/") {
		return true
	}
	for _, allowed := range whitelist {
		allowed = strings.TrimSpace(allowed)
		if allowed == "/" {
			return true
		}
		allowed = strings.TrimRight(allowed, "/")
		if allowed == "" {
			continue
		}
		if path == allowed || strings.HasPrefix(path, allowed+"/") {
			return true
		}
	}
	return false
}

// assembleHubPublicHandler routes only /api and /api/* to the API. The single
// StripPrefix adapter preserves the Task service's internal /v1 routes while
// keeping every public API URL under /api.
func (hubCmd *HubCmd) assembleHubPublicHandler(
	ctx context.Context,
	muxerPublic http.Handler,
	staticHandler http.Handler,
	jwtValidator pkgauth.JWTValidator,
	keyProvider pkgauth.SecretProvider,
) (http.Handler, error) {
	if hubCmd.VisitorSessionTicketGenIntv <= 0 {
		return nil, fmt.Errorf("visitor ticket generation interval must be positive")
	}

	tokenIssuer := pkgauth.NewStaticKeyJWTIssuer(keyProvider, hubCmd.JWTIssuerId)
	tickIssuer := pkgauth.NewSharedTickingTicketGenerator(hubCmd.VisitorSessionTicketGenIntv)
	tickIssuer.Run(ctx)
	visitorLoginHandler := &pkghandler.VisitorLoginHandler{
		Validity:        hubCmd.VisitorSessionValidity,
		JWTIssuer:       tokenIssuer,
		TicketGenerator: tickIssuer,
	}
	nonceIssuer := &pkgauth.StaticKeyNonceIssuer{NonceLifespan: hubCmd.NonceValidity, SecretProvider: keyProvider}
	githubLoginHandler := &pkghandler.GithubOAuthLoginHandler{
		NonceIssuer: nonceIssuer, TokenIssuer: tokenIssuer, SessionLifespan: hubCmd.LoginSessionValidity,
		GithubOAuthClientId: os.Getenv(hubCmd.GithubOAuthClientIdFromEnv), GithubOAuthAppSecret: os.Getenv(hubCmd.GithubOAuthAppSecretFromEnv),
		GithubOAuthRedirURL: hubCmd.GithubOAuthRedirURL, LoginSuccessRedirectURL: "/",
	}
	googleLoginHandler := &pkghandler.GoogleOAuthLoginHandler{
		NonceIssuer: nonceIssuer, TokenIssuer: tokenIssuer, SessionLifespan: hubCmd.LoginSessionValidity,
		GoogleOAuthClientId: os.Getenv(hubCmd.GoogleOAuthClientIdFromEnv), GoogleOAuthClientSecret: os.Getenv(hubCmd.GoogleOAuthClientSecretFromEnv),
		GoogleOAuthRedirURL: hubCmd.GoogleOAuthRedirURL, LoginSuccessRedirectURL: "/",
	}

	loginMux := http.NewServeMux()
	loginMux.Handle("/login/as/visitor", visitorLoginHandler)
	loginMux.Handle("/login/as/github/", githubLoginHandler)
	loginMux.Handle("/login/as/google/", googleLoginHandler)
	loginMux.Handle("/login/exit", &pkghandler.LogoutHandler{})
	loginMux.Handle("/login/profile", &pkghandler.BasicProfileHandler{TokenValidator: jwtValidator})
	loginMux.Handle("/login/wt-ticket", &pkghandler.TaskSignalingTicketHandler{JWTIssuer: tokenIssuer, Validator: jwtValidator})

	if clientID := os.Getenv(hubCmd.IEdonOAuthClientIdFromEnv); clientID != "" {
		if clientSecret := os.Getenv(hubCmd.IEdonOAuthClientSecretFromEnv); clientSecret != "" {
			loginMux.Handle("/login/as/iedon/", &pkghandler.GenericOIDCLoginHandler{
				NonceIssuer: nonceIssuer, TokenIssuer: tokenIssuer, SessionLifespan: hubCmd.LoginSessionValidity,
				LoginSuccessRedirectURL: "/", ProviderName: "iedon", IssuerURL: "https://auth.iedon.net",
				ClientId: clientID, ClientSecret: clientSecret, RedirectURL: hubCmd.IEdonOAuthRedirURL,
			})
		}
	}
	if clientID := os.Getenv(hubCmd.KioubitOAuthClientIdFromEnv); clientID != "" {
		if clientSecret := os.Getenv(hubCmd.KioubitOAuthClientSecretFromEnv); clientSecret != "" {
			loginMux.Handle("/login/as/kioubit/", &pkghandler.GenericOIDCLoginHandler{
				NonceIssuer: nonceIssuer, TokenIssuer: tokenIssuer, SessionLifespan: hubCmd.LoginSessionValidity,
				LoginSuccessRedirectURL: "/", ProviderName: "kioubit", IssuerURL: "https://dn42.g-load.eu",
				ClientId: clientID, ClientSecret: clientSecret, RedirectURL: hubCmd.KioubitOAuthRedirURL,
			})
		}
	}
	if tenantID := os.Getenv(hubCmd.EntraIDTenantIdFromEnv); tenantID != "" {
		if clientID := os.Getenv(hubCmd.EntraIDClientIdFromEnv); clientID != "" {
			if clientSecret := os.Getenv(hubCmd.EntraIDClientSecretFromEnv); clientSecret != "" {
				credential, err := confidential.NewCredFromSecret(clientSecret)
				if err != nil {
					return nil, fmt.Errorf("create Entra ID credential: %w", err)
				}
				authority := fmt.Sprintf("https://login.microsoftonline.com/%s", tenantID)
				msalClient, err := confidential.New(authority, clientID, credential)
				if err != nil {
					return nil, fmt.Errorf("create Entra ID MSAL client: %w", err)
				}
				loginMux.Handle("/login/as/entra/", &pkghandler.EntraIDLoginHandler{
					NonceIssuer: nonceIssuer, TokenIssuer: tokenIssuer, SessionLifespan: hubCmd.LoginSessionValidity,
					LoginSuccessRedirectURL: "/", EntraIDTenantID: tenantID, EntraIDClientID: clientID,
					EntraIDClientSecret: clientSecret, EntraIDRedirURL: hubCmd.EntraIDRedirURL, MSALClient: msalClient,
				})
			}
		}
	}

	var anonymousAPI http.Handler
	if hubCmd.AllowAnonymous {
		anonymousAPI = muxerPublic
	}
	authenticatedAPI := pkghandler.WithJWTAuth(muxerPublic, jwtValidator, anonymousAPI)
	apiWithLogin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/login/") {
			loginMux.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/wt" {
			// The WebTransport handler owns its cookie-or-offer-ticket chain.
			// The outer API middleware must not reject a cookieless extended
			// CONNECT before that fallback can require task_offer authentication.
			muxerPublic.ServeHTTP(w, r)
			return
		}
		authenticatedAPI.ServeHTTP(w, r)
	})
	publicAPI := http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" {
			r.URL.Path = "/"
			r.URL.RawPath = ""
		}
		apiWithLogin.ServeHTTP(w, r)
	}))

	webHandler := staticHandler
	if hubCmd.RedirectIfNoAuth != "" {
		redirectURL, err := url.Parse(hubCmd.RedirectIfNoAuth)
		if err != nil {
			return nil, fmt.Errorf("invalid redirect-if-no-auth URL: %w", err)
		}
		redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Printf("request intercepted: uri: %s, remote: %s", r.RequestURI, pkgutils.GetRemoteAddr(r))
			http.Redirect(w, r, redirectURL.String(), http.StatusTemporaryRedirect)
		})
		webHandler = pkghandler.WithJWTAuth(staticHandler, jwtValidator, redirect)
	}
	publicWeb := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebAuthExemptPath(r.URL.Path, hubCmd.WhiteListPaths) {
			staticHandler.ServeHTTP(w, r)
			return
		}
		webHandler.ServeHTTP(w, r)
	})

	var publicHandler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublicAPIPath(r.URL.Path) {
			publicAPI.ServeHTTP(w, r)
			return
		}
		publicWeb.ServeHTTP(w, r)
	})
	publicHandler = pkghandler.WithLog(publicHandler)
	publicHandler = pkghandler.WithSlidingWindowRatelimit(publicHandler, hubCmd.PublicSlidingWindowRateLimitWindowLength, hubCmd.PublicSlidingWindowRateLimitNumRequests, pkgutils.GetRemoteAddr)
	log.Printf("Web whitelist: %s", strings.Join(hubCmd.WhiteListPaths, ", "))
	return publicHandler, nil
}

func (hubCmd *HubCmd) newHubPublicHandler(
	ctx context.Context,
	sharedCtx *pkgutils.GlobalSharedContext,
	muxerPublic http.Handler,
	jwtValidator pkgauth.JWTValidator,
	keyProvider pkgauth.SecretProvider,
) (http.Handler, error) {
	distFS, err := webassets.DistFS()
	if err != nil {
		return nil, fmt.Errorf("access embedded web assets: %w", err)
	}
	if !webassets.HasDistAssets() {
		log.Printf("WARNING: no web assets embedded into this binary; build the frontend first (cd web && npm ci && npm run build) before go build")
	}
	var versionFallback []byte
	if sharedCtx != nil && sharedCtx.BuildVersion != nil {
		versionFallback = sharedCtx.BuildVersion.Raw()
	}
	staticHandler, err := webstatic.NewHandler(distFS, webstatic.WithVersionTextFallback(versionFallback))
	if err != nil {
		return nil, fmt.Errorf("create static web assets handler: %w", err)
	}
	return hubCmd.assembleHubPublicHandler(ctx, muxerPublic, staticHandler, jwtValidator, keyProvider)
}
