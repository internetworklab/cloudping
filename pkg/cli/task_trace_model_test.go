package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/internetworklab/cloudping/pkg/task"
)

func traceProbe(t *testing.T, created task.Task, stream, sample int64, hop int, status string, duplicate bool, replies []task.ProbeReply, rtts ...int64) task.StreamMessage {
	t.Helper()
	message := rendererProbe(t, created, "probe.traceroute.hop.v1", stream, sample, hop, status, 0)
	payload := task.ProbePayload{ProtocolSeq: int64(hop), Hop: hop, Duplicate: duplicate, RTTNS: rtts, Replies: replies}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	message.Event.Payload = encoded
	message.Event.Operation.Final = false
	message.Event.Outcome.RTTMS = nil
	if len(rtts) > 0 {
		rttMS := float64(rtts[0]) / 1e6
		message.Event.Outcome.RTTMS = &rttMS
	}
	return message
}

func addTraceProbe(t *testing.T, model *routeModel, message task.StreamMessage) {
	t.Helper()
	record, err := routeRecordFromEvent(*message.Event)
	if err != nil {
		t.Fatal(err)
	}
	if err := model.Add(record); err != nil {
		t.Fatal(err)
	}
}

func TestRouteLatestTimeoutIsSingleAndWashedByLaterReply(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 4)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "1.1.1.1", RDNS: "one.example"}}, 1000000))
	addTraceProbe(t, model, traceProbe(t, created, 2, 2, 1, "timeout", false, nil))
	addTraceProbe(t, model, traceProbe(t, created, 3, 3, 1, "timeout", false, nil))
	source := model.sources["S1"]
	text := routeTable(source).Render(120)
	if strings.Count(text, "[TIMEOUT]") != 1 || strings.Contains(text, "x2") {
		t.Fatalf("latest timeout must have one unnumbered indicator:\n%s", text)
	}
	if strings.Index(text, "[TIMEOUT]") > strings.Index(text, "one.example") {
		t.Fatalf("latest timeout was not above the older peer:\n%s", text)
	}
	addTraceProbe(t, model, traceProbe(t, created, 4, 4, 1, "ok", false, []task.ProbeReply{{Peer: "1.1.1.2", RDNS: "two.example"}}, 3000000))
	text = routeTable(source).Render(120)
	if strings.Contains(text, "TIMEOUT") {
		t.Fatalf("later reply did not wash the timeout:\n%s", text)
	}
	if strings.Index(text, "two.example") > strings.Index(text, "one.example") {
		t.Fatalf("peers are not in reverse recency order:\n%s", text)
	}
}

func TestRouteLateReplyWashesTimeoutWithinSameOperation(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "timeout", false, nil))
	addTraceProbe(t, model, traceProbe(t, created, 2, 1, 1, "ok", true, []task.ProbeReply{{Peer: "192.0.2.1"}}, 1000000))
	hop := model.sources["S1"].hops[1]
	stats := hop.stats()
	if stats.transmitted != 1 || stats.received != 1 {
		t.Fatalf("late reply operation stats = %+v, want 1/1", stats)
	}
	if hop.latestTimeout() {
		t.Fatal("late reply did not wash the same operation timeout")
	}
	text := routeTable(model.sources["S1"]).Render(120)
	if strings.Contains(text, "TIMEOUT") || !strings.Contains(text, "1/1/0%") {
		t.Fatalf("late reply table =\n%s", text)
	}
}

func TestRouteLateObservationDoesNotWashNewerSampleTimeout(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 2)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1"}}, 1000000))
	addTraceProbe(t, model, traceProbe(t, created, 2, 2, 1, "timeout", false, nil))
	addTraceProbe(t, model, traceProbe(t, created, 3, 1, 1, "ok", true, []task.ProbeReply{{Peer: "192.0.2.1"}}, 2000000))
	hop := model.sources["S1"].hops[1]
	if !hop.latestTimeout() {
		t.Fatal("an old operation's late observation washed the newer sample timeout")
	}
	text := routeTable(model.sources["S1"]).Render(120)
	if !strings.Contains(text, "[TIMEOUT]") || strings.Index(text, "[TIMEOUT]") > strings.Index(text, "192.0.2.1") || !strings.Contains(text, "1/2/50%") {
		t.Fatalf("latest sample timeout is not first and correctly aggregated:\n%s", text)
	}
}

func TestRouteECMPRepliesAndDuplicateObservationsKeepMeasurements(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 2)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1"}, {Peer: "192.0.2.2"}}, 1000000, 2000000))
	addTraceProbe(t, model, traceProbe(t, created, 2, 1, 1, "ok", true, []task.ProbeReply{{Peer: "192.0.2.3"}}, 3000000))
	addTraceProbe(t, model, traceProbe(t, created, 3, 2, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.2"}}, 4000000))
	hop := model.sources["S1"].hops[1]
	stats := hop.stats()
	if stats.transmitted != 2 || stats.received != 2 {
		t.Fatalf("operation stats = %+v, want 2/2", stats)
	}
	if len(hop.peers) != 3 {
		t.Fatalf("ECMP peers = %d, want 3", len(hop.peers))
	}
	peer := hop.peers["192.0.2.2"]
	if peer.lastRTT != 4 || peer.minRTT != 2 || peer.maxRTT != 4 || peer.totalRTT != 6 || peer.received != 2 {
		t.Fatalf("peer RTT stats = %+v", peer)
	}
	text := routeTable(model.sources["S1"]).Render(120)
	if strings.Count(text, "2/2/0%") != 1 {
		t.Fatalf("hop stats must appear only on its first row:\n%s", text)
	}
	if strings.Index(text, "(192.0.2.2)") > strings.Index(text, "(192.0.2.3)") {
		t.Fatalf("recent ECMP peer did not move to the top:\n%s", text)
	}
}

func TestRouteErrorsDoNotFabricateNetworkLoss(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	model := newRouteModel(created)
	message := traceProbe(t, created, 1, 1, 1, "error", false, nil)
	message.Event.Error = &task.Error{Message: "agent stream failed", Scope: "cell"}
	addTraceProbe(t, model, message)
	if len(model.sources["S1"].hops) != 0 {
		t.Fatal("cell error created a phantom network operation")
	}
	if len(model.sources["S1"].issues) != 1 || model.sources["S1"].issues[0].text != "agent stream failed" {
		t.Fatalf("cell error issues = %+v", model.sources["S1"].issues)
	}
	addTraceProbe(t, model, traceProbe(t, created, 2, 2, 1, "unreachable", false, []task.ProbeReply{{Peer: "192.0.2.9"}}, 2000000))
	stats := model.sources["S1"].hops[1].stats()
	if stats.transmitted != 1 || stats.received != 1 {
		t.Fatalf("unreachable reply stats = %+v, want a received operation", stats)
	}
	text := routeTable(model.sources["S1"]).Render(120)
	if strings.Contains(text, "TIMEOUT") {
		t.Fatalf("unreachable reply was not preserved correctly:\n%s", text)
	}
	if issues := model.sources["S1"].issues; len(issues) != 2 || issues[1].text != "unreachable" {
		t.Fatalf("observation status was not retained at event scope: %+v", issues)
	}
	noReply := traceProbe(t, created, 3, 3, 2, "unreachable", false, nil)
	noReply.Event.Error = &task.Error{Message: "destination unreachable", Scope: "observation"}
	addTraceProbe(t, model, noReply)
	if _, exists := model.sources["S1"].hops[2]; exists {
		t.Fatal("no-reply unreachable created a network operation")
	}
	issues := model.sources["S1"].issues
	if len(issues) != 3 || issues[2].text != "destination unreachable" {
		t.Fatalf("no-reply unreachable did not remain visible as an issue: %+v", issues)
	}
}

func TestRouteRecordRejectsInconsistentReplies(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	for _, message := range []task.StreamMessage{
		traceProbe(t, created, 1, 1, 1, "ok", false, nil),
		traceProbe(t, created, 2, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1"}, {Peer: "192.0.2.2"}}, 1000000),
		traceProbe(t, created, 3, 1, 1, "ok", false, []task.ProbeReply{{Peer: ""}}, 1000000),
	} {
		if _, err := routeRecordFromEvent(*message.Event); err == nil {
			t.Fatalf("invalid route event was accepted: %+v", message.Event.Payload)
		}
	}
}

func TestRouteMetadataUsesHubEnrichment(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{
		Peer: "2001:db8::1", RDNS: "edge.example", ASN: "AS64500", ISP: "Example Network", City: "Vienna", CountryCode: "AT",
	}}, 1000000))
	text := routeTable(model.sources["S1"]).Render(120)
	for _, expected := range []string{"edge.example", "(2001:db8::1)", "AS64500 Example Network", "Vienna,AT", "1.0ms 1.0/1.0/1.0ms"} {
		if !strings.Contains(text, expected) {
			t.Errorf("route table missing %q:\n%s", expected, text)
		}
	}
}

func TestRouteHopColumnUsesLargestHopNumber(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	model := newRouteModel(created)
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1"}}, 1000000))
	addTraceProbe(t, model, traceProbe(t, created, 2, 1, 100, "ok", false, []task.ProbeReply{{Peer: "192.0.2.100"}}, 1000000))
	text := routeTable(model.sources["S1"]).Render(120)
	if !strings.HasPrefix(text, "Hop   Peer") || !strings.Contains(text, "100.  192.0.2.100") {
		t.Fatalf("Hop column did not fit the largest hop number:\n%s", text)
	}
}

func TestRouteTableDoesNotInventNarrowLimitsOnWideTerminals(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	model := newRouteModel(created)
	longName := "a-very-long-router-name-that-must-remain-visible.example"
	longNetwork := "AS64500 Example Network With A Long But Meaningful Name"
	addTraceProbe(t, model, traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "2001:db8::1", RDNS: longName, ASN: "AS64500", ISP: "Example Network With A Long But Meaningful Name"}}, 1000000))
	text := routeTable(model.sources["S1"]).Render(240)
	if !strings.Contains(text, longName) || !strings.Contains(text, longNetwork) || strings.Contains(text, "...") {
		t.Fatalf("wide terminal received an artificial truncation:\n%s", text)
	}
}
