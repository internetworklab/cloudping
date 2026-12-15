package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func writeAgentTrackerEvent(t *testing.T, w http.ResponseWriter, seq, ttl int, lastHop bool) {
	t.Helper()
	now := time.Now().UTC()
	entry := raw.ICMPTrackerEntry{
		Seq: seq, TTL: ttl, SentAt: now, RTTNanoSecs: []int64{int64(seq) * 1000000}, ReceivedAt: []time.Time{now},
		Raw: []raw.ICMPReceiveReply{{Peer: "192.0.2.10", PeerRDNS: []string{"agent-e2e.example"}, TTL: 54, Size: 64, LastHop: lastHop, ReceivedAt: now}},
	}
	if err := json.NewEncoder(w).Encode(pinger.PingEvent{Data: entry}); err != nil {
		t.Errorf("encode mock agent event: %v", err)
	}
}

func TestProductionAgentExecutorWithMongoAndCLI(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	var pingRequests, routeRequests atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		if r.URL.Query().Get("ttl") == "64" {
			pingRequests.Add(1)
			if r.URL.Query().Get("count") != "2" || r.URL.Query().Get("from") != "agent-e2e" {
				t.Errorf("Ping agent query = %s", r.URL.RawQuery)
			}
			writeAgentTrackerEvent(t, w, 1, 64, true)
			writeAgentTrackerEvent(t, w, 2, 64, true)
			return
		}
		routeRequests.Add(1)
		if r.URL.Query().Get("ttl") != "auto(1)" || r.URL.Query().Get("count") != "3" {
			t.Errorf("route agent query = %s", r.URL.RawQuery)
		}
		writeAgentTrackerEvent(t, w, 1, 1, false)
		writeAgentTrackerEvent(t, w, 2, 2, true)
	}))
	defer agent.Close()
	registry.OpenConnection("agent-e2e", nil)
	if err := registry.Register("agent-e2e", nodereg.RegisterPayload{NodeName: "agent-e2e"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes("agent-e2e", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: "agent-e2e", nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyHttpEndpoint: agent.URL, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry})
	client := newTaskCLIClient(t, environment, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
	mtr := &pkgcli.TaskMTRCmd{Count: 2, FirstTTL: 1, MaxHops: 3, Target: "192.0.2.10"}
	mtr.Probe.Source = []string{"agent-e2e"}
	mtr.Probe.Transport = taskclient.TransportNDJSON
	mtr.Probe.Interval = time.Millisecond
	mtr.Probe.Timeout = 100 * time.Millisecond
	var mtrOutput bytes.Buffer
	if err := mtr.RunWithClient(ctx, client, &mtrOutput); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(mtrOutput.Bytes(), []byte("HOST: agent-e2e")) {
		t.Fatalf("production executor MTR output = %s", mtrOutput.String())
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
				t.Fatalf("legacy adapter fabricated agent_event_id: %+v", event)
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
