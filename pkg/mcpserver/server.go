package mcpserver

import (
	"context"
	"fmt"
	"net/http"

	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ProtocolVersion       = "2026-07-28"
	SourcesURI            = "cloudping://sources"
	IPInfoProvidersURI    = "cloudping://ipinfo-providers"
	TaskResourceURIPrefix = "cloudping://tasks/"
	TaskURITemplate       = "cloudping://tasks/{taskID}"
	TaskPageURITemplate   = "cloudping://tasks/{taskID}{?after_stream_seq,limit}"
)

// IPInfoRegistry is implemented by both local and dynamic Hub IPInfo registries.
type IPInfoRegistry interface {
	GetAdapter(name string) (pkgipinfo.GeneralIPInfoAdapter, error)
	GetRegisteredAdapterNames() []string
}

// Config contains only services already owned by the Hub. No listener, upstream
// URL, or secondary credential is needed to serve MCP.
type Config struct {
	Tasks   *taskapi.Hub
	IPInfo  IPInfoRegistry
	Version string
}

type server struct {
	tasks  *taskapi.Hub
	ipinfo IPInfoRegistry
}

// NewHandler creates a stateless MCP 2026-07-28 Streamable HTTP handler.
func NewHandler(config Config) (http.Handler, error) {
	srv, err := newServer(config)
	if err != nil {
		return nil, err
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}), nil
}

func newServer(config Config) (*mcp.Server, error) {
	if config.Tasks == nil {
		return nil, fmt.Errorf("MCP Task service is required")
	}
	if config.IPInfo == nil {
		return nil, fmt.Errorf("MCP IPInfo registry is required")
	}
	if config.Version == "" {
		config.Version = "dev"
	}
	s := &server{tasks: config.Tasks, ipinfo: config.IPInfo}
	srv := mcp.NewServer(&mcp.Implementation{
		Name: "cloudping-hub", Title: "CloudPing Hub", Version: config.Version,
		WebsiteURL: "https://github.com/internetworklab/cloudping",
	}, &mcp.ServerOptions{
		Instructions:              "Run bounded CloudPing measurements and inspect their durable Tasks. Ping, traceroute, and DNS wait for the terminal Task state; unfinished Tasks are cancelled after 45 seconds. Use task-cancel to stop a Task earlier. Read cloudping://sources before selecting from sources explicitly.",
		SupportedProtocolVersions: []string{ProtocolVersion},
		SetCacheable: func(_ context.Context, _ mcp.Request, cacheable *mcp.Cacheable) {
			cacheable.TTLMs = 0
			cacheable.CacheScope = "private"
		},
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "ping", Description: "Run a bounded ICMP, UDP, or TCP ping Task and return its terminal Task and committed v1 events."}, s.ping)
	mcp.AddTool(srv, &mcp.Tool{Name: "traceroute", Description: "Run a bounded traceroute Task and return its terminal Task and committed v1 events."}, s.traceroute)
	mcp.AddTool(srv, &mcp.Tool{Name: "dns", Description: "Run a bounded DNS Task over UDP, TCP, DoT, or explicitly requested DoH and return its terminal Task and committed v1 events. Use DoH (http/2 or http/3) only when the user explicitly asks for secure DNS."}, s.dns)
	mcp.AddTool(srv, &mcp.Tool{Name: "task-get", Description: "Read an owned Task and one bounded page of committed events using after_stream_seq and limit."}, s.taskGet)
	mcp.AddTool(srv, &mcp.Tool{Name: "task-cancel", Description: "Explicitly cancel an owned Task and its real Hub executor."}, s.taskCancel)
	mcp.AddTool(srv, &mcp.Tool{Name: "ip-query", Description: "Query IPInfo through the providers connected to this Hub."}, s.ipQuery)

	srv.AddResource(&mcp.Resource{
		URI: SourcesURI, Name: "sources", Title: "CloudPing Sources", MIMEType: "application/json",
		Description: "The /v1 Source DTOs visible to the authenticated Hub subject.",
	}, s.readSources)
	srv.AddResource(&mcp.Resource{
		URI: IPInfoProvidersURI, Name: "ipinfo-providers", Title: "Hub IPInfo Providers", MIMEType: "application/json",
		Description: "Names of IPInfo providers currently available through the Hub.",
	}, s.readIPInfoProviders)
	srv.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: TaskPageURITemplate, Name: "task", Title: "CloudPing Task", MIMEType: "application/json",
		Description: "An owned Task and a bounded event page. Optional query parameters: after_stream_seq and limit.",
	}, s.readTask)
	return srv, nil
}
