package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/agentexec"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/hubconfigmongo"
	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	pkgproxy "github.com/internetworklab/cloudping/pkg/proxy"
	pkgsafemap "github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	"github.com/internetworklab/cloudping/pkg/taskmongo"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	quicGo "github.com/quic-go/quic-go"
)

var upgrader = websocket.Upgrader{}

type HubCmd struct {
	PublicHTTPListenAddress  string `name:"public-http-listen-address" help:"The address to listen on for public operations"`
	WebSocketListenAddress   string `name:"mtls-websocket-listen-address" help:"The address to listen on for private operations"`
	QUICMTLSListenAddress    string `name:"mtls-quic-listen-address" help:"The address to listen on for QUIC"`
	QUICJWTAuthListenAddress string `name:"jwt-quic-listen-address" help:"Address to listen on for JWT authentication"`

	WebSocketPath    string `help:"The path to the WebSocket upgrade handler" default:"/ws"`
	WebSocketTimeout string `help:"The timeout for a WebSocket connection" default:"60s"`

	// When the hub is calling functions exposed by the agent, it have to authenticate itself to the agent.
	ClientCert    string `help:"The path to the client certificate" type:"path"`
	ClientCertKey string `help:"The path to the client certificate key" type:"path"`

	// Certificates to present to the clients when the hub itself is acting as a server.
	PeerCA        []string `name:"peer-ca" help:"A list of path to the CAs use to verify peer certificates, can be specified multiple times"`
	ServerCert    string   `help:"The path to the server certificate" type:"path"`
	ServerCertKey string   `help:"The path to the server certificate key" type:"path"`

	ResolverAddress         string `help:"The address of the resolver to use for DNS resolution" default:"172.20.0.53:53"`
	OutOfRespondRangePolicy string `help:"The policy to apply when a target is out of the respond range of a node" enum:"allow,deny" default:"allow"`
	MinPktInterval          string `help:"The minimum interval between packets"`
	MaxPktTimeout           string `help:"The maximum timeout for a packet"`
	PktCountClamp           *int   `help:"The maximum number of packets to send for a single ping task"`
	HTTPResponseBodyClamp   *int   `name:"http-response-body-clamp" help:"To restrict the maximum http body size to read in unit of bytes when such limit didn't appear in the requesting HTTP probe task"`

	JWTAuthSecretFromEnv  string        `name:"jwt-auth-secret-from-env" help:"Name of the environment variable that contains the JWT secret"`
	JWTAuthSecretFromFile string        `name:"jwt-auth-secret-from-file" help:"Path to the file that contains the JWT secret"`
	JWTIssuerId           string        `name:"jwt-issuer-id" help:"The issuer ID to use when issuing JWT tokens" default:"cloudping-hub"`
	SessionTTL            time.Duration `name:"session-ttl" help:"The time-to-live for issued sessions" default:"1h"`
	AllowAnonymous        bool          `name:"allow-anonymous" help:"Set this to true to allow anonymous visitor (i.e. those who can not present a valid token in their request)" default:"true"`
	RejectVisitor         bool          `name:"reject-visitor" help:"Reject requests from visitors (subjects with the 'visitor:' prefix)" default:"false"`

	UpstreamIP2LocationAPIEndpoint string `name:"upstream-ip2loc-api-endpoint" help:"The upstream IP2Location API endpoint" default:"https://api.ip2location.io/v2/"`
	UpstreamIP2LocationAPIKeyEnv   string `name:"upstream-ip2loc-apikey-env" help:"Name of the environment variable that contains the IP2Location API key" default:"IP2LOCATION_API_KEY"`

	UpstreamIPRegistryAPIEndpoint string `name:"upstream-ipregistry-apiendpoint" help:"The upstream IPRegistry APIEndpoint, it's needed when the hub also act as a IPRegistry proxy" default:"https://api.ipregistry.co"`
	UpstreamIpRegistryAPIKeyEnv   string `name:"upstream-ipregistry-apikey-env" help:"The env that stores the apikey for accessing the upstream IPRegistry API, it's needed when the hub also act as a IPRegistry proxy" default:"IPREGISTRY_API_KEY"`

	DN42IP2LocationAPIEndpoint string `name:"dn42-ip2location-api-endpoint" help:"APIEndpoint of DN42 IP2Location provider, e.g. https://api.example.com/v1/ip2location , note that this has higher priority than DN42IPInfoProvider, so it would be used first once provided." default:"https://regquery.ping2.sh/ip2location/v1/query"`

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

	// General GeoIP/IPInfoLike setting
	GeneralIPInfoCacheValidity time.Duration `name:"ipinfo-cache-validity-secs" help:"The validity of the IPInfo cache in seconds" default:"600s"`

	MongoDBURIFromEnv string   `name:"mongodb-uri-from-env" help:"Name of the environment variable containing the MongoDB URI; enables persistent Task and WebRTC APIs when set" default:"CLOUDPING_MONGODB_URI"`
	MongoDBDatabase   string   `name:"mongodb-database" help:"MongoDB database used by persistent Task APIs" default:"cloudping"`
	TaskExecutor      string   `name:"task-executor" help:"Persistent Task executor: agent, none, or explicit local mock" enum:"none,agent,mock" default:"agent"`
	MockTaskSources   []string `name:"mock-task-source" help:"Source name exposed by the mock executor; repeat for multiple sources"`
}

func (hubCmd *HubCmd) getJWTSecret() ([]byte, error) {
	return getJWTSecFromSomewhere(hubCmd.JWTAuthSecretFromEnv, hubCmd.JWTAuthSecretFromFile)
}

const defaultWebSocketTimeout = 60 * time.Second

func (hubCmd *HubCmd) getIPInfoProvidersRegistry(ctx context.Context) (*pkgipinfo.IPInfoProviderRegistry, error) {
	registry := pkgipinfo.NewIPInfoProviderRegistry()

	if endpoint := hubCmd.UpstreamIP2LocationAPIEndpoint; endpoint != "" {
		apiKey := ""
		if envName := hubCmd.UpstreamIP2LocationAPIKeyEnv; envName != "" {
			apiKey = os.Getenv(envName)
		}
		adapter := pkgipinfo.NewIP2LocationIPInfoAdapter(endpoint, apiKey, "ip2location", nil)
		registry.RegisterAdapter(pkgipinfo.WithCache(ctx, adapter, hubCmd.GeneralIPInfoCacheValidity, nil))
	}

	if endpoint := hubCmd.UpstreamIPRegistryAPIEndpoint; endpoint != "" {
		adapter := &pkgipinfo.IPRegistryAdapter{
			APIEndpoint: endpoint,
			Name:        "ipregistry",
		}
		if envName := hubCmd.UpstreamIpRegistryAPIKeyEnv; envName != "" {
			adapter.APIKey = os.Getenv(envName)
		}
		registry.RegisterAdapter(pkgipinfo.WithCache(ctx, adapter, hubCmd.GeneralIPInfoCacheValidity, nil))
	}

	if hubCmd.MaxMindCityMMDBFile != "" || hubCmd.MaxMindASNMMDBFile != "" {
		adapter, err := pkgipinfo.NewMaxMindMMDBAdapter("maxmind", hubCmd.MaxMindCityMMDBFile, hubCmd.MaxMindASNMMDBFile)
		if err != nil {
			return nil, fmt.Errorf("failed to create MaxMind MMDB adapter: %w", err)
		}
		adapter.Run(ctx)
		registry.RegisterAdapter(pkgipinfo.WithCache(ctx, adapter, hubCmd.GeneralIPInfoCacheValidity, nil))
	}

	if endpoint := hubCmd.DN42IP2LocationAPIEndpoint; endpoint != "" {
		adapter := pkgipinfo.NewIP2LocationIPInfoAdapter(endpoint, "", "dn42", nil)
		registry.RegisterAdapter(pkgipinfo.WithCache(ctx, adapter, hubCmd.GeneralIPInfoCacheValidity, nil))
	}

	return registry, nil
}

func (hubCmd *HubCmd) tryRegisterMRTProxyService(muxerPublic *http.ServeMux) error {
	if mrtURL := hubCmd.MRTQueryServiceBackendURL; mrtURL != "" {
		mrtProxyHandler, err := pkghandler.NewMRTQueryProxyHandler(
			mrtURL,
			"/proxy/mrt",
		)

		if err != nil {
			log.Panicf("failed to create MRT query proxy handler: %v", err)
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
	var minPktInterval *time.Duration
	var maxPktTimeout *time.Duration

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

	customCAs, err := pkgutils.NewCustomCAPool(hubCmd.PeerCA)
	if err != nil {
		log.Fatalf("Failed to create custom CA pool: %v", err)
	} else if len(hubCmd.PeerCA) > 0 {
		log.Printf("Appended custom CAs: %s", strings.Join(hubCmd.PeerCA, ", "))
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	sm := pkgsafemap.NewSafeMap()
	cr := pkgnodereg.NewConnRegistry(sm)

	wsTimeout := defaultWebSocketTimeout
	if timeout, err := time.ParseDuration(hubCmd.WebSocketTimeout); err == nil && int64(timeout) >= 0 {
		wsTimeout = timeout
	}

	certPool, err := x509.SystemCertPool()
	if err != nil {
		log.Fatalf("Failed to get system cert pool: %v", err)
	}
	// TLSConfig when functioning as a server (i.e. we are the server, while the peer is the client)
	privateServerSideTLSCfg := &tls.Config{
		ClientAuth:         tls.RequireAndVerifyClientCert,
		ClientCAs:          certPool,
		InsecureSkipVerify: false,
		NextProtos:         []string{"h3"},
	}
	if hubCmd.ServerCert != "" && hubCmd.ServerCertKey != "" {
		cert, err := tls.LoadX509KeyPair(hubCmd.ServerCert, hubCmd.ServerCertKey)
		if err != nil {
			log.Fatalf("Failed to load server certificate: %v", err)
		}
		if privateServerSideTLSCfg.Certificates == nil {
			privateServerSideTLSCfg.Certificates = make([]tls.Certificate, 0)
		}
		privateServerSideTLSCfg.Certificates = append(privateServerSideTLSCfg.Certificates, cert)
		log.Printf("Loaded server certificate: %s and key: %s", hubCmd.ServerCert, hubCmd.ServerCertKey)
	}
	if customCAs != nil {
		privateServerSideTLSCfg.ClientCAs = customCAs
	}

	if listenAddress := hubCmd.QUICMTLSListenAddress; listenAddress != "" {
		quicListener, err := quicGo.ListenAddr(listenAddress, privateServerSideTLSCfg, nil)
		if err != nil {
			log.Fatalf("Failed to listen on UDP address %s: %v", listenAddress, err)
		}
		quicHandler := pkghandler.QUICHandler{
			Cr:                cr,
			Timeout:           wsTimeout,
			Listener:          quicListener,
			ShouldValidateJWT: false,
		}
		go quicHandler.Serve()
		log.Printf("Listening and serving on %s for mtls-authenticated QUIC operations", listenAddress)
	}

	wsHandler := pkghandler.NewWebsocketHandler(&upgrader, cr, wsTimeout)
	connsHandler := pkghandler.NewConnsHandler(cr, hubCmd.RequireLivenessCheck)
	var clientTLSConfig *tls.Config = &tls.Config{}
	if customCAs != nil {
		clientTLSConfig.RootCAs = customCAs
	}
	if hubCmd.ClientCert != "" && hubCmd.ClientCertKey != "" {
		cert, err := tls.LoadX509KeyPair(hubCmd.ClientCert, hubCmd.ClientCertKey)
		if err != nil {
			log.Fatalf("Failed to load client certificate: %v", err)
		}
		if clientTLSConfig.Certificates == nil {
			clientTLSConfig.Certificates = make([]tls.Certificate, 0)
		}
		clientTLSConfig.Certificates = append(clientTLSConfig.Certificates, cert)
		log.Printf("Loaded client certificate: %s and key: %s", hubCmd.ClientCert, hubCmd.ClientCertKey)
	}
	resolver := pkgutils.NewCustomResolver(&hubCmd.ResolverAddress, 10*time.Second)

	jwtSec, err := hubCmd.getJWTSecret()
	if err != nil {
		return fmt.Errorf("failed to get JWT secret: %v", err)
	}

	var pingHandler http.Handler = &pkghandler.PingTaskHandler{
		ConnRegistry:            cr,
		ClientTLSConfig:         clientTLSConfig,
		Resolver:                resolver,
		OutOfRespondRangePolicy: pkghandler.OutOfRespondRangePolicy(hubCmd.OutOfRespondRangePolicy),
		MinPktInterval:          minPktInterval,
		MaxPktTimeout:           maxPktTimeout,
		PktCountClamp:           hubCmd.PktCountClamp,
		HTTPResponseBodyClamp:   hubCmd.HTTPResponseBodyClamp,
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
	muxerPublic.Handle("/conns", connsHandler)
	muxerPublic.Handle("/ping", pingHandler)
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
	if executorName == "mock" && (hubCmd.MongoDBURIFromEnv == "" || os.Getenv(hubCmd.MongoDBURIFromEnv) == "") {
		return fmt.Errorf("mock Task executor requires MongoDB-backed Task APIs")
	}

	if hubCmd.MongoDBURIFromEnv != "" && os.Getenv(hubCmd.MongoDBURIFromEnv) != "" {
		mongoCtx, cancelMongo := context.WithTimeout(context.Background(), 20*time.Second)
		store, err := taskmongo.Open(mongoCtx, os.Getenv(hubCmd.MongoDBURIFromEnv), hubCmd.MongoDBDatabase)
		if err != nil {
			cancelMongo()
			return fmt.Errorf("initialize persistent Task MongoDB store: %w", err)
		}
		if err := store.EnsureIndexes(mongoCtx); err != nil {
			cancelMongo()
			_ = store.Close(context.Background())
			return fmt.Errorf("ensure persistent Task indexes: %w", err)
		}
		iceDocument, err := hubconfigmongo.NewStore(store.Client(), hubCmd.MongoDBDatabase).Load(mongoCtx)
		if err != nil {
			cancelMongo()
			_ = store.Close(context.Background())
			return fmt.Errorf("load ICE server configuration: %w", err)
		}
		cancelMongo()
		var sourceProvider source.Provider = &source.RegistryProvider{Registry: cr, RequireLivenessCheck: hubCmd.RequireLivenessCheck}
		var executor task.Executor
		switch executorName {
		case "agent":
			executor = &agentexec.Executor{
				Store: store, ConnRegistry: cr, ClientTLSConfig: clientTLSConfig, Resolver: resolver, AgentResolver: &hubCmd.ResolverAddress,
				OutOfRespondRangePolicy: pkghandler.OutOfRespondRangePolicy(hubCmd.OutOfRespondRangePolicy),
				MinPktInterval:          minPktInterval, MaxPktTimeout: maxPktTimeout, PktCountClamp: hubCmd.PktCountClamp,
			}
		case "mock":
			mockSources := make(source.StaticProvider, 0, len(hubCmd.MockTaskSources))
			seen := make(map[string]struct{}, len(hubCmd.MockTaskSources))
			for _, name := range hubCmd.MockTaskSources {
				name = strings.TrimSpace(name)
				if name == "" {
					cancelMongo()
					_ = store.Close(context.Background())
					return fmt.Errorf("mock Task source cannot be empty")
				}
				if _, ok := seen[name]; ok {
					continue
				}
				seen[name] = struct{}{}
				mockSources = append(mockSources, source.Info{SourceID: name, NodeName: name, Capabilities: []string{"ping", "udp"}})
			}
			sourceProvider = mockSources
			executor = &taskmock.Executor{Store: store}
			log.Printf("WARNING: running explicit mock Task executor with %d mock sources; results are not real network measurements", len(mockSources))
		}
		taskHub := taskapi.New(store, taskapi.Config{
			ICEServers: taskapi.ToPionICEServers(iceDocument.Server), ClientICEServers: iceDocument.Client,
			Sources: sourceProvider, Executor: executor,
		})
		muxerPublic.Handle("/v1/", taskHub)
		defer func() {
			_ = taskHub.Close()
			closeCtx, cancelClose := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelClose()
			_ = store.Close(closeCtx)
		}()
		log.Printf("Registered persistent Task, NDJSON and WebRTC APIs using database %s with %s executor", hubCmd.MongoDBDatabase, executorName)
		log.Printf("Loaded ICE server configuration revision %d: server=%d client=%d", iceDocument.Revision, len(iceDocument.Server), len(iceDocument.Client))
	}

	ctx := context.Background()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ipInfoProvidersRegistry, err := hubCmd.getIPInfoProvidersRegistry(ctx)
	if err != nil {
		return err
	}
	ipQueryDirectoryHandler := &pkgproxy.IPQueryDirectoryHandler{
		IPInfoProvidersRegistry: ipInfoProvidersRegistry,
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
			log.Panicf("failed to load blacklist file: %v", err)
			return err
		}
		blProvider = txtblProvider
	} else {
		blProvider = pkgauth.NewNullBlackListProvider()
	}
	jwtValidator := pkgauth.NewStaticKeyJWTValidator(keyProvider, blProvider, hubCmd.RejectVisitor)

	// the middlewares would be triggered in the reverse order of how they were chained,
	publicHandler = pkghandler.WithLog(publicHandler)
	var authRejectHandler http.Handler = nil
	if hubCmd.AllowAnonymous {
		authRejectHandler = publicHandler
	}
	publicHandler = pkghandler.WithJWTAuth(publicHandler, jwtValidator, authRejectHandler)
	publicHandler = pkghandler.WithSlidingWindowRatelimit(publicHandler, hubCmd.PublicSlidingWindowRateLimitWindowLength, hubCmd.PublicSlidingWindowRateLimitNumRequests, pkgutils.GetRemoteAddr)

	if listenAddress := hubCmd.WebSocketListenAddress; listenAddress != "" {
		privateListener, err := tls.Listen("tcp", listenAddress, privateServerSideTLSCfg)
		if err != nil {
			log.Fatalf("Failed to listen on address %s: %v", listenAddress, err)
		}

		go func() {
			log.Printf("Listening and serving on %s for private operations from mtls-authenticated websocket", listenAddress)
			privateServer := http.Server{
				Handler: muxerPrivate,
			}
			err = privateServer.Serve(privateListener)
			if err != nil {
				if err != http.ErrServerClosed {
					log.Fatalf("Failed to serve: %v", err)
				}
			}
		}()

	}

	if listenAddress := hubCmd.PublicHTTPListenAddress; listenAddress != "" {
		publicListener, err := net.Listen("tcp", listenAddress)
		if err != nil {
			log.Fatalf("Failed to listen on address %s: %v", listenAddress, err)
		}
		go func() {
			log.Printf("Listening and serving on %s for public operations", listenAddress)
			publicServer := http.Server{
				Handler: publicHandler,
			}
			err = publicServer.Serve(publicListener)
			if err != nil {
				if err != http.ErrServerClosed {
					log.Fatalf("Failed to serve: %v", err)
				}
			}
		}()

	}

	if listenAddress := hubCmd.QUICJWTAuthListenAddress; listenAddress != "" {
		tlsConfig := privateServerSideTLSCfg.Clone()
		tlsConfig.ClientAuth = tls.NoClientCert

		quicListener, err := quicGo.ListenAddr(listenAddress, tlsConfig, nil)
		if err != nil {
			log.Fatalf("Failed to listen on UDP address %s: %v", listenAddress, err)
		}

		quicHandler := pkghandler.QUICHandler{
			Cr:                cr,
			Timeout:           wsTimeout,
			Listener:          quicListener,
			ShouldValidateJWT: true,
			JWTValidator:      jwtValidator,
		}
		go quicHandler.Serve()
		log.Printf("Listening and serving on UDP address %s for JWT-authenticated handlers", quicListener.Addr())
	}

	sig := <-sigs
	log.Printf("Received %s, shutting down ...", sig.String())
	sm.Close()

	return nil
}
