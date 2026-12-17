package e2e

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func agentTrackerEvent(seq, ttl int, lastHop bool) pinger.PingEvent {
	now := time.Now().UTC()
	entry := raw.ICMPTrackerEntry{
		Seq: seq, TTL: ttl, SentAt: now, RTTNanoSecs: []int64{int64(seq) * 1000000}, ReceivedAt: []time.Time{now},
		Raw: []raw.ICMPReceiveReply{{Peer: "192.0.2.10", PeerRDNS: []string{"agent-e2e.example"}, TTL: 54, Size: 64, LastHop: lastHop, ReceivedAt: now}},
	}
	return pinger.PingEvent{Data: entry}
}

type backhaulRunnerFunc func(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent

func (function backhaulRunnerFunc) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	return function(ctx, request)
}

func TestProductionAgentExecutorWithMongoAndCLI(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	var pingRequests, routeRequests atomic.Int32
	runner := backhaulRunnerFunc(func(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		output := make(chan pinger.PingEvent, 2)
		if request.TTL.String() == "64" {
			pingRequests.Add(1)
			if *request.TotalPkts != 2 || request.From[0] != "agent-e2e" {
				t.Errorf("Ping agent request = %+v", request)
			}
			output <- agentTrackerEvent(1, 64, true)
			output <- agentTrackerEvent(2, 64, true)
		} else {
			routeRequests.Add(1)
			if request.TTL.String() != "auto(1)" || *request.TotalPkts != 3 {
				t.Errorf("route agent request = %+v", request)
			}
			output <- agentTrackerEvent(1, 1, false)
			output <- agentTrackerEvent(2, 2, true)
		}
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
	client := newTaskCLIClient(t, environment, nil)
	var sources bytes.Buffer
	if err := (&pkgcli.SourcesListCmd{}).RunWithClient(ctx, client, &sources); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(sources.Bytes(), []byte("agent-e2e")) {
		t.Fatalf("registry source output = %s", sources.String())
	}
	ping := &pkgcli.TaskPingCmd{}
	configureProbe(ping, taskclient.TransportWebRTC)
	ping.Probe.Source = []string{"agent-e2e"}
	var pingOutput bytes.Buffer
	if err := ping.RunWithClient(ctx, client, &pingOutput); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(pingOutput.Bytes(), []byte("2 packets transmitted, 2 received, 0.0% packet loss")) || !bytes.Contains(pingOutput.Bytes(), []byte("agent-e2e.example")) {
		t.Fatalf("production executor Ping output = %s", pingOutput.String())
	}
	trace := &pkgcli.TaskTraceCmd{Count: 2, FirstTTL: 1, MaxHops: 3, Target: "192.0.2.10"}
	trace.Probe.Source = []string{"agent-e2e"}
	trace.Probe.Transport = taskclient.TransportNDJSON
	trace.Probe.Interval = time.Millisecond
	trace.Probe.Timeout = 100 * time.Millisecond
	var traceOutput bytes.Buffer
	if err := trace.RunWithClient(ctx, client, &traceOutput); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(traceOutput.Bytes(), []byte("traceroute to 192.0.2.10 from agent-e2e")) || !bytes.Contains(traceOutput.Bytes(), []byte("Stats (Rx/Tx/Loss)")) {
		t.Fatalf("production executor traceroute output = %s", traceOutput.String())
	}
	if pingRequests.Load() != 1 || routeRequests.Load() != 2 {
		t.Fatalf("agent requests Ping=%d route=%d", pingRequests.Load(), routeRequests.Load())
	}
	assertPersistedCLIResults(t, environment, 2)
	page, err := environment.store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range page.Items {
		events, err := environment.store.ReadEvents(ctx, task.EventQuery{TaskID: stored.TaskID, Category: task.CategoryProbe})
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events.Items {
			if event.AgentEventID != nil {
				t.Fatalf("adapter fabricated agent_event_id: %+v", event)
			}
		}
		if stored.Kind == task.KindTraceroute {
			for index, event := range events.Items {
				wantSample := int64(index/2 + 1)
				if event.Cell.SampleSeq != wantSample {
					t.Fatalf("production route sample = %d, want %d", event.Cell.SampleSeq, wantSample)
				}
			}
		}
	}
}
