package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/agentexec"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/enrichment"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/ipinfoprovider"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	quicGo "github.com/quic-go/quic-go"
)

type dynamicTestJWTValidator struct{}

func (dynamicTestJWTValidator) ParseToken(ctx context.Context, token string) (*jwt.RegisteredClaims, any, error) {
	switch token {
	case "test-token":
		return &jwt.RegisteredClaims{Subject: "owner"}, nil, nil
	case "other-token":
		return &jwt.RegisteredClaims{Subject: "other"}, nil, nil
	default:
		return nil, nil, fmt.Errorf("invalid test token")
	}
}

func (validator dynamicTestJWTValidator) ValidateToken(ctx context.Context, token string) (bool, string, error) {
	_, _, err := validator.ParseToken(ctx, token)
	return err == nil, "", err
}

func dynamicTestSettingEngine() webrtc.SettingEngine {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return settings
}

func dynamicTestWebRTCAPI() *webrtc.API {
	settings := dynamicTestSettingEngine()
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings))
}

type dynamicTestRunner struct {
	calls atomic.Int32
}

func (runner *dynamicTestRunner) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	runner.calls.Add(1)
	output := make(chan pinger.PingEvent, 2)
	go func() {
		defer close(output)
		if !strings.HasPrefix(request.From[0], "cli-") || *request.TotalPkts != 2 {
			output <- pinger.PingEvent{Error: fmt.Errorf("unexpected dynamic agent request")}
			return
		}
		for sequence := 1; sequence <= 2; sequence++ {
			now := time.Now().UTC()
			entry := raw.ICMPTrackerEntry{
				Seq: sequence, TTL: 64, SentAt: now, RTTNanoSecs: []int64{int64(sequence) * 1000000}, ReceivedAt: []time.Time{now},
				Raw: []raw.ICMPReceiveReply{{Peer: "192.0.2.1", TTL: 54, Size: 64, LastHop: true, ReceivedAt: now}},
			}
			select {
			case output <- pinger.PingEvent{Data: entry}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return output
}

func TestDynamicAgentUsesHubTaskPipelineAndOwnerIsolation(t *testing.T) {
	t.Setenv("CLOUDPING_TEST_DYNAMIC_AGENT_TOKEN", "test-token")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	rtcAPI := dynamicTestWebRTCAPI()
	backhaulHub := backhaul.NewHub(backhaul.Config{SettingEngine: dynamicTestSettingEngine(), SignalingTimeout: 5 * time.Second})
	ipInfoRegistry := ipinfobackhaul.NewRegistry()
	ipInfoBackhaul := ipinfobackhaul.NewHub(ipinfobackhaul.Config{SettingEngine: dynamicTestSettingEngine(), SignalingTimeout: 5 * time.Second})
	providerAdapter, err := ipInfoRegistry.GetAdapter("auto")
	if err != nil {
		t.Fatal(err)
	}
	backhaulHub.SetEventEnricher((&enrichment.Enricher{Provider: providerAdapter, Timeout: time.Second}).Enrich)
	validator := dynamicTestJWTValidator{}
	control := &nodereg.ControlServer{
		Registry: registry, Backhaul: backhaulHub, IPInfoRegistry: ipInfoRegistry, IPInfoBackhaul: ipInfoBackhaul,
		ShouldValidateJWT: true, JWTValidator: validator,
	}
	upgrader := &websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ws := pkghandler.NewWebsocketHandler(upgrader, control, 15*time.Second)
	store := task.NewMemoryStore()
	provider := &source.RegistryProvider{Registry: registry}
	executor := &agentexec.Executor{Store: store, ConnRegistry: registry}
	tasks := taskapi.New(store, taskapi.Config{WebRTCAPI: rtcAPI, Sources: provider, Executor: executor, SignalingTimeout: 5 * time.Second})
	control.TaskSignaling = tasks
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certServer.TLS.Certificates[0]
	certServer.Close()
	quicListener, err := quicGo.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	quicHandler := &pkghandler.QUICHandler{Control: control, Timeout: 15 * time.Second, Listener: quicListener}
	go quicHandler.Serve()
	defer quicListener.Close()
	mux := http.NewServeMux()
	mux.Handle("/api/ws", pkghandler.WithJWTAuth(ws, validator, nil))
	mux.Handle("/api/v1/", pkghandler.WithJWTAuth(http.StripPrefix("/api", tasks), validator, nil))
	server := httptest.NewServer(mux)
	defer server.Close()
	defer tasks.Close()

	controlURL, err := deriveControlWebSocketURL(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	providerToken := "test-token"
	city, country := "Vienna", "Austria"
	providerRegistration := &nodereg.NodeRegistrationAgent{
		ServerAddress: controlURL, NodeName: "ipinfo-test", ProviderName: "auto", Token: &providerToken,
		IPInfoConfig: ipinfobackhaul.Config{SettingEngine: dynamicTestSettingEngine(), SignalingTimeout: 5 * time.Second},
		IPInfoHandler: ipinfobackhaul.LookupHandlerFunc(func(context.Context, string) (*ipinfo.BasicIPInfo, error) {
			return &ipinfo.BasicIPInfo{
				ISP: "Hub Provider", Location: "Vienna, Austria", City: &city, Country: &country,
				Exact: &ipinfo.ExactLocation{Latitude: 48.2082, Longitude: 16.3738}, RDNS: []string{"hub-provider.example"},
			}, nil
		}),
		TickInterval: 5 * time.Second,
	}
	providerRegistration, err = ipinfoprovider.New(providerRegistration)
	if err != nil {
		t.Fatal(err)
	}
	providerDone := providerRegistration.Run(ctx)
	if err := providerRegistration.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		select {
		case <-providerDone:
		case <-time.After(5 * time.Second):
			t.Error("software provider did not stop")
		}
		ipInfoRegistry.Shutdown()
	}()

	root := &TaskCLICmd{HubURL: server.URL, SignalingTransport: taskclient.SignalingTransportWSS, BackhaulURL: controlURL, TokenFromEnv: "CLOUDPING_TEST_DYNAMIC_AGENT_TOKEN", BackhaulTimeout: 5 * time.Second}
	root.backhaulConfig = backhaul.Config{SettingEngine: dynamicTestSettingEngine(), SignalingTimeout: 5 * time.Second}
	runner := &dynamicTestRunner{}
	root.dynamicAgentFactory = func(ctx context.Context, root *TaskCLICmd) (dynamicAgentHandle, error) {
		return root.startDynamicAgentWithRunner(ctx, runner)
	}
	client, err := taskclient.New(server.URL, "test-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.WebRTCAPI = rtcAPI
	client.QUICServerAddress = quicListener.Addr().String()
	client.InsecureSkipVerify = true
	client.SignalingTimeout = 5 * time.Second
	otherClient, err := taskclient.New(server.URL, "other-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	ping := &TaskPingCmd{Count: 2, Target: "192.0.2.1"}
	ping.Probe.Transport = taskclient.TransportWebRTC
	ping.Probe.Interval = time.Millisecond
	ping.Probe.Timeout = 100 * time.Millisecond
	var output bytes.Buffer
	var dynamicSource string
	err = root.withDynamicSource(ctx, ping.Probe, func(probe probeFlags) error {
		if len(probe.Source) != 1 {
			return fmt.Errorf("dynamic source was not injected")
		}
		dynamicSource = probe.Source[0]
		visible, err := client.Sources(ctx)
		if err != nil {
			return err
		}
		if len(visible) != 1 || visible[0].NodeName != dynamicSource {
			return fmt.Errorf("owner cannot see dynamic source: %+v", visible)
		}
		hidden, err := otherClient.Sources(ctx)
		if err != nil {
			return err
		}
		if len(hidden) != 0 {
			return fmt.Errorf("other owner saw dynamic source: %+v", hidden)
		}
		if pkghandler.GetConnWithCapabilityForSubject(registry, dynamicSource, nodereg.AttributeKeyPingCapability, "other") != nil {
			return fmt.Errorf("other owner can schedule dynamic source")
		}
		updated := *ping
		updated.Probe = probe
		return updated.RunWithClient(ctx, client, &output)
	})
	if err != nil {
		t.Fatal(err)
	}
	if runner.calls.Load() != 1 {
		t.Fatalf("dynamic runner calls = %d", runner.calls.Load())
	}
	if !strings.Contains(output.String(), "2 packets transmitted, 2 received, 0.0% packet loss") || !strings.Contains(output.String(), "hub-provider.example") {
		t.Fatalf("dynamic CLI output = %s", output.String())
	}
	page, err := store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Status != task.StatusCompleted || page.Items[0].LastEventSeq != 4 {
		t.Fatalf("dynamic agent did not persist a complete Task: %+v", page.Items)
	}
	events, err := store.ReadEvents(ctx, task.EventQuery{TaskID: page.Items[0].TaskID})
	if err != nil {
		t.Fatal(err)
	}
	probeEvents := 0
	for _, event := range events.Items {
		if event.Category == task.CategoryProbe {
			probeEvents++
			if event.Source == nil || event.Source.NodeName != dynamicSource {
				t.Fatalf("persisted event has wrong source: %+v", event.Source)
			}
			var payload task.ProbePayload
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.Replies) != 1 {
				t.Fatalf("persisted replies = %+v", payload.Replies)
			}
			reply := payload.Replies[0]
			if reply.RDNS != "hub-provider.example" || reply.Location != "Vienna, Austria" || reply.City != "Vienna" || reply.Country != "Austria" {
				t.Fatalf("Hub enrichment missing from TaskEvent: %+v", reply)
			}
			if reply.Latitude == nil || reply.Longitude == nil || *reply.Latitude != 48.2082 || *reply.Longitude != 16.3738 {
				t.Fatalf("TaskEvent coordinates missing: %+v", reply)
			}
		}
	}
	if probeEvents != 2 {
		t.Fatalf("persisted probe events = %d, output = %s", probeEvents, output.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for registry.Count() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if registry.Count() != 0 {
		t.Fatal("dynamic agent remained registered after CLI closed it")
	}
}

func TestDynamicAgentDerivesControlURLWithoutChangingDataPath(t *testing.T) {
	root := &TaskCLICmd{HubURL: "https://hub.example/api"}
	controlURL, err := root.controlWebSocketURL()
	if err != nil {
		t.Fatal(err)
	}
	if controlURL != "wss://hub.example/api/ws" {
		t.Fatalf("derived control URL = %q", controlURL)
	}
	root.BackhaulURL = "https://hub.example/not-websocket"
	if _, err := root.controlWebSocketURL(); err == nil {
		t.Fatal("HTTP backhaul URL was accepted as WebSocket control")
	}
}

func TestDynamicAgentDefaultsToQUICAndKeepsWSSOverride(t *testing.T) {
	root := &TaskCLICmd{HubURL: "https://ping2.sh"}
	if root.signalingTransport() != taskclient.SignalingTransportQUIC {
		t.Fatalf("default dynamic-agent signaling = %q", root.signalingTransport())
	}
	root.SignalingTransport = taskclient.SignalingTransportWSS
	if root.signalingTransport() != taskclient.SignalingTransportWSS {
		t.Fatalf("explicit dynamic-agent signaling = %q", root.signalingTransport())
	}
	address, err := deriveControlQUICAddress("https://ping2.sh", "")
	if err != nil {
		t.Fatal(err)
	}
	if address != "ping2.sh:18448" {
		t.Fatalf("derived QUIC address = %q", address)
	}
	address, err = deriveControlQUICAddress("https://ping2.sh", "quic.example:2048")
	if err != nil {
		t.Fatal(err)
	}
	if address != "quic.example:2048" {
		t.Fatalf("explicit QUIC address = %q", address)
	}
}

func TestDynamicAgentUsesEmptyClientICE(t *testing.T) {
	root := &TaskCLICmd{BackhaulTimeout: 5 * time.Second}
	config, err := root.loadBackhaulConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Configuration.ICEServers) != 0 || config.SignalingTimeout != 5*time.Second {
		t.Fatalf("dynamic agent config = %+v", config)
	}
}
