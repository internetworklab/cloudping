package taskmock

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

func TestExecutorEmitsUnifiedTCPEvents(t *testing.T) {
	store := task.NewMemoryStore()
	created, err := task.NewTask("mock-tcp", task.Owner{OwnerID: "subject:test", Subject: "test"}, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "[2001:db8::1]:443"}},
		L4PacketType: "tcp", Count: 4, IntervalMS: 1, PacketTimeoutMS: 100,
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.CreateTask(context.Background(), created, "mock-tcp-key", "hash")
	if err != nil {
		t.Fatal(err)
	}
	executor := &Executor{Store: store}
	if err := executor.Execute(context.Background(), result.Task); err != nil {
		t.Fatal(err)
	}
	page, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 6 {
		t.Fatalf("mock TCP events = %d", len(page.Items))
	}
	for index, event := range page.Items[1:5] {
		if event.Type != "probe.tcp.result.v1" || !event.MatrixEligible || !event.Operation.Final || event.Cell.SampleSeq != int64(index+1) {
			t.Fatalf("mock TCP event %d = %+v", index, event)
		}
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(page.Items[1].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Replies) != 1 || payload.Replies[0].Peer != "2001:db8::1" || payload.Replies[0].PeerPort != 443 || payload.Replies[0].MSS == nil || !payload.Replies[0].TCPSYN || !payload.Replies[0].TCPACK {
		t.Fatalf("mock TCP success payload = %+v", payload)
	}
	if page.Items[4].Outcome.Status != "timeout" || page.Items[4].Error.Code != "reply_timeout" {
		t.Fatalf("mock TCP timeout = %+v", page.Items[4])
	}
}

func TestExecutorEmitsDNSResultsForExpandedCells(t *testing.T) {
	store := task.NewMemoryStore()
	created, err := task.NewTask("mock-dns", task.Owner{OwnerID: "subject:test", Subject: "test"}, task.KindDNS, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}},
		Targets: []task.TargetSpec{{Kind: "dns", Input: "example.com"}},
		Count:   2, IntervalMS: 1, PacketTimeoutMS: 100,
		DNS: &task.DNSSpec{Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.1"}, {Address: "192.0.2.2"}}, QueryType: task.DNSQueryTypeTXT},
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(context.Background(), created, "mock-dns-key", "hash"); err != nil {
		t.Fatal(err)
	}
	if err := (&Executor{Store: store}).Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	page, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, Category: task.CategoryProbe})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 4 {
		t.Fatalf("DNS probe events = %d, want 4", len(page.Items))
	}
	seen := make(map[string]bool)
	for _, event := range page.Items {
		if event.Type != "probe.dns.result.v1" || !event.MatrixEligible || event.Operation == nil || !event.Operation.Final {
			t.Fatalf("mock DNS event = %+v", event)
		}
		var payload task.DNSResultPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Rcode != "NOERROR" || payload.QueryType != task.DNSQueryTypeTXT || len(payload.Answers) != 1 || payload.ElapsedNS != int64(time.Millisecond) {
			t.Fatalf("mock DNS payload = %+v", payload)
		}
		seen[event.Operation.OperationID] = true
	}
	if len(seen) != 4 {
		t.Fatalf("unique DNS operations = %d, want 4", len(seen))
	}
}

func TestExecutorDNSPropagatesCancellation(t *testing.T) {
	store := task.NewMemoryStore()
	created, err := task.NewTask("cancelled-dns", task.Owner{OwnerID: "subject:test", Subject: "test"}, task.KindDNS, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "dns", Input: "example.com"}},
		DNS: &task.DNSSpec{Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.1"}}},
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(context.Background(), created, "cancelled-dns-key", "hash"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = (&Executor{Store: store}).Execute(ctx, created)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DNS cancellation error = %v", err)
	}
}
