package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/agentexec"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/enrichment"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/hubrtc"
	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	pkgproxy "github.com/internetworklab/cloudping/pkg/proxy"
	pkgsafemap "github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	"github.com/internetworklab/cloudping/pkg/taskmongo"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/webrtc/v4"
	quicGo "github.com/quic-go/quic-go"
	"github.com/quic-go/webtransport-go"
)

var upgrader = websocket.Upgrader{}

type HubCmd struct {
	PublicHTTPListenAddress  string `name:"public-http-listen-address" help:"The address to listen on for public operations"`
	PublicHTTPSListenAddress string `name:"public-https-listen-address" help:"The host:port to listen on for public HTTPS; empty disables HTTPS"`
	PublicHTTP3ListenAddress string `name:"public-http3-listen-address" help:"The host:port to listen on for public HTTP/3 over UDP; empty disables HTTP/3"`
	WebSocketListenAddress   string `name:"mtls-websocket-listen-address" help:"The address to listen on for private operations"`
	QUICMTLSListenAddress    string `name:"mtls-quic-listen-address" help:"The address to listen on for QUIC"`
	QUICJWTAuthListenAddress string `name:"jwt-quic-listen-address" help:"Address to listen on for JWT-authenticated QUIC signaling" default:":18448"`

	WebSocketPath    string `help:"The path to the WebSocket upgrade handler" default:"/ws"`
	WebSocketTimeout string `help:"The timeout for a WebSocket connection" default:"60s"`

	// Certificates to present to the clients when the hub itself is acting as a server.
	ServerCert    string `help:"The path to the server certificate" type:"path"`
	ServerCertKey string `help:"The path to the server certificate key" type:"path"`

	ResolverAddress         string `help:"The address of the resolver to use for DNS resolution" default:"172.20.0.53:53"`
	OutOfRespondRangePolicy string `help:"The policy to apply when a target is out of the respond range of a node" enum:"allow,deny" default:"allow"`
	MinPktInterval          string `help:"The minimum interval between packets"`
	MaxPktTimeout           string `help:"The maximum timeout for a packet"`
	PktCountClamp           *int   `help:"The maximum number of packets to send for a single ping task"`

	JWTAuthSecretFromEnv  string        `name:"jwt-auth-secret-from-env" help:"Name of the environment variable that contains the JWT secret"`
	JWTAuthSecretFromFile string        `name:"jwt-auth-secret-from-file" help:"Path to the file that contains the JWT secret"`
	JWTIssuerId           string        `name:"jwt-issuer-id" help:"The issuer ID to use when issuing JWT tokens" default:"cloudping-hub"`
	SessionTTL            time.Duration `name:"session-ttl" help:"The time-to-live for issued sessions" default:"1h"`
	AllowAnonymous        bool          `name:"allow-anonymous" help:"Set this to true to allow anonymous visitor (i.e. those who can not present a valid token in their request)" default:"true"`
	RejectVisitor         bool          `name:"reject-visitor" help:"Reject requests from visitors (subjects with the 'visitor:' prefix)" default:"false"`

	RedirectIfNoAuth string   `name:"redirect-if-no-auth" help:"The URL to redirect Web users to when no valid authentication is found" default:"/login"`
	WhiteListPaths   []string `name:"add-white-list-path" help:"Additional Web paths and subpaths that do not require authentication; never bypasses API authentication"`

	VisitorSessionValidity      time.Duration `name:"validity-of-visitor-session" help:"Validity of visitor session" default:"168h"`
	VisitorSessionTicketGenIntv time.Duration `name:"visitor-jwt-ticket-gen-intv" help:"Interval at which visitor login tickets are generated" default:"1s"`
	LoginSessionValidity        time.Duration `name:"named-session-validity" help:"Validity of named SSO login sessions" default:"168h"`
	NonceValidity               time.Duration `name:"nonce-validity" help:"Validity of temporary signed nonces" default:"5m"`

	GithubOAuthClientIdFromEnv  string `name:"github-oauth-client-id-from-env" help:"Name of the environment variable that contains the Github OAuth client ID" default:"GITHUB_OAUTH_CLIENT_ID"`
	GithubOAuthAppSecretFromEnv string `name:"github-oauth-app-secret-from-env" help:"Name of the environment variable that contains the Github OAuth app secret" default:"GITHUB_OAUTH_APP_SECRET"`
	GithubOAuthRedirURL         string `name:"github-oauth-redir-url" help:"The GitHub OAuth redirect URL"`

	GoogleOAuthClientIdFromEnv     string `name:"google-oauth-client-id-from-env" help:"Name of the environment variable that contains the Google OAuth client ID" default:"GOOGLE_OAUTH_CLIENT_ID"`
	GoogleOAuthClientSecretFromEnv string `name:"google-oauth-client-secret-from-env" help:"Name of the environment variable that contains the Google OAuth client secret" default:"GOOGLE_OAUTH_CLIENT_SECRET"`
	GoogleOAuthRedirURL            string `name:"google-oauth-redir-url" help:"The Google OAuth redirect URL"`

	IEdonOAuthClientIdFromEnv     string `name:"iedon-oauth-client-id-from-env" help:"Name of the environment variable that contains the iEdon OAuth client ID" default:"IEDON_OAUTH_CLIENT_ID"`
	IEdonOAuthClientSecretFromEnv string `name:"iedon-oauth-client-secret-from-env" help:"Name of the environment variable that contains the iEdon OAuth client secret" default:"IEDON_OAUTH_CLIENT_SECRET"`
	IEdonOAuthRedirURL            string `name:"iedon-oauth-redir-url" help:"The iEdon OAuth redirect URL"`

	KioubitOAuthClientIdFromEnv     string `name:"kioubit-oauth-client-id-from-env" help:"Name of the environment variable that contains the Kioubit OAuth client ID" default:"KIOUBIT_OAUTH_CLIENT_ID"`
	KioubitOAuthClientSecretFromEnv string `name:"kioubit-oauth-client-secret-from-env" help:"Name of the environment variable that contains the Kioubit OAuth client secret" default:"KIOUBIT_OAUTH_CLIENT_SECRET"`
	KioubitOAuthRedirURL            string `name:"kioubit-oauth-redir-url" help:"The Kioubit OAuth redirect URL"`

	EntraIDTenantIdFromEnv     string `name:"entra-id-tenant-id-from-env" help:"Name of the environment variable that contains the Microsoft Entra ID tenant ID" default:"ENTRA_ID_TENANT_ID"`
	EntraIDClientIdFromEnv     string `name:"entra-id-client-id-from-env" help:"Name of the environment variable that contains the Microsoft Entra ID client ID" default:"ENTRA_ID_CLIENT_ID"`
	EntraIDClientSecretFromEnv string `name:"entra-id-client-secret-from-env" help:"Name of the environment variable that contains the Microsoft Entra ID client secret" default:"ENTRA_ID_CLIENT_SECRET"`
	EntraIDRedirURL            string `name:"entra-id-redir-url" help:"The Microsoft Entra ID OAuth redirect URL"`

	UpstreamIP2LocationAPIEndpoint string `name:"upstream-ip2loc-api-endpoint" help:"The upstream IP2Location API endpoint" default:"https://api.ip2location.io/v2/"`
	UpstreamIP2LocationAPIKeyEnv   string `name:"upstream-ip2loc-apikey-env" help:"Name of the environment variable that contains the IP2Location API key" default:"IP2LOCATION_API_KEY"`

	UpstreamIPRegistryAPIEndpoint string `name:"upstream-ipregistry-apiendpoint" help:"The upstream IPRegistry APIEndpoint, it's needed when the hub also act as a IPRegistry proxy" default:"https://api.ipregistry.co"`
	UpstreamIpRegistryAPIKeyEnv   string `name:"upstream-ipregistry-apikey-env" help:"The env that stores the apikey for accessing the upstream IPRegistry API, it's needed when the hub also act as a IPRegistry proxy" default:"IPREGISTRY_API_KEY"`

	MaxMindCityMMDBFile string `name:"maxmind-city-mmdb" help:"Path to the MaxMind GeoLite2-City MMDB file for the MaxMind proxy service"`
	MaxMindASNMMDBFile  string `name:"maxmind-asn-mmdb" help:"Path to the MaxMind GeoLite2-ASN MMDB file for the MaxMind proxy service"`

	PublicSlidingWindowRateLimitWindowLength time.Duration `name:"public-sw-rl-window-len" help:"The window length for the public sliding window rate limiter" default:"15s"`
	PublicSlidingWindowRateLimitNumRequests  int           `name:"public-sw-rl-num-reqs" help:"The maximum number of requests per window for the public sliding window rate limiter" default:"300"`

	RequireLivenessCheck bool `name:"require-liveness-check" help:"Require agent to support liveness check for being allowed to show up in the API" default:"true"`

	SubjectBlacklistTxtPath string `name:"subj-blacklist-path" help:"Path to the blacklist text file, one subject id per a line"`

	MRTQueryServiceBackendURL              string `name:"mrt-query-service-backend-url" help:"URL of the MRT query service backend" default:""`
	MRTQueryServiceBearerTokenEnv          string `name:"mrt-query-service-bearer-token" help:"Env of bearer/JWT token (Authorization: bearer <token>) for the MRT query service backend" default:""`
	MRTQueryServiceCFAccessClientIdEnv     string `name:"mrt-query-service-cf-access-client-id" help:"Env of the Cloudflare Access client ID for the MRT query service backend, only needed when the backend is secured by Cloudflare ZeroTrust and aceepting Cloudflare Service Token as authentication" default:""`
	MRTQueryServiceCFAccessClientSecretEnv string `name:"mrt-query-service-cf-access-client-secret" help:"Env of the Cloudflare Access client secret for the MRT query service backend, only needed when the backend is secured by Cloudflare ZeroTrust and aceepting Cloudflare Service Token as authentication" default:""`

	IPInfoProviderName      string        `name:"ipinfo-provider-name" help:"Logical dynamic IPInfo provider used for probe enrichment" default:"auto"`
	IPInfoEnrichmentTimeout time.Duration `name:"ipinfo-enrichment-timeout" help:"Total best-effort IPInfo enrichment budget for each probe event" default:"1s"`

	WebRTCUDPMuxListenAddress string   `name:"webrtc-udp-mux-listen-address" help:"Fixed UDP listen address shared by all hub WebRTC sessions; requires at least one public IP"`
	WebRTCPublicIPs           []string `name:"webrtc-public-ip" help:"Public IPv4 or IPv6 address advertised as the hub host candidate; repeat for dual stack"`

	MongoDBURIFromEnv string   `name:"mongodb-uri-from-env" help:"Name of the required environment variable containing the MongoDB URI" default:"CLOUDPING_MONGODB_URI"`
	MongoDBDatabase   string   `name:"mongodb-database" help:"MongoDB database used by persistent Task APIs" default:"cloudping"`
	TaskExecutor      string   `name:"task-executor" help:"Persistent Task executor: agent, none, or explicit local mock" enum:"none,agent,mock" default:"agent"`
	MockTaskSources   []string `name:"mock-task-source" help:"Source name exposed by the mock executor; repeat for multiple sources"`
}

func (hubCmd *HubCmd) getJWTSecret() ([]byte, error) {
	return getJWTSecFromSomewhere(hubCmd.JWTAuthSecretFromEnv, hubCmd.JWTAuthSecretFromFile)
}

const defaultWebSocketTimeout = 60 * time.Second

func (hubCmd *HubCmd) tryRegisterMRTProxyService(muxerPublic *http.ServeMux) error {
	if mrtURL := hubCmd.MRTQueryServiceBackendURL; mrtURL != "" {
		mrtProxyHandler, err := pkghandler.NewMRTQueryProxyHandler(
			mrtURL,
			"/proxy/mrt",
		)

		if err != nil {
			return err
		}

		if bearerToken := os.Getenv(hubCmd.MRTQueryServiceBearerTokenEnv); bearerToken != "" {
			mrtProxyHandler = pkghandler.WithBearerToken(mrtProxyHandler, bearerToken)
		}

		if cfCliId := os.Getenv(hubCmd.MRTQueryServiceCFAccessClientIdEnv); cfCliId != "" {
			if cfSec := os.Getenv(hubCmd.MRTQueryServiceCFAccessClientSecretEnv); cfSec != "" {
				mrtProxyHandler = pkghandler.WithCFServiceToken(mrtProxyHandler, cfCliId, cfSec)
			}
		}

		muxerPublic.Handle("/proxy/mrt/", mrtProxyHandler)
	}
	return nil
}

func (hubCmd *HubCmd) tryRegisterMaxMindMMDBProxyService(ctx context.Context, muxerPublic *http.ServeMux) error {

	if cityFile := hubCmd.MaxMindCityMMDBFile; cityFile != "" {
		if asnFile := hubCmd.MaxMindASNMMDBFile; asnFile != "" {
			maxmindAdapter, err := pkgipinfo.NewMaxMindMMDBAdapter("maxmind-proxy", cityFile, asnFile)
			if err != nil {
				return fmt.Errorf("failed to create MaxMind proxy handler: %w", err)
			}
			maxmindAdapter.Run(ctx)
			maxmindHandler, err := pkgproxy.NewMaxMindProxyHandler(maxmindAdapter)
			if err != nil {
				return fmt.Errorf("failed to create MaxMind proxy handler: %w", err)
			}
			muxerPublic.Handle("/proxy/maxmind", maxmindHandler)
			log.Printf("Registered MaxMind proxy service: city=%s, asn=%s", cityFile, asnFile)
			return nil

		}
	}

	return nil
}

func (hubCmd HubCmd) Run(sharedCtx *pkgutils.GlobalSharedContext) error {
	hubCmd.MongoDBURIFromEnv = strings.TrimSpace(hubCmd.MongoDBURIFromEnv)
	if hubCmd.MongoDBURIFromEnv == "" {
		return fmt.Errorf("--mongodb-uri-from-env must name an environment variable")
	}
	mongoURI := strings.TrimSpace(os.Getenv(hubCmd.MongoDBURIFromEnv))
	if mongoURI == "" {
		return fmt.Errorf("MongoDB is required: set %s to a replica-set connection URI", hubCmd.MongoDBURIFromEnv)
	}
	var minPktInterval *time.Duration
	var maxPktTimeout *time.Duration
	if hubCmd.IPInfoEnrichmentTimeout <= 0 {
		return fmt.Errorf("IPInfo enrichment timeout must be positive")
	}
	if hubCmd.IPInfoProviderName == "" {
		hubCmd.IPInfoProviderName = autoProviderName
	}

	if hubCmd.MinPktInterval != "" {
		intv, err := time.ParseDuration(hubCmd.MinPktInterval)
		if err != nil {
			return fmt.Errorf("failed to parse min packet interval: %v", err)
		}
		log.Printf("Parsed min packet interval: %s", intv.String())
		minPktInterval = &intv
	}
	if hubCmd.MaxPktTimeout != "" {
		tmt, err := time.ParseDuration(hubCmd.MaxPktTimeout)
		if err != nil {
			return fmt.Errorf("failed to parse max packet timeout: %v", err)
		}
		log.Printf("Parsed max packet timeout: %s", tmt.String())
		maxPktTimeout = &tmt
	}

	if hubCmd.PktCountClamp != nil {
		log.Printf("PktCountClamp is set to %d", *hubCmd.PktCountClamp)
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	serveErrors := make(chan error, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hubSettings := webrtc.SettingEngine{}
	if err := hubSettings.SetAnsweringDTLSRole(webrtc.DTLSRoleServer); err != nil {
		return fmt.Errorf("configure hub DTLS server role: %w", err)
	}
	if hubCmd.WebRTCUDPMuxListenAddress == "" && len(hubCmd.WebRTCPublicIPs) > 0 {
		return fmt.Errorf("WebRTC public IPs require --webrtc-udp-mux-listen-address")
	}
	if hubCmd.WebRTCUDPMuxListenAddress != "" {
		settings, mux, err := hubrtc.NewUDPMux(hubCmd.WebRTCUDPMuxListenAddress, hubCmd.WebRTCPublicIPs)
		if err != nil {
			return fmt.Errorf("configure hub WebRTC UDP mux: %w", err)
		}
		hubSettings = settings
		defer mux.Close()
		log.Printf("WebRTC UDP mux listening on %s with %d public addresses", mux.LocalAddr(), len(hubCmd.WebRTCPublicIPs))
	}

	sm := pkgsafemap.NewSafeMap()
	defer sm.Close()
	cr := pkgnodereg.NewConnRegistry(sm)
	ipInfoRegistry := ipinfobackhaul.NewRegistry()
	ipInfoBackhaul := ipinfobackhaul.NewHub(ipinfobackhaul.Config{SettingEngine: hubSettings})
	backhaulHub := backhaul.NewHub(backhaul.Config{SettingEngine: hubSettings})
	providerAdapter, err := ipInfoRegistry.GetAdapter(hubCmd.IPInfoProviderName)
	if err != nil {
		return fmt.Errorf("select IPInfo provider: %w", err)
	}
	eventEnricher := &enrichment.Enricher{Provider: providerAdapter, Timeout: hubCmd.IPInfoEnrichmentTimeout}
	backhaulHub.SetEventEnricher(eventEnricher.Enrich)
	controlMTLS := &pkgnodereg.ControlServer{
		Registry: cr, Backhaul: backhaulHub, IPInfoRegistry: ipInfoRegistry, IPInfoBackhaul: ipInfoBackhaul,
	}
	defer cr.Shutdown(context.Background())
	defer ipInfoRegistry.Shutdown()

	wsTimeout := defaultWebSocketTimeout
	if timeout, err := time.ParseDuration(hubCmd.WebSocketTimeout); err == nil && int64(timeout) >= 0 {
		wsTimeout = timeout
	}

	certPool, err := pkgutils.LoadSystemCAPool()
	if err != nil {
		return err
	}
	// TLSConfig when functioning as a server (i.e. we are the server, while the peer is the client)
	privateServerSideTLSCfg := &tls.Config{
		ClientAuth:         tls.RequireAndVerifyClientCert,
		ClientCAs:          certPool,
		InsecureSkipVerify: false,
		NextProtos:         []string{"h3"},
	}
	if (hubCmd.ServerCert == "") != (hubCmd.ServerCertKey == "") {
		return fmt.Errorf("TLS requires both --server-cert and --server-cert-key")
	}
	if hubCmd.ServerCert != "" {
		reloader, err := newCertificateReloader(hubCmd.ServerCert, hubCmd.ServerCertKey)
		if err != nil {
			return fmt.Errorf("load server certificate: %w", err)
		}
		privateServerSideTLSCfg.GetCertificate = reloader.getCertificate
		reloaderDone := make(chan struct{})
		go func() {
			defer close(reloaderDone)
			reloader.run(ctx)
		}()
		defer func() {
			cancel()
			<-reloaderDone
		}()
		log.Printf("Loaded server certificate with hot reload: %s and key: %s", hubCmd.ServerCert, hubCmd.ServerCertKey)
	}
	if listenAddress := hubCmd.QUICMTLSListenAddress; listenAddress != "" {
		quicListener, err := quicGo.ListenAddr(listenAddress, privateServerSideTLSCfg, nil)
		if err != nil {
			return fmt.Errorf("listen on mTLS QUIC address %s: %w", listenAddress, err)
		}
		defer quicListener.Close()
		quicHandler := pkghandler.QUICHandler{Control: controlMTLS, Timeout: wsTimeout, Listener: quicListener}
		go quicHandler.Serve()
		log.Printf("Listening and serving on %s for mtls-authenticated QUIC operations", listenAddress)
	}

	wsHandler := pkghandler.NewWebsocketHandler(&upgrader, controlMTLS, wsTimeout)
	resolver := pkgutils.NewCustomResolver(&hubCmd.ResolverAddress, 10*time.Second)

	jwtSec, err := hubCmd.getJWTSecret()
	if err != nil {
		return fmt.Errorf("failed to get JWT secret: %v", err)
	}

	ip2locProxyHandler := &pkgproxy.IP2LocationProxyHandler{
		Requestor: &pkgipinfo.IP2LocationIPInfoAdapter{
			CustomName:  "ip2location-upstream",
			APIEndpoint: hubCmd.UpstreamIP2LocationAPIEndpoint,
		},
		APIKey: os.Getenv(hubCmd.UpstreamIP2LocationAPIKeyEnv),
	}

	ipregistryProxyHandler := &pkgproxy.IPRegistryProxyHandler{
		APIKey: os.Getenv(hubCmd.UpstreamIpRegistryAPIKeyEnv),
		Requestor: &pkgipinfo.IPRegistryAdapter{
			Name:        "ipregistry-upstream",
			APIEndpoint: hubCmd.UpstreamIPRegistryAPIEndpoint,
		},
	}

	// muxerPrivate is for privileged rw operations
	muxerPrivate := http.NewServeMux()
	muxerPrivate.Handle(hubCmd.WebSocketPath, wsHandler)

	// muxerPublic is for public low-privileged operations
	muxerPublic := http.NewServeMux()
	muxerPublic.Handle("/version", pkghandler.NewVersionHandler(sharedCtx))
	muxerPublic.Handle("/count", pkghandler.NewCountHandler(0))
	muxerPublic.Handle("/profile", &pkghandler.ProfileHandler{})

	executorName := hubCmd.TaskExecutor
	if executorName == "" {
		executorName = "agent"
	}
	if executorName == "mock" && len(hubCmd.MockTaskSources) == 0 {
		return fmt.Errorf("mock Task executor requires at least one --mock-task-source")
	}
	if executorName != "mock" && len(hubCmd.MockTaskSources) > 0 {
		return fmt.Errorf("--mock-task-source requires --task-executor=mock")
	}

	mongoCtx, cancelMongo := context.WithTimeout(context.Background(), 20*time.Second)
	store, err := taskmongo.Open(mongoCtx, mongoURI, hubCmd.MongoDBDatabase)
	if err != nil {
		cancelMongo()
		return fmt.Errorf("initialize persistent Task MongoDB store: %w", err)
	}
	if err := store.EnsureIndexes(mongoCtx); err != nil {
		cancelMongo()
		_ = store.Close(context.Background())
		return fmt.Errorf("ensure persistent Task indexes: %w", err)
	}
	cancelMongo()
	var sourceProvider source.Provider = &source.RegistryProvider{Registry: cr, RequireLivenessCheck: hubCmd.RequireLivenessCheck}
	var executor task.Executor
	switch executorName {
	case "agent":
		executor = &agentexec.Executor{
			Store: store, ConnRegistry: cr, Resolver: resolver, AgentResolver: &hubCmd.ResolverAddress,
			OutOfRespondRangePolicy: pkghandler.OutOfRespondRangePolicy(hubCmd.OutOfRespondRangePolicy),
			MinPktInterval:          minPktInterval, MaxPktTimeout: maxPktTimeout, PktCountClamp: hubCmd.PktCountClamp,
		}
	case "mock":
		mockSources, err := newMockTaskSources(hubCmd.MockTaskSources)
		if err != nil {
			_ = store.Close(context.Background())
			return err
		}
		sourceProvider = mockSources
		executor = &taskmock.Executor{Store: store}
		log.Printf("WARNING: running explicit mock Task executor with %d mock sources; results are not real network measurements", len(mockSources))
	}
	taskHub := taskapi.New(store, taskapi.Config{
		Sources: sourceProvider, Executor: executor,
		WebRTCAPI: webrtc.NewAPI(webrtc.WithSettingEngine(hubSettings)),
	})
	taskSignaling := pkgnodereg.TaskSignaling(taskHub)
	muxerPublic.Handle("/v1/", taskHub)
	defer func() {
		_ = taskHub.Close()
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelClose()
		_ = store.Close(closeCtx)
	}()
	mcpVersion := "dev"
	if sharedCtx != nil && sharedCtx.BuildVersion != nil {
		if len(sharedCtx.BuildVersion.Tags) > 0 {
			mcpVersion = sharedCtx.BuildVersion.Tags[0]
		} else if sharedCtx.BuildVersion.HEAD != nil {
			mcpVersion = *sharedCtx.BuildVersion.HEAD
		}
	}
	mcpHandler, err := mcpserver.NewHandler(mcpserver.Config{Tasks: taskHub, IPInfo: ipInfoRegistry, Version: mcpVersion})
	if err != nil {
		return fmt.Errorf("create Hub MCP service: %w", err)
	}
	muxerPublic.Handle("/mcp", mcpHandler)
	log.Printf("Registered Hub MCP service at /api/mcp using protocol %s", mcpserver.ProtocolVersion)
	log.Printf("Registered persistent Task, NDJSON and WebRTC APIs using database %s with %s executor", hubCmd.MongoDBDatabase, executorName)

	ipQueryDirectoryHandler := &pkgproxy.IPQueryDirectoryHandler{
		IPInfoProvidersRegistry: ipInfoRegistry,
	}
	muxerPublic.Handle("/ip-query/", ipQueryDirectoryHandler)

	muxerPublic.Handle("/proxy/ip2location", ip2locProxyHandler)
	muxerPublic.Handle("/proxy/ipregistry/", ipregistryProxyHandler)
	if err := hubCmd.tryRegisterMRTProxyService(muxerPublic); err != nil {
		return err
	}
	if err := hubCmd.tryRegisterMaxMindMMDBProxyService(ctx, muxerPublic); err != nil {
		return err
	}

	var publicHandler http.Handler = muxerPublic

	keyProvider := pkgauth.NewStaticSecretProvider(jwtSec)
	var blProvider pkgauth.BlackListProvider
	if hubCmd.SubjectBlacklistTxtPath != "" {
		txtblProvider, err := pkgauth.NewTextBasedBlackListProvider(hubCmd.SubjectBlacklistTxtPath)
		if err != nil {
			return fmt.Errorf("load blacklist file: %w", err)
		}
		blProvider = txtblProvider
	} else {
		blProvider = pkgauth.NewNullBlackListProvider()
	}
	jwtValidator := pkgauth.NewStaticKeyJWTValidator(keyProvider, blProvider, hubCmd.RejectVisitor)
	controlJWT := &pkgnodereg.ControlServer{
		Registry: cr, Backhaul: backhaulHub, IPInfoRegistry: ipInfoRegistry, IPInfoBackhaul: ipInfoBackhaul,
		ShouldValidateJWT: true, JWTValidator: jwtValidator, TaskSignaling: taskSignaling,
	}
	publicWS := pkghandler.NewWebsocketHandler(&upgrader, controlJWT, wsTimeout)
	muxerPublic.Handle(hubCmd.WebSocketPath, pkghandler.WithJWTAuth(publicWS, jwtValidator, nil))
	publicWTServer := &webtransport.Server{}
	publicWT := &pkghandler.WebTransportHandler{Server: publicWTServer, Control: controlJWT, Timeout: wsTimeout}
	// WebTransport does not automatically carry browser cookies. Authenticate a
	// valid cookie when present; otherwise establish the session and require the
	// short-lived ticket inside task_offer before any Task is answered.
	muxerPublic.Handle("/wt", pkghandler.WithJWTAuth(publicWT, jwtValidator, publicWT))

	publicHandler, err = hubCmd.newHubPublicHandler(ctx, sharedCtx, publicHandler, jwtValidator, keyProvider)
	if err != nil {
		return fmt.Errorf("assemble Hub public Web and API handler: %w", err)
	}

	if listenAddress := hubCmd.WebSocketListenAddress; listenAddress != "" {
		privateListener, err := tls.Listen("tcp", listenAddress, privateServerSideTLSCfg)
		if err != nil {
			return fmt.Errorf("listen on private mTLS WebSocket address %s: %w", listenAddress, err)
		}

		privateServer := &http.Server{Handler: muxerPrivate}
		defer privateServer.Close()
		go func() {
			log.Printf("Listening and serving on %s for private operations from mtls-authenticated websocket", listenAddress)
			if err := privateServer.Serve(privateListener); err != nil && err != http.ErrServerClosed {
				serveErrors <- fmt.Errorf("serve private mTLS WebSocket: %w", err)
			}
		}()
	}

	var publicTLS *tls.Config
	if hubCmd.PublicHTTPSListenAddress != "" || hubCmd.PublicHTTP3ListenAddress != "" {
		publicTLS, err = publicTLSConfig(privateServerSideTLSCfg)
		if err != nil {
			return err
		}
	}
	publicServers, err := startPublicServers(hubCmd.PublicHTTPListenAddress, hubCmd.PublicHTTPSListenAddress, hubCmd.PublicHTTP3ListenAddress, publicHandler, publicTLS, serveErrors, publicWTServer)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelClose()
		if err := publicServers.Close(closeCtx); err != nil {
			log.Printf("Public server shutdown failed: %v", err)
		}
	}()

	if listenAddress := hubCmd.QUICJWTAuthListenAddress; listenAddress != "" {
		tlsConfig := privateServerSideTLSCfg.Clone()
		tlsConfig.ClientAuth = tls.NoClientCert

		quicListener, err := quicGo.ListenAddr(listenAddress, tlsConfig, nil)
		if err != nil {
			return fmt.Errorf("listen on JWT QUIC address %s: %w", listenAddress, err)
		}
		defer quicListener.Close()

		quicHandler := pkghandler.QUICHandler{Control: controlJWT, Timeout: wsTimeout, Listener: quicListener}
		go quicHandler.Serve()
		log.Printf("Listening and serving on UDP address %s for JWT-authenticated handlers", quicListener.Addr())
	}

	select {
	case sig := <-sigs:
		log.Printf("Received %s, shutting down ...", sig.String())
		return nil
	case err := <-serveErrors:
		return err
	}
}

func newMockTaskSources(names []string) (source.StaticProvider, error) {
	mockSources := make(source.StaticProvider, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("mock Task source cannot be empty")
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		mockSources = append(mockSources, source.Info{SourceID: name, NodeName: name, Capabilities: []string{"ping", "udp", "dns"}})
	}
	return mockSources, nil
}
