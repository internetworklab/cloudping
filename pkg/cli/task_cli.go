package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type TaskAPIClient interface {
	Sources(ctx context.Context) ([]source.Info, error)
	CreateTask(ctx context.Context, kind task.Kind, spec task.Spec) (task.Task, error)
	CancelTask(ctx context.Context, taskID string) error
	SubscribeWithProgress(ctx context.Context, taskID string, transport taskclient.Transport, handle func(task.StreamMessage) error, progress taskclient.SubscribeProgress) (taskclient.SubscribeReport, error)
}

type TaskCLICmd struct {
	Debug               bool                          `name:"debug" help:"Enable diagnostic logging"`
	HubURL              string                        `name:"hub-url" env:"CLOUDPING_HUB_URL" default:"http://127.0.0.1:8082" help:"Hub root URL or public /api base URL"`
	TokenFromEnv        string                        `name:"token-from-env" default:"CLOUDPING_JWT_TOKEN" help:"Environment variable containing the hub Bearer token"`
	AuthFlow            string                        `name:"auth-flow" env:"CLOUDPING_AUTH_FLOW" default:"pkce" help:"Interactive authorization flow when the token is empty: pkce or device"`
	OriginDomain        string                        `name:"origin-domain" env:"CLOUDPING_ORIGIN_DOMAIN" default:"https://ping2.sh" help:"Hub origin used only for OAuth authorization"`
	AuthTimeout         time.Duration                 `name:"auth-timeout" default:"5m" help:"Maximum time to complete interactive authorization"`
	SignalingTransport  taskclient.SignalingTransport `name:"signaling-transport" env:"CLOUDPING_SIGNALING_TRANSPORT" enum:"quic,wss" default:"quic" help:"Task and dynamic-agent signaling transport"`
	BackhaulURL         string                        `name:"backhaul-url" env:"CLOUDPING_BACKHAUL_URL" help:"Explicit WebSocket control URL used with --signaling-transport=wss; derived from --hub-url when empty"`
	BackhaulQUICAddress string                        `name:"backhaul-quic-address" env:"CLOUDPING_BACKHAUL_QUIC_ADDRESS" help:"Optional hub QUIC control address for Task and dynamic-agent signaling"`
	BackhaulServerName  string                        `name:"backhaul-server-name" help:"TLS server name used by dynamic agent control connections"`
	Insecure            bool                          `name:"insecure" help:"Skip TLS certificate verification for hub API and dynamic agent control (testing only)"`
	BackhaulTimeout     time.Duration                 `name:"backhaul-timeout" default:"15s" help:"Dynamic agent signaling and DataChannel open timeout"`

	dynamicAgentFactory    dynamicAgentFactoryFunc
	backhaulConfig         backhaul.Config
	configureAuthResolver  func(*authFlowResolver)
	disableInteractiveAuth bool

	Sources SourcesCmd   `cmd:"sources" help:"List measurement sources"`
	Ping    TaskPingCmd  `cmd:"ping" help:"Ping a host through CloudPing"`
	Trace   TaskTraceCmd `cmd:"" name:"traceroute" aliases:"trace,mtr" help:"Trace the route to a host through CloudPing"`
	DNS     TaskDNSCmd   `cmd:"dns" help:"Resolve names through CloudPing"`
}

func (c *TaskCLICmd) resolvedHubURL() string {
	if c.HubURL != "" {
		return c.HubURL
	}
	if hubURL := os.Getenv("CLOUDPING_HUB_URL"); hubURL != "" {
		return hubURL
	}
	return "http://127.0.0.1:8082"
}

func (c *TaskCLICmd) resolvedAuthFlow() string {
	if c.AuthFlow != "" {
		return c.AuthFlow
	}
	if flow := os.Getenv("CLOUDPING_AUTH_FLOW"); flow != "" {
		return flow
	}
	return authFlowPKCE
}

func (c *TaskCLICmd) resolvedOriginDomain() string {
	if c.OriginDomain != "" {
		return c.OriginDomain
	}
	if origin := os.Getenv("CLOUDPING_ORIGIN_DOMAIN"); origin != "" {
		return origin
	}
	return defaultAuthOrigin
}

func (c *TaskCLICmd) newClient() (*taskclient.Client, error) {
	return c.newClientWithContext(context.Background(), os.Stdout)
}

func (c *TaskCLICmd) newClientWithContext(ctx context.Context, out io.Writer) (*taskclient.Client, error) {
	hubURL := c.resolvedHubURL()
	envName := c.TokenFromEnv
	if envName == "" {
		envName = "CLOUDPING_JWT_TOKEN"
	}
	var httpClient *http.Client
	if c.Insecure {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		tlsConfig := transport.TLSClientConfig.Clone()
		if tlsConfig == nil {
			tlsConfig = &tls.Config{}
		}
		tlsConfig.InsecureSkipVerify = true
		transport.TLSClientConfig = tlsConfig
		httpClient = &http.Client{Transport: transport}
	}
	token := os.Getenv(envName)
	if token == "" && !c.disableInteractiveAuth {
		resolver := &authFlowResolver{
			originDomain: c.resolvedOriginDomain(), flow: c.resolvedAuthFlow(), timeout: c.AuthTimeout,
			httpClient: httpClient, out: out,
		}
		if c.configureAuthResolver != nil {
			c.configureAuthResolver(resolver)
		}
		var err error
		token, err = resolver.resolve(ctx)
		if err != nil {
			return nil, err
		}
	}
	client, err := taskclient.New(hubURL, token, httpClient)
	if err != nil {
		return nil, err
	}
	transport := c.SignalingTransport
	if transport == "" {
		transport = taskclient.SignalingTransportQUIC
	}
	client.SignalingTransport = transport
	client.QUICServerAddress = c.BackhaulQUICAddress
	client.InsecureSkipVerify = c.Insecure
	if transport == taskclient.SignalingTransportWSS {
		client.WebSocketSignalingURL, err = c.controlWebSocketURL()
		if err != nil {
			return nil, err
		}
	}
	return client, nil
}

func runWithSignals(run func(context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return nil
	}
	return err
}

func commandOutput(kongCtx *kong.Context) io.Writer {
	if kongCtx != nil && kongCtx.Stdout != nil {
		return kongCtx.Stdout
	}
	return os.Stdout
}

type SourcesCmd struct {
	LS SourcesListCmd `cmd:"ls" aliases:"list" help:"List available sources"`
}

type SourcesListCmd struct{}

func (cmd *SourcesListCmd) Run(root *TaskCLICmd, kongCtx *kong.Context) error {
	out := commandOutput(kongCtx)
	return runWithSignals(func(ctx context.Context) error {
		client, err := root.newClientWithContext(ctx, out)
		if err != nil {
			return err
		}
		return cmd.RunWithClient(ctx, client, out)
	})
}

func (cmd *SourcesListCmd) RunWithClient(ctx context.Context, client TaskAPIClient, out io.Writer) error {
	items, err := client.Sources(ctx)
	if err != nil {
		return err
	}
	return renderSources(out, items)
}

type probeFlags struct {
	Source    []string             `name:"source" help:"Source node name; repeat for multiple vantage points"`
	Transport taskclient.Transport `name:"transport" enum:"auto,webrtc,ndjson" default:"auto" help:"Event transport: WebRTC first with NDJSON fallback, or a forced transport"`
	Interval  time.Duration        `name:"interval" short:"i" default:"1s" help:"Interval between measurement rounds"`
	Timeout   time.Duration        `name:"timeout" short:"W" default:"3s" help:"Per-probe reply timeout"`
	IPv4      bool                 `name:"ipv4" short:"4" help:"Prefer IPv4"`
	IPv6      bool                 `name:"ipv6" short:"6" help:"Prefer IPv6"`
	ICMP      bool                 `name:"icmp" help:"Use ICMP probes (default)"`
	UDP       bool                 `name:"udp" help:"Use UDP probes"`
}

type TaskPingCmd struct {
	Probe  probeFlags `embed:""`
	TCP    bool       `name:"tcp" help:"Use TCP SYN probes; TARGET must be host:port or [IPv6]:port"`
	Count  int        `name:"count" short:"c" default:"0" help:"Number of probes per source; 0 means continuous"`
	Target string     `arg:"" name:"target" help:"Hostname/IP to ping, or host:port/[IPv6]:port with --tcp"`
}

type TaskTraceCmd struct {
	Probe    probeFlags `embed:""`
	Count    int        `name:"count" short:"c" default:"1" help:"Number of route measurement rounds; 0 means continuous"`
	FirstTTL int        `name:"first-ttl" default:"1" help:"TTL of the first hop"`
	MaxHops  int        `name:"max-hops" short:"m" default:"30" help:"Maximum TTL/hop"`
	Target   string     `arg:"" name:"target" help:"Hostname or IP address to trace"`
}

func milliseconds(name string, value time.Duration) (int, error) {
	if value < time.Millisecond || value%time.Millisecond != 0 || value > time.Hour {
		return 0, fmt.Errorf("%s must be a whole number of milliseconds between 1ms and 1h", name)
	}
	return int(value.Milliseconds()), nil
}

func hasSourceCapability(item source.Info, capability string) bool {
	for _, candidate := range item.Capabilities {
		if candidate == capability {
			return true
		}
	}
	return false
}

func selectSources(ctx context.Context, client TaskAPIClient, requested []string, protocol string) ([]task.SourceSpec, error) {
	var available map[string]struct{}
	items := []source.Info(nil)
	if len(requested) == 0 || protocol == "tcp" {
		var err error
		items, err = client.Sources(ctx)
		if err != nil {
			return nil, err
		}
		if protocol == "tcp" {
			available = make(map[string]struct{}, len(items))
			capable := make([]source.Info, 0, len(items))
			for _, item := range items {
				if !hasSourceCapability(item, "ping") || !hasSourceCapability(item, "tcp") {
					continue
				}
				available[item.NodeName] = struct{}{}
				capable = append(capable, item)
			}
			items = capable
		}
	}
	if len(requested) == 0 {
		if len(items) == 0 {
			if protocol == "tcp" {
				return nil, fmt.Errorf("no sources with ping and tcp capabilities are available")
			}
			return nil, fmt.Errorf("no sources are available")
		}
		if len(items) > 1 {
			return nil, fmt.Errorf("multiple sources are available; select one or more with --source (see globalping cli sources ls)")
		}
		return []task.SourceSpec{{NodeName: items[0].NodeName}}, nil
	}
	seen := make(map[string]struct{}, len(requested))
	result := make([]task.SourceSpec, 0, len(requested))
	for _, value := range requested {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("source cannot be empty")
		}
		if available != nil {
			if _, ok := available[value]; !ok {
				return nil, fmt.Errorf("source %q is unavailable or lacks ping and tcp capabilities", value)
			}
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, task.SourceSpec{NodeName: value})
	}
	return result, nil
}

func validateTCPTarget(target string) error {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("TCP target must be host:port or [IPv6]:port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("TCP target port must be an integer between 1 and 65535")
	}
	return nil
}

func (cmd *probeFlags) spec(ctx context.Context, client TaskAPIClient, target string, count int, useTCP bool) (task.Spec, error) {
	if cmd.IPv4 && cmd.IPv6 {
		return task.Spec{}, fmt.Errorf("-4 and -6 are mutually exclusive")
	}
	if (cmd.ICMP && cmd.UDP) || (useTCP && (cmd.ICMP || cmd.UDP)) {
		return task.Spec{}, fmt.Errorf("--icmp, --udp and --tcp are mutually exclusive")
	}
	if useTCP {
		if err := validateTCPTarget(target); err != nil {
			return task.Spec{}, err
		}
	}
	interval, err := milliseconds("interval", cmd.Interval)
	if err != nil {
		return task.Spec{}, err
	}
	timeout, err := milliseconds("timeout", cmd.Timeout)
	if err != nil {
		return task.Spec{}, err
	}
	if timeout > int((10*time.Minute)/time.Millisecond) {
		return task.Spec{}, fmt.Errorf("timeout cannot exceed 10m")
	}
	protocol := "icmp"
	if cmd.UDP {
		protocol = "udp"
	}
	if useTCP {
		protocol = "tcp"
	}
	sources, err := selectSources(ctx, client, cmd.Source, protocol)
	if err != nil {
		return task.Spec{}, err
	}
	transport := cmd.Transport
	if transport == "" {
		transport = taskclient.TransportAuto
	}
	return task.Spec{
		Sources: sources, Targets: []task.TargetSpec{{Kind: "host", Input: target}}, L4PacketType: protocol,
		Count: count, IntervalMS: interval, PacketTimeoutMS: timeout, PreferV4: cmd.IPv4, PreferV6: cmd.IPv6,
	}, nil
}

func (cmd *probeFlags) transport() taskclient.Transport {
	if cmd.Transport == "" {
		return taskclient.TransportAuto
	}
	return cmd.Transport
}

func (cmd *TaskPingCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext, kongCtx *kong.Context) error {
	out := commandOutput(kongCtx)
	ui := &cliUI{out: out}
	ui.banner(sharedCtx.BuildVersion)
	return runWithSignals(func(ctx context.Context) error {
		client, err := root.newClientWithContext(ctx, out)
		if err != nil {
			return err
		}
		return root.withDynamicSourceProgress(ctx, cmd.Probe, func(probe probeFlags) error {
			updated := *cmd
			updated.Probe = probe
			return updated.runWithClientUI(ctx, client, out, ui)
		}, ui)
	})
}

func (cmd *TaskPingCmd) RunWithClient(ctx context.Context, client TaskAPIClient, out io.Writer) error {
	return cmd.runWithClientUI(ctx, client, out, nil)
}

func taskCount(count int) (int, error) {
	if count < 0 {
		return 0, fmt.Errorf("count must be non-negative; 0 means continuous")
	}
	if count == 0 {
		return -1, nil
	}
	return count, nil
}

func (cmd *TaskPingCmd) runWithClientUI(ctx context.Context, client TaskAPIClient, out io.Writer, ui *cliUI) error {
	count, err := taskCount(cmd.Count)
	if err != nil {
		return err
	}
	spec, err := cmd.Probe.spec(ctx, client, cmd.Target, count, cmd.TCP)
	if err != nil {
		return err
	}
	return runMeasurementWithUI(ctx, client, task.KindPing, spec, cmd.Probe.transport(), func(created task.Task) measurementRenderer {
		return newPingRenderer(out, created)
	}, ui)
}

func (cmd *TaskTraceCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext, kongCtx *kong.Context) error {
	out := commandOutput(kongCtx)
	ui := &cliUI{out: out}
	ui.banner(sharedCtx.BuildVersion)
	return runWithSignals(func(ctx context.Context) error {
		client, err := root.newClientWithContext(ctx, out)
		if err != nil {
			return err
		}
		return root.withDynamicSourceProgress(ctx, cmd.Probe, func(probe probeFlags) error {
			updated := *cmd
			updated.Probe = probe
			return updated.runWithClientUI(ctx, client, out, ui)
		}, ui)
	})
}

func (cmd *TaskTraceCmd) RunWithClient(ctx context.Context, client TaskAPIClient, out io.Writer) error {
	return cmd.runWithClientUI(ctx, client, out, nil)
}

func (cmd *TaskTraceCmd) runWithClientUI(ctx context.Context, client TaskAPIClient, out io.Writer, ui *cliUI) error {
	count, err := taskCount(cmd.Count)
	if err != nil {
		return err
	}
	spec, err := cmd.Probe.spec(ctx, client, cmd.Target, count, false)
	if err != nil {
		return err
	}
	spec.FirstTTL, spec.MaxHops = cmd.FirstTTL, cmd.MaxHops
	return runMeasurementWithUI(ctx, client, task.KindTraceroute, spec, cmd.Probe.transport(), func(created task.Task) measurementRenderer {
		return newTraceRenderer(out, created)
	}, ui)
}

type measurementRenderer interface {
	Handle(task.StreamMessage) error
	Finish() error
}

func runMeasurement(ctx context.Context, client TaskAPIClient, kind task.Kind, spec task.Spec, transport taskclient.Transport, factory func(task.Task) measurementRenderer) error {
	return runMeasurementWithUI(ctx, client, kind, spec, transport, factory, nil)
}

func runMeasurementWithUI(ctx context.Context, client TaskAPIClient, kind task.Kind, spec task.Spec, transport taskclient.Transport, factory func(task.Task) measurementRenderer, ui *cliUI) error {
	created, err := client.CreateTask(ctx, kind, spec)
	if err != nil {
		return err
	}
	renderer := factory(created)
	defer func() {
		if interactive, ok := renderer.(interface{ restoreCursor() }); ok {
			interactive.restoreCursor()
		}
	}()
	progress := taskclient.SubscribeProgress{}
	if ui != nil {
		progress.OnStart = ui.transportStart
	}
	progress.OnReady = func(transport taskclient.Transport) {
		if ui != nil {
			ui.transportReady(transport)
		}
		if starter, ok := renderer.(interface{ Start() }); ok {
			starter.Start()
		}
	}
	_, subscribeErr := client.SubscribeWithProgress(ctx, created.TaskID, transport, renderer.Handle, progress)
	if ui != nil && ui.active {
		if subscribeErr == nil {
			ui.finish("ok")
		} else if ctx.Err() != nil {
			ui.finish("interrupted")
		} else {
			ui.finish("failed")
		}
	}
	if ctx.Err() != nil {
		if interrupted, ok := renderer.(interface{ ignoreCancellation() }); ok {
			interrupted.ignoreCancellation()
		}
		cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cancelErr := client.CancelTask(cancelCtx, created.TaskID)
		cancel()
		finishErr := renderer.Finish()
		if cancelErr != nil {
			return errors.Join(fmt.Errorf("cancel task after interruption: %w", cancelErr), finishErr)
		}
		return finishErr
	}
	if subscribeErr != nil {
		return errors.Join(subscribeErr, renderer.Finish())
	}
	return renderer.Finish()
}
