package agentexec

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/task"
)

func adapterTask(t *testing.T, kind task.Kind) task.Task {
	t.Helper()
	created, err := task.NewTask("agent-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: 2, IntervalMS: 10, PacketTimeoutMS: 100,
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func intPointer(value int) *int { return &value }

func TestAdaptSnapshotPreservesMeasurementAndMetadata(t *testing.T) {
	created := adapterTask(t, task.KindPing)
	sentAt := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	city, country := "Test City", "US"
	entry := raw.ICMPTrackerEntry{
		Seq: 3, TTL: 64, OriginDstAddr: &net.IPAddr{IP: net.ParseIP("192.0.2.10")}, SentAt: sentAt,
		RTTNanoSecs: []int64{1250000}, ReceivedAt: []time.Time{sentAt.Add(time.Millisecond)},
		Raw: []raw.ICMPReceiveReply{{
			Peer: "192.0.2.10", PeerRDNS: []string{"target.example"}, TTL: 54, Size: 64, LastHop: true,
			ReceivedAt: sentAt.Add(time.Millisecond), INetFamily: 4, ICMPType: intPointer(0), ICMPCode: intPointer(0),
			PeerIPInfo: &pkgipinfo.BasicIPInfo{ASN: "AS64500", ISP: "Example Net", City: &city, ISO3166Alpha2: &country},
		}},
	}
	event, err := adaptSnapshot(created, created.Plan.Cells[0], entry, 1, 0, true, false, 0, sentAt)
	if err != nil {
		t.Fatal(err)
	}
	if event.Outcome.Status != "ok" || event.Outcome.RTTMS == nil || *event.Outcome.RTTMS != 1.25 || event.Type != "probe.icmp.result.v1" {
		t.Fatalf("adapted outcome = %+v", event)
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ProtocolSeq != 3 || payload.SentTTL != 64 || payload.ResolvedIP != "192.0.2.10" || payload.SentAt == nil {
		t.Fatalf("adapted payload = %+v", payload)
	}
	reply := payload.Replies[0]
	if reply.Peer != "192.0.2.10" || reply.RDNS != "target.example" || reply.ASN != "AS64500" || reply.City != city || reply.CountryCode != country || reply.ReceivedAt == nil {
		t.Fatalf("adapted reply = %+v", reply)
	}
}

func TestAdaptSnapshotTimeoutAndICMPAttribution(t *testing.T) {
	created := adapterTask(t, task.KindPing)
	timeout, err := adaptSnapshot(created, created.Plan.Cells[0], raw.ICMPTrackerEntry{Seq: 1, TTL: 64}, 1, 0, true, false, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if timeout.Outcome.Status != "timeout" || timeout.Error == nil || timeout.Error.Attribution != "unknown" || timeout.Error.Confidence != "unattributed" {
		t.Fatalf("timeout event = %+v", timeout)
	}
	entry := raw.ICMPTrackerEntry{Seq: 1, TTL: 64, RTTNanoSecs: []int64{1000}, Raw: []raw.ICMPReceiveReply{{Peer: "192.0.2.1", INetFamily: 4, ICMPType: intPointer(11)}}}
	unreachable, err := adaptSnapshot(created, created.Plan.Cells[0], entry, 1, 0, true, false, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if unreachable.Outcome.Status != "unreachable" || unreachable.Error.Code != "icmp_time_exceeded" || unreachable.Error.Source != "intermediate_response" {
		t.Fatalf("Ping time exceeded = %+v", unreachable)
	}
	traceroute := adapterTask(t, task.KindTraceroute)
	hop, err := adaptSnapshot(traceroute, traceroute.Plan.Cells[0], entry, 1, 0, true, false, 0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if hop.Outcome.Status != "ok" || hop.Error != nil {
		t.Fatalf("valid traceroute time-exceeded hop = %+v", hop)
	}
}

func TestAdaptSnapshotConvertsOnlyIncrementalReplies(t *testing.T) {
	created := adapterTask(t, task.KindPing)
	entry := raw.ICMPTrackerEntry{Seq: 1, TTL: 64, RTTNanoSecs: []int64{1000, 2000}, Raw: []raw.ICMPReceiveReply{{Peer: "192.0.2.1"}, {Peer: "192.0.2.2"}}}
	event, err := adaptSnapshot(created, created.Plan.Cells[0], entry, 1, 1, false, true, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Duplicate || len(payload.Replies) != 1 || payload.Replies[0].Peer != "192.0.2.2" || len(payload.RTTNS) != 1 || payload.RTTNS[0] != 2000 {
		t.Fatalf("incremental payload = %+v", payload)
	}
	if _, err := adaptSnapshot(created, created.Plan.Cells[0], entry, 1, 2, false, true, 3, time.Now()); err == nil {
		t.Fatal("invalid previous reply cursor was accepted")
	}
}
