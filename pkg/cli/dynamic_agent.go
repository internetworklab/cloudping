package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	agentpkg "github.com/internetworklab/cloudping/pkg/agent"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

type dynamicAgentHandle interface {
	SourceName() string
	Close() error
}

type dynamicAgentFactoryFunc func(ctx context.Context, root *TaskCLICmd) (dynamicAgentHandle, error)

type runningDynamicAgent struct {
	name   string
	cancel context.CancelFunc
	done   chan error
}

func (agent *runningDynamicAgent) SourceName() string { return agent.name }

func (agent *runningDynamicAgent) Close() error {
	agent.cancel()
	select {
	case err := <-agent.done:
		return err
	case <-time.After(5 * time.Second):
		return fmt.Errorf("timed out while closing dynamic agent")
	}
}

func deriveControlWebSocketURL(hubURL, override string) (string, error) {
	if override != "" {
		parsed, err := url.Parse(override)
		if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" {
			return "", fmt.Errorf("control URL must be an absolute ws:// or wss:// URL")
		}
		return parsed.String(), nil
	}
	parsed, err := url.Parse(hubURL)
	if err != nil {
		return "", fmt.Errorf("derive control URL from hub URL: %w", err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("hub URL must be absolute to derive control")
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", fmt.Errorf("hub URL must use http or https to derive a WebSocket control URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("hub URL cannot contain query or fragment for control")
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + "/ws"
	return parsed.String(), nil
}

func (root *TaskCLICmd) controlWebSocketURL() (string, error) {
	return deriveControlWebSocketURL(root.resolvedHubURL(), root.BackhaulURL)
}

func deriveControlQUICAddress(hubURL, override string) (string, error) {
	if override != "" {
		return override, nil
	}
	parsed, err := url.Parse(hubURL)
	if err != nil || parsed.Hostname() == "" {
		return "", fmt.Errorf("hub URL must be absolute to derive QUIC control")
	}
	return net.JoinHostPort(parsed.Hostname(), "18448"), nil
}

func (root *TaskCLICmd) signalingTransport() taskclient.SignalingTransport {
	if root.SignalingTransport == "" {
		return taskclient.SignalingTransportQUIC
	}
	return root.SignalingTransport
}

func (root *TaskCLICmd) token() string {
	name := root.TokenFromEnv
	if name == "" {
		name = "CLOUDPING_JWT_TOKEN"
	}
	return os.Getenv(name)
}

func (root *TaskCLICmd) loadBackhaulConfig(context.Context) (backhaul.Config, error) {
	config := root.backhaulConfig
	config.Configuration.ICEServers = nil
	config.SignalingTimeout = root.BackhaulTimeout
	return config, nil
}

func (root *TaskCLICmd) startDynamicAgentWithRunner(ctx context.Context, runner backhaul.ProbeRunner) (dynamicAgentHandle, error) {
	token := root.token()
	if token == "" {
		return nil, fmt.Errorf("dynamic agent requires a JWT in --token-from-env")
	}
	controlURL := ""
	quicAddress := ""
	var err error
	switch root.signalingTransport() {
	case taskclient.SignalingTransportQUIC:
		quicAddress, err = deriveControlQUICAddress(root.resolvedHubURL(), root.BackhaulQUICAddress)
	case taskclient.SignalingTransportWSS:
		controlURL, err = root.controlWebSocketURL()
	default:
		return nil, fmt.Errorf("unsupported signaling transport %q", root.SignalingTransport)
	}
	if err != nil {
		return nil, err
	}
	name := "cli-" + uuid.NewString()
	attributes := agentpkg.DefaultAttributes(name)
	rtcConfig, err := root.loadBackhaulConfig(ctx)
	if err != nil {
		return nil, err
	}
	agent := &pkgnodereg.NodeRegistrationAgent{
		ServerAddress: controlURL, QUICServerAddress: quicAddress, NodeName: name,
		ServerName: root.BackhaulServerName, InsecureSkipVerify: root.Insecure, Token: &token, Ephemeral: true,
		NodeAttributes: attributes, ProbeRunner: runner, TickInterval: 5 * time.Second,
		BackhaulConfig: rtcConfig,
	}
	agent, err = agentpkg.New(agent)
	if err != nil {
		return nil, fmt.Errorf("initialize dynamic agent: %w", err)
	}
	agentCtx, cancel := context.WithCancel(ctx)
	done := agent.Run(agentCtx)
	ready := make(chan error, 1)
	go func() { ready <- agent.WaitReady(agentCtx) }()
	select {
	case err := <-ready:
		if err != nil {
			cancel()
			<-done
			return nil, fmt.Errorf("open dynamic agent backhaul: %w", err)
		}
	case err := <-done:
		cancel()
		if err == nil {
			err = fmt.Errorf("control connection closed")
		}
		return nil, fmt.Errorf("start dynamic agent: %w", err)
	case <-ctx.Done():
		cancel()
		<-done
		return nil, ctx.Err()
	}
	return &runningDynamicAgent{name: name, cancel: cancel, done: done}, nil
}

func (root *TaskCLICmd) startDynamicAgent(ctx context.Context) (dynamicAgentHandle, error) {
	return root.startDynamicAgentWithRunner(ctx, agentpkg.NewLocalProbeRunner(agentpkg.LocalProbeConfig{}))
}

func (root *TaskCLICmd) withDynamicSource(ctx context.Context, probe probeFlags, run func(probeFlags) error) error {
	return root.withDynamicSourceProgress(ctx, probe, run, nil)
}

func (root *TaskCLICmd) withDynamicSourceProgress(ctx context.Context, probe probeFlags, run func(probeFlags) error, ui *cliUI) error {
	if len(probe.Source) > 0 {
		return run(probe)
	}
	factory := root.dynamicAgentFactory
	if factory == nil {
		factory = func(ctx context.Context, root *TaskCLICmd) (dynamicAgentHandle, error) {
			return root.startDynamicAgent(ctx)
		}
	}
	ui.start("Spawning probe agent")
	agent, err := factory(ctx, root)
	if err != nil {
		ui.finish("failed")
		return err
	}
	ui.finish("ok")
	probe.Source = []string{agent.SourceName()}
	runErr := run(probe)
	closeErr := agent.Close()
	if runErr != nil {
		return runErr
	}
	return closeErr
}
