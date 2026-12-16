package cli

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/ipinfoprovider"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/routing"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type IPInfoRegisterCmd struct {
	NodeName          string        `help:"Unique provider instance name; generated when empty"`
	ProviderName      string        `name:"provider-name" help:"Logical provider group used by Hub query routing" default:"auto"`
	HubURL            string        `name:"hub-url" env:"CLOUDPING_HUB_URL" help:"Hub HTTP(S) root URL used for control derivation"`
	ControlTransport  string        `name:"control-transport" env:"CLOUDPING_CONTROL_TRANSPORT" enum:"quic,wss" default:"quic" help:"Hub control signaling transport"`
	ServerAddress     string        `help:"Explicit WebSocket endpoint of the hub; used with --control-transport=wss"`
	QUICServerAddress string        `help:"Explicit QUIC endpoint of the hub; derived from --hub-url on port 18448 when empty"`
	ServerName        string        `help:"TLS server name used to verify the hub certificate"`
	Insecure          bool          `name:"insecure" help:"Skip TLS certificate verification for control connections (testing only)"`
	TickInterval      time.Duration `name:"tick-interval" default:"5s" help:"Control heartbeat interval"`
	SignalingTimeout  time.Duration `name:"signaling-timeout" default:"15s" help:"WebRTC signaling and DataChannel open timeout"`

	JWTTokenFromEnvVar string `help:"Environment variable containing the registration JWT" default:"JWT_TOKEN"`
	JWTTokenFromFile   string `help:"Path to a file containing the registration JWT" type:"path"`
	ClientCert         string `help:"Path to the mTLS client certificate" type:"path"`
	ClientCertKey      string `help:"Path to the mTLS client certificate key" type:"path"`

	GeneralIPInfoCacheValidity time.Duration `name:"ipinfo-cache-validity-secs" help:"IPInfo cache validity" default:"600s"`
	IPInfoProviderSearchOrder  []string      `name:"ipinfo-provider-search-order" help:"Ordered clearnet adapters used by the auto provider"`

	DN42IPInfoProvider         string `name:"dn42-ipinfo-provider" help:"DN42 IPInfo API endpoint"`
	DN42IP2LocationAPIEndpoint string `name:"dn42-ip2location-api-endpoint" help:"DN42 IP2Location API endpoint" default:"https://regquery.ping2.sh/ip2location/v1/query"`

	IPInfoLiteAPIKeyEnv    string `name:"ipinfo-apikey-env" help:"Environment variable containing the IPInfo Lite token" default:"IPINFO_TOKEN"`
	IPInfoLiteAPIEndpoint  string `name:"ipinfo-lite-api-endpoint" help:"IPInfo Lite API prefix" default:"https://api.ipinfo.io/lite"`
	IPInfoLiteProviderName string `name:"ipinfo-lite-provider-name" help:"IPInfo Lite adapter name" default:"ipinfo"`

	IP2LocationAPIEndpoint     string `name:"ip2location-api-endpoint" help:"IP2Location API endpoint" default:"https://ping2.sh/api/proxy/ip2location"`
	IP2LocationAPIKeyEnv       string `name:"ip2location-apikey-env" help:"Environment variable containing the IP2Location key" default:"IP2LOCATION_API_KEY"`
	IP2LocationAddBearerHeader bool   `name:"append-bearer-header-to-ip2location-requests" help:"Forward the registration JWT as a bearer token to IP2Location" default:"true"`
	IP2LocationProviderName    string `name:"ip2location-provider-name" help:"IP2Location adapter name" default:"ip2location"`

	IPRegistryCOAPIEndpoint     string `name:"ipregistry-api-endpoint" help:"IPRegistry API endpoint" default:"https://ping2.sh/api/proxy/ipregistry"`
	IPRegistryCOAPIKeyEnv       string `name:"ipregistry-apikey-env" help:"Environment variable containing the IPRegistry key" default:"IPREGISTRY_API_KEY"`
	IPRegistryAddBearerHeader   bool   `name:"ipregistry-add-bearer-header" help:"Forward the registration JWT as a bearer token to IPRegistry" default:"true"`
	IPRegistryCOAPIProviderName string `name:"ipregistry-provider-name" help:"IPRegistry adapter name" default:"ipregistry"`

	MaxMindCityMMDBFile string `name:"maxmind-city-mmdb" help:"Path to the MaxMind GeoLite2 City MMDB"`
	MaxMindASNMMDBFile  string `name:"maxmind-asn-mmdb" help:"Path to the MaxMind GeoLite2 ASN MMDB"`
	MaxMindProviderName string `name:"maxmind-provider-name" help:"MaxMind adapter name" default:"maxmind"`

	ResolverAddress string `name:"resolver-address" help:"Optional DNS resolver used for rDNS"`
	rtcConfig       ipinfobackhaul.Config
}

func (cmd *IPInfoRegisterCmd) getJWTToken() string {
	if envName := cmd.JWTTokenFromEnvVar; envName != "" {
		if token := os.Getenv(envName); token != "" {
			return token
		}
	}
	if cmd.JWTTokenFromFile != "" {
		if data, err := os.ReadFile(cmd.JWTTokenFromFile); err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	return ""
}

func (cmd *IPInfoRegisterCmd) registerAllAvailableIPInfoProviders(ctx context.Context, registry *ipinfo.IPInfoProviderRegistry) error {
	if endpoint := cmd.IPRegistryCOAPIEndpoint; endpoint != "" {
		adapter := &ipinfo.IPRegistryAdapter{APIEndpoint: endpoint, Name: cmd.IPRegistryCOAPIProviderName}
		if cmd.IPRegistryAddBearerHeader {
			adapter.AdditionalHeaders = make(http.Header)
			adapter.AdditionalHeaders.Set("Authorization", "Bearer "+cmd.getJWTToken())
		}
		adapter.APIKey = os.Getenv(cmd.IPRegistryCOAPIKeyEnv)
		registry.RegisterAdapter(ipinfo.WithCache(ctx, adapter, cmd.GeneralIPInfoCacheValidity, nil))
	}
	if cmd.MaxMindCityMMDBFile != "" || cmd.MaxMindASNMMDBFile != "" {
		adapter, err := ipinfo.NewMaxMindMMDBAdapter(cmd.MaxMindProviderName, cmd.MaxMindCityMMDBFile, cmd.MaxMindASNMMDBFile)
		if err != nil {
			return fmt.Errorf("create MaxMind adapter: %w", err)
		}
		adapter.Run(ctx)
		registry.RegisterAdapter(ipinfo.WithCache(ctx, adapter, cmd.GeneralIPInfoCacheValidity, nil))
	}
	if endpoint := cmd.IP2LocationAPIEndpoint; endpoint != "" {
		var extraHeaders http.Header
		if cmd.IP2LocationAddBearerHeader {
			extraHeaders = make(http.Header)
			extraHeaders.Set("Authorization", "Bearer "+cmd.getJWTToken())
		}
		adapter := ipinfo.NewIP2LocationIPInfoAdapter(endpoint, os.Getenv(cmd.IP2LocationAPIKeyEnv), cmd.IP2LocationProviderName, extraHeaders)
		registry.RegisterAdapter(ipinfo.WithCache(ctx, adapter, cmd.GeneralIPInfoCacheValidity, nil))
	}
	if endpoint := cmd.IPInfoLiteAPIEndpoint; endpoint != "" {
		var token *string
		if value := os.Getenv(cmd.IPInfoLiteAPIKeyEnv); value != "" {
			token = &value
		}
		adapter, err := ipinfo.NewIPInfoAdapter(token, endpoint, cmd.IPInfoLiteProviderName)
		if err != nil {
			return fmt.Errorf("create IPInfo Lite adapter: %w", err)
		}
		registry.RegisterAdapter(ipinfo.WithCache(ctx, adapter, cmd.GeneralIPInfoCacheValidity, nil))
	}
	var dn42Adapter ipinfo.GeneralIPInfoAdapter
	if endpoint := cmd.DN42IP2LocationAPIEndpoint; endpoint != "" {
		dn42Adapter = ipinfo.NewIP2LocationIPInfoAdapter(endpoint, "", dn42IPInfoProviderName, nil)
	} else {
		dn42Adapter = ipinfo.NewDN42IPInfoAdapter(cmd.DN42IPInfoProvider, dn42IPInfoProviderName)
	}
	registry.RegisterAdapter(ipinfo.WithCache(ctx, dn42Adapter, cmd.GeneralIPInfoCacheValidity, nil))
	return nil
}

func (cmd *IPInfoRegisterCmd) clearnetAdapter(registry *ipinfo.IPInfoProviderRegistry) (ipinfo.GeneralIPInfoAdapter, error) {
	order := cmd.IPInfoProviderSearchOrder
	if len(order) == 0 {
		order = []string{cmd.IPRegistryCOAPIProviderName, cmd.MaxMindProviderName, cmd.IP2LocationProviderName, cmd.IPInfoLiteProviderName}
	}
	for _, name := range order {
		adapter, err := registry.GetAdapter(name)
		if err != nil {
			return nil, err
		}
		if adapter != nil {
			return adapter, nil
		}
	}
	return nil, fmt.Errorf("no clearnet IPInfo adapter is configured")
}

func (cmd *IPInfoRegisterCmd) buildService(ctx context.Context) (*ipinfoprovider.Service, error) {
	if cmd.GeneralIPInfoCacheValidity <= 0 {
		return nil, fmt.Errorf("IPInfo cache validity must be positive")
	}
	registry := ipinfo.NewIPInfoProviderRegistry()
	if err := cmd.registerAllAvailableIPInfoProviders(ctx, registry); err != nil {
		return nil, err
	}
	clearnet, err := cmd.clearnetAdapter(registry)
	if err != nil {
		return nil, err
	}
	dn42Adapter, err := registry.GetAdapter(dn42IPInfoProviderName)
	if err != nil || dn42Adapter == nil {
		return nil, fmt.Errorf("DN42 IPInfo adapter is unavailable")
	}
	auto := &ipinfo.AutoIPInfoDispatcher{Router: routing.NewSimpleRouter(), Name: autoProviderName}
	auto.SetUpDefaultRoutes(dn42Adapter, clearnet)
	registry.RegisterAdapter(ipinfo.WithCache(ctx, auto, cmd.GeneralIPInfoCacheValidity, nil))
	selected, err := registry.GetAdapter(cmd.ProviderName)
	if err != nil {
		return nil, err
	}
	if selected == nil {
		return nil, fmt.Errorf("provider %q has no local adapter", cmd.ProviderName)
	}
	resolver := net.DefaultResolver
	if cmd.ResolverAddress != "" {
		resolver = pkgutils.NewCustomResolver(&cmd.ResolverAddress, 10*time.Second)
	}
	return &ipinfoprovider.Service{Adapter: selected, Resolver: resolver}, nil
}

func (cmd *IPInfoRegisterCmd) rtcConfiguration(context.Context) (ipinfobackhaul.Config, error) {
	config := cmd.rtcConfig
	config.Configuration.ICEServers = nil
	config.SignalingTimeout = cmd.SignalingTimeout
	return config, nil
}

func (cmd *IPInfoRegisterCmd) Run() error {
	return runWithSignals(func(ctx context.Context) error {
		if cmd.ProviderName == "" {
			cmd.ProviderName = autoProviderName
		}
		if cmd.NodeName == "" {
			cmd.NodeName = "ipinfo-" + uuid.NewString()
		}
		if cmd.TickInterval <= 0 {
			return fmt.Errorf("provider tick interval must be positive")
		}
		if cmd.SignalingTimeout <= 0 {
			return fmt.Errorf("provider signaling timeout must be positive")
		}
		service, err := cmd.buildService(ctx)
		if err != nil {
			return err
		}
		controlTransport := cmd.ControlTransport
		if controlTransport == "" {
			controlTransport = "quic"
		}
		controlURL := ""
		quicAddress := ""
		switch controlTransport {
		case "quic":
			derivationURL := cmd.HubURL
			if derivationURL == "" {
				derivationURL = cmd.ServerAddress
			}
			quicAddress, err = deriveControlQUICAddress(derivationURL, cmd.QUICServerAddress)
		case "wss":
			controlURL, err = deriveControlWebSocketURL(cmd.HubURL, cmd.ServerAddress)
		default:
			return fmt.Errorf("unsupported control transport %q", controlTransport)
		}
		if err != nil {
			return err
		}
		rtcConfig, err := cmd.rtcConfiguration(ctx)
		if err != nil {
			return err
		}
		token := cmd.getJWTToken()
		registration := &nodereg.NodeRegistrationAgent{
			ServerAddress: controlURL, QUICServerAddress: quicAddress, NodeName: cmd.NodeName,
			ProviderName: cmd.ProviderName, IPInfoHandler: service, IPInfoConfig: rtcConfig,
			ServerName: cmd.ServerName, InsecureSkipVerify: cmd.Insecure, Token: &token,
			ClientCert: cmd.ClientCert, ClientCertKey: cmd.ClientCertKey, TickInterval: cmd.TickInterval,
		}
		registration, err = ipinfoprovider.New(registration)
		if err != nil {
			return err
		}
		log.Printf("IPInfo provider %q instance %q is starting", cmd.ProviderName, cmd.NodeName)
		for {
			err := <-registration.Run(ctx)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				log.Printf("IPInfo provider connection ended: %v; reconnecting", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(3 * time.Second):
			}
		}
	})
}
