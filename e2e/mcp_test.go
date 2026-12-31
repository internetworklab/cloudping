package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTestSubjectTransport struct{}

func (mcpTestSubjectTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-Test-Subject", "owner")
	return http.DefaultTransport.RoundTrip(request)
}

func TestHubMCPWithProductionAgentExecutor(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	var pingRequests atomic.Int32
	runner := backhaulRunnerFunc(func(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		output := make(chan pinger.PingEvent, 2)
		pingRequests.Add(1)
		if request == nil || request.TotalPkts == nil || *request.TotalPkts != 2 ||
			len(request.From) != 1 || request.From[0] != "agent-e2e" ||
			len(request.Targets) != 1 || request.Targets[0] != "192.0.2.10" ||
			request.IntvMilliseconds != 1 || request.PktTimeoutMilliseconds != 100 ||
			request.TTL == nil || request.TTL.String() != "64" ||
			request.L4PacketType == nil || *request.L4PacketType != pinger.L4ProtoICMP {
			t.Errorf("MCP Ping agent request = %+v", request)
		}
		output <- agentTrackerEvent(1, 64, true)
		output <- agentTrackerEvent(2, 64, true)
		close(output)
		return output
	})
	config := backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	agent, offer, err := backhaul.NewAgent(ctx, config, "agent-e2e", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	peer, answer, err := backhaul.NewHub(config).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, agent, peer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, peer, agent.AddCandidate) }()
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	registry.OpenConnection("agent-e2e")
	if err := registry.Register("agent-e2e", nodereg.RegisterPayload{NodeName: "agent-e2e"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes("agent-e2e", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: "agent-e2e", nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul("agent-e2e", peer); err != nil {
		t.Fatal(err)
	}
	defer registry.CloseConnection("agent-e2e")
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry})

	handler, err := mcpserver.NewHandler(mcpserver.Config{
		Tasks: environment.hub, IPInfo: ipinfobackhaul.NewRegistry(), Version: "e2e",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Subject") == "owner" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "owner"))
		}
		handler.ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "e2e-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/api/mcp", HTTPClient: &http.Client{Transport: mcpTestSubjectTransport{}},
	}, &mcp.ClientSessionOptions{ProtocolVersion: mcpserver.ProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	initialized := session.InitializeResult()
	if initialized == nil || initialized.ProtocolVersion != "2026-07-28" {
		t.Fatalf("MCP initialize/discover protocol version = %+v, want 2026-07-28", initialized)
	}

	response, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: mcpserver.PingArgs{
		Destinations: []string{"192.0.2.10"}, From: []string{"agent-e2e"},
		Count: 2, IntervalMS: 1, PacketTimeoutMS: 100,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if response == nil || response.IsError {
		t.Fatalf("MCP Ping response = %+v", response)
	}
	encoded, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result mcpserver.MeasurementResult
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	if result.Task.Status != task.StatusCompleted || !result.Terminal {
		t.Fatalf("MCP Ping Task = %+v, terminal = %v", result.Task, result.Terminal)
	}
	if result.Task.Client == nil || result.Task.Client.Name != "mcp" {
		t.Fatalf("MCP Ping Client = %+v, want mcp", result.Task.Client)
	}
	if int64(len(result.Events)) != result.Task.LastEventSeq || result.NextStreamSeq != result.Task.LastEventSeq+1 {
		t.Fatalf("MCP Ping events = %d, watermark = %d, next = %d", len(result.Events), result.Task.LastEventSeq, result.NextStreamSeq)
	}
	if got := pingRequests.Load(); got != 1 {
		t.Fatalf("agent Ping requests = %d, want 1", got)
	}

	stored, err := environment.store.GetTask(ctx, result.Task.TaskID, "subject:owner")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != task.StatusCompleted || stored.Client == nil || stored.Client.Name != "mcp" {
		t.Fatalf("persisted MCP Ping Task = %+v", stored)
	}
	persisted, err := environment.store.ReadEvents(ctx, task.EventQuery{TaskID: stored.TaskID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(persisted.Items)) != stored.LastEventSeq || len(persisted.Items) != len(result.Events) {
		t.Fatalf("persisted events = %d, returned = %d, watermark = %d", len(persisted.Items), len(result.Events), stored.LastEventSeq)
	}
	probeEvents := 0
	for index, event := range persisted.Items {
		if event.StreamSeq != int64(index+1) || event.EventID != task.EventID(stored.TaskID, int64(index+1)) || event.EventID != result.Events[index]["event_id"] {
			t.Fatalf("persisted MCP event identity = %+v, returned = %+v", event, result.Events[index])
		}
		if event.Category == task.CategoryProbe {
			probeEvents++
			if event.Cell == nil || event.Cell.SampleSeq != int64(probeEvents) {
				t.Fatalf("persisted MCP probe event = %+v", event)
			}
		}
	}
	if probeEvents != 2 {
		t.Fatalf("persisted MCP probe events = %d, want 2", probeEvents)
	}
}
