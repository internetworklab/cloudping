package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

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
	HubURL              string                        `name:"hub-url" env:"CLOUDPING_HUB_URL" default:"http://127.0.0.1:8082" help:"Hub root URL; use the public /api prefix when behind a reverse proxy"`
	TokenFromEnv        string                        `name:"token-from-env" default:"CLOUDPING_JWT_TOKEN" help:"Environment variable containing the hub Bearer token"`
	SignalingTransport  taskclient.SignalingTransport `name:"signaling-transport" env:"CLOUDPING_SIGNALING_TRANSPORT" enum:"quic,wss" default:"quic" help:"Task and dynamic-agent signaling transport"`
	BackhaulURL         string                        `name:"backhaul-url" env:"CLOUDPING_BACKHAUL_URL" help:"Explicit WebSocket control URL used with --signaling-transport=wss; derived from --hub-url when empty"`
	BackhaulQUICAddress string                        `name:"backhaul-quic-address" env:"CLOUDPING_BACKHAUL_QUIC_ADDRESS" help:"Optional hub QUIC control address for Task and dynamic-agent signaling"`
	BackhaulServerName  string                        `name:"backhaul-server-name" help:"TLS server name used by dynamic agent control connections"`
	Insecure            bool                          `name:"insecure" help:"Skip TLS certificate verification for hub API and dynamic agent control (testing only)"`
	BackhaulTimeout     time.Duration                 `name:"backhaul-timeout" default:"15s" help:"Dynamic agent signaling and DataChannel open timeout"`

	dynamicAgentFactory dynamicAgentFactoryFunc
	backhaulConfig      backhaul.Config

	Sources SourcesCmd   `cmd:"sources" help:"List measurement sources"`
	Ping    TaskPingCmd  `cmd:"ping" help:"Ping a host through CloudPing"`
	Trace   TaskTraceCmd `cmd:"" name:"traceroute" aliases:"trace" help:"Trace the route to a host through CloudPing"`
	MTR     TaskMTRCmd   `cmd:"mtr" help:"Show repeated route and latency statistics through CloudPing"`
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

func (c *TaskCLICmd) newClient() (*taskclient.Client, error) {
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
	client, err := taskclient.New(hubURL, os.Getenv(envName), httpClient)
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

type SourcesCmd struct {
	LS SourcesListCmd `cmd:"ls" aliases:"list" help:"List available sources"`
}

type SourcesListCmd struct{}

func (cmd *SourcesListCmd) Run(root *TaskCLICmd) error {
	client, err := root.newClient()
	if err != nil {
		return err
	}
	return runWithSignals(func(ctx context.Context) error { return cmd.RunWithClient(ctx, client, os.Stdout) })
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
	Count  int        `name:"count" short:"c" default:"0" help:"Number of probes per source; 0 means continuous"`
	Target string     `arg:"" name:"target" help:"Hostname or IP address to ping"`
}

type TaskTraceCmd struct {
	Probe    probeFlags `embed:""`
	Count    int        `name:"count" short:"c" default:"1" help:"Number of route measurement rounds; 0 means continuous"`
	FirstTTL int        `name:"first-ttl" default:"1" help:"TTL of the first hop"`
	MaxHops  int        `name:"max-hops" short:"m" default:"30" help:"Maximum TTL/hop"`
	Target   string     `arg:"" name:"target" help:"Hostname or IP address to trace"`
}

type TaskMTRCmd struct {
	Probe    probeFlags `embed:""`
	Count    int        `name:"count" short:"c" default:"0" help:"Number of route measurement rounds; 0 means continuous"`
	FirstTTL int        `name:"first-ttl" default:"1" help:"TTL of the first hop"`
	MaxHops  int        `name:"max-hops" short:"m" default:"30" help:"Maximum TTL/hop"`
	Target   string     `arg:"" name:"target" help:"Hostname or IP address to measure"`
}

func milliseconds(name string, value time.Duration) (int, error) {
	if value < time.Millisecond || value%time.Millisecond != 0 || value > time.Hour {
		return 0, fmt.Errorf("%s must be a whole number of milliseconds between 1ms and 1h", name)
	}
	return int(value.Milliseconds()), nil
}

func selectSources(ctx context.Context, client TaskAPIClient, requested []string) ([]task.SourceSpec, error) {
	if len(requested) == 0 {
		items, err := client.Sources(ctx)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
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
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, task.SourceSpec{NodeName: value})
	}
	return result, nil
}

func (cmd *probeFlags) spec(ctx context.Context, client TaskAPIClient, target string, count int) (task.Spec, error) {
	if cmd.IPv4 && cmd.IPv6 {
		return task.Spec{}, fmt.Errorf("-4 and -6 are mutually exclusive")
	}
	if cmd.ICMP && cmd.UDP {
		return task.Spec{}, fmt.Errorf("--icmp and --udp are mutually exclusive")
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
	sources, err := selectSources(ctx, client, cmd.Source)
	if err != nil {
		return task.Spec{}, err
	}
	protocol := "icmp"
	if cmd.UDP {
		protocol = "udp"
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

func (cmd *TaskPingCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext) error {
	ui := &cliUI{out: os.Stdout}
	ui.banner(sharedCtx.BuildVersion)
	client, err := root.newClient()
	if err != nil {
		return err
	}
	return runWithSignals(func(ctx context.Context) error {
		return root.withDynamicSourceProgress(ctx, cmd.Probe, func(probe probeFlags) error {
			updated := *cmd
			updated.Probe = probe
			return updated.runWithClientUI(ctx, client, os.Stdout, ui)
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
	spec, err := cmd.Probe.spec(ctx, client, cmd.Target, count)
	if err != nil {
		return err
	}
	return runMeasurementWithUI(ctx, client, task.KindPing, spec, cmd.Probe.transport(), func(created task.Task) measurementRenderer {
		return newPingRenderer(out, created)
	}, ui)
}

func (cmd *TaskTraceCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext) error {
	ui := &cliUI{out: os.Stdout}
	ui.banner(sharedCtx.BuildVersion)
	client, err := root.newClient()
	if err != nil {
		return err
	}
	return runWithSignals(func(ctx context.Context) error {
		return root.withDynamicSourceProgress(ctx, cmd.Probe, func(probe probeFlags) error {
			updated := *cmd
			updated.Probe = probe
			return updated.runWithClientUI(ctx, client, os.Stdout, ui)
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
	spec, err := cmd.Probe.spec(ctx, client, cmd.Target, count)
	if err != nil {
		return err
	}
	spec.FirstTTL, spec.MaxHops = cmd.FirstTTL, cmd.MaxHops
	return runMeasurementWithUI(ctx, client, task.KindTraceroute, spec, cmd.Probe.transport(), func(created task.Task) measurementRenderer {
		return newTraceRenderer(out, created)
	}, ui)
}

func (cmd *TaskMTRCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext) error {
	ui := &cliUI{out: os.Stdout}
	ui.banner(sharedCtx.BuildVersion)
	client, err := root.newClient()
	if err != nil {
		return err
	}
	return runWithSignals(func(ctx context.Context) error {
		return root.withDynamicSourceProgress(ctx, cmd.Probe, func(probe probeFlags) error {
			updated := *cmd
			updated.Probe = probe
			return updated.runWithClientUI(ctx, client, os.Stdout, ui)
		}, ui)
	})
}

func (cmd *TaskMTRCmd) RunWithClient(ctx context.Context, client TaskAPIClient, out io.Writer) error {
	return cmd.runWithClientUI(ctx, client, out, nil)
}

func (cmd *TaskMTRCmd) runWithClientUI(ctx context.Context, client TaskAPIClient, out io.Writer, ui *cliUI) error {
	count, err := taskCount(cmd.Count)
	if err != nil {
		return err
	}
	spec, err := cmd.Probe.spec(ctx, client, cmd.Target, count)
	if err != nil {
		return err
	}
	spec.FirstTTL, spec.MaxHops = cmd.FirstTTL, cmd.MaxHops
	return runMeasurementWithUI(ctx, client, task.KindTraceroute, spec, cmd.Probe.transport(), func(created task.Task) measurementRenderer {
		return newMTRRenderer(out, created)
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
	if ctx.Err() != nil && (subscribeErr == nil || errors.Is(subscribeErr, context.Canceled)) {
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
		return subscribeErr
	}
	return renderer.Finish()
}
