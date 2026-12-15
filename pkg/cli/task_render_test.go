package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
)

func rendererTask(t *testing.T, kind task.Kind, count int) task.Task {
	t.Helper()
	spec := task.Spec{Sources: []task.SourceSpec{{NodeName: "S1"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: count, IntervalMS: 1, PacketTimeoutMS: 100}
	created, err := task.NewTask("render-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func rendererProbe(t *testing.T, created task.Task, eventType string, stream, sample int64, hop int, status string, rttNS int64) task.StreamMessage {
	t.Helper()
	cell := created.Plan.Cells[0]
	source := created.Plan.Sources[0]
	target := created.Plan.Targets[0]
	payload := task.ProbePayload{ProtocolSeq: sample, Hop: hop, RTTNS: []int64{}, Replies: []task.ProbeReply{}}
	outcome := task.Outcome{Status: status}
	if status == "ok" {
		rttMS := float64(rttNS) / 1e6
		outcome.RTTMS = &rttMS
		payload.RTTNS = []int64{rttNS}
		payload.Replies = []task.ProbeReply{{Peer: "192.0.2.1", RDNS: "reply.mock.invalid", ReceivedTTL: 54, Size: 64, LastHop: hop == 0}}
	}
	encoded, _ := json.Marshal(payload)
	now := time.Now().UTC()
	event := task.TaskEvent{
		SchemaVersion: task.SchemaVersion, EventID: task.EventID(created.TaskID, stream), TaskID: created.TaskID, StreamSeq: stream,
		Generation: 1, Category: task.CategoryProbe, Type: eventType, OccurredAt: &now, ReceivedAt: now, PersistedAt: now,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
		Outcome:   &outcome, MatrixEligible: created.Kind == task.KindPing, Payload: encoded, Warnings: []task.Error{},
	}
	return task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "event.v1", TaskID: created.TaskID, SubscriptionID: "sub", Event: &event}
}

func TestPingRendererHumanOutputAndStatistics(t *testing.T) {
	created := rendererTask(t, task.KindPing, 2)
	var output bytes.Buffer
	renderer := newPingRenderer(&output, created)
	if output.String() != "" {
		t.Fatalf("Ping title escaped before the ready phase: %s", output.String())
	}
	if err := renderer.Handle(rendererProbe(t, created, "probe.icmp.result.v1", 1, 1, 0, "ok", 1250000)); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Handle(rendererProbe(t, created, "probe.icmp.result.v1", 2, 2, 0, "timeout", 0)); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{"PING 192.0.2.1 from S1", "64 bytes from reply.mock.invalid (192.0.2.1): icmp_seq=1 ttl=54 time=1.250 ms", "Request timeout for icmp_seq=2", "2 packets transmitted, 1 received, 50.0% packet loss", "round-trip min/avg/max/stddev = 1.250/1.250/1.250/0.000 ms"} {
		if !strings.Contains(text, expected) {
			t.Errorf("Ping output missing %q:\n%s", expected, text)
		}
	}
}

func TestTraceRendererStreamsHopsImmediatelyAndMTRAggregatesWithoutANSI(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 3)
	var traceOutput bytes.Buffer
	trace := newTraceRenderer(&traceOutput, created)
	if traceOutput.String() != "" {
		t.Fatalf("traceroute title escaped before the ready phase: %s", traceOutput.String())
	}
	if err := trace.Handle(rendererProbe(t, created, "probe.traceroute.hop.v1", 2, 1, 2, "timeout", 0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traceOutput.String(), "traceroute to 192.0.2.1 from S1") {
		t.Fatalf("traceroute title missing before first hop: %s", traceOutput.String())
	}
	if !strings.Contains(traceOutput.String(), " 2  *") {
		t.Fatalf("first hop was buffered instead of streamed: %s", traceOutput.String())
	}
	if err := trace.Handle(rendererProbe(t, created, "probe.traceroute.hop.v1", 1, 1, 1, "ok", 1000000)); err != nil {
		t.Fatal(err)
	}
	beforeFinish := traceOutput.String()
	if strings.Index(beforeFinish, " 2  *") > strings.Index(beforeFinish, " 1  reply.mock.invalid") {
		t.Fatalf("traceroute output does not follow arrival order:\n%s", beforeFinish)
	}
	if err := trace.Finish(); err != nil {
		t.Fatal(err)
	}
	if traceOutput.String() != beforeFinish {
		t.Fatalf("traceroute Finish duplicated buffered output:\n%s", traceOutput.String())
	}
	var mtrOutput bytes.Buffer
	mtr := newMTRRenderer(&mtrOutput, created)
	for index, item := range []struct {
		sample int64
		status string
		rtt    int64
	}{{1, "ok", 1000000}, {2, "timeout", 0}, {3, "ok", 3000000}} {
		if err := mtr.Handle(rendererProbe(t, created, "probe.traceroute.hop.v1", int64(index+1), item.sample, 1, item.status, item.rtt)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mtr.Finish(); err != nil {
		t.Fatal(err)
	}
	text := mtrOutput.String()
	for _, expected := range []string{"HOST: S1", "33.3%", "3.000", "2.000", "1.000"} {
		if !strings.Contains(text, expected) {
			t.Errorf("MTR output missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "\x1b[") {
		t.Fatalf("non-TTY MTR output contains ANSI: %q", text)
	}
}

func TestMTRInteractiveRedrawsOnlyPanelAndRestoresCursor(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 2)
	var output bytes.Buffer
	mtr := newMTRRenderer(&output, created)
	mtr.interactive = true
	if err := mtr.Handle(rendererProbe(t, created, "probe.traceroute.hop.v1", 1, 1, 1, "ok", 1000000)); err != nil {
		t.Fatal(err)
	}
	first := output.String()
	if !strings.Contains(first, "\x1b7\x1b[?25l") || !strings.Contains(first, "HOST: S1") {
		t.Fatalf("initial interactive frame = %q", first)
	}
	if err := mtr.Handle(rendererProbe(t, created, "probe.traceroute.hop.v1", 2, 2, 1, "ok", 2000000)); err != nil {
		t.Fatal(err)
	}
	if output.String() != first {
		t.Fatal("interactive redraw was not throttled")
	}
	if err := mtr.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, forbidden := range []string{"\x1b[H", "\x1b[2J"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("interactive MTR still clears the whole screen: %q", text)
		}
	}
	if !strings.Contains(text, "\x1b8\x1b[0J") || !strings.HasSuffix(text, "\x1b[?25h") {
		t.Fatalf("interactive MTR did not restore the panel and cursor: %q", text)
	}
}

func TestSourcesRendererUsesStableColumns(t *testing.T) {
	var output bytes.Buffer
	if err := renderSources(&output, []source.Info{{NodeName: "S1", CountryCode: "US", Capabilities: []string{"ping", "udp"}}}); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if !strings.Contains(text, "SOURCE") || !strings.Contains(text, "S1") || !strings.Contains(text, "ping,udp") || strings.Contains(text, "map[") {
		t.Fatalf("sources output = %s", text)
	}
}

func TestKongTaskCLIHierarchyAndShortFlags(t *testing.T) {
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "-4", "-c", "2", "--transport=ndjson", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if !root.Ping.Probe.IPv4 || root.Ping.Count != 2 || root.Ping.Probe.Transport != "ndjson" || root.Ping.Target != "192.0.2.1" {
		t.Fatalf("parsed Ping = %+v", root.Ping)
	}
	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	context, err := parser.Parse([]string{"traceroute", "--max-hops=5", "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(context.Command(), "traceroute") || root.Trace.MaxHops != 5 {
		t.Fatalf("traceroute parse command=%q value=%+v", context.Command(), root.Trace)
	}
}

func TestTaskCLIHubURLPrecedence(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		args     []string
		expected string
	}{
		{name: "explicit flag beats environment", env: "http://env.example:9000", args: []string{"--hub-url=http://flag.example:9443", "sources", "ls"}, expected: "http://flag.example:9443"},
		{name: "environment beats default", env: "http://env.example:9000", args: []string{"sources", "ls"}, expected: "http://env.example:9000"},
		{name: "built-in default", env: "", args: []string{"sources", "ls"}, expected: "http://127.0.0.1:8082"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CLOUDPING_HUB_URL", test.env)
			var root TaskCLICmd
			parser, err := kong.New(&root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parser.Parse(test.args); err != nil {
				t.Fatal(err)
			}
			if got := root.resolvedHubURL(); got != test.expected {
				t.Fatalf("hub URL = %q, want %q", got, test.expected)
			}
		})
	}
}

func TestTaskCLIHubURLDirectResolutionPrecedence(t *testing.T) {
	t.Setenv("CLOUDPING_HUB_URL", "http://env.example:9000")
	var root TaskCLICmd
	if got := root.resolvedHubURL(); got != "http://env.example:9000" {
		t.Fatalf("direct environment hub URL = %q", got)
	}
	root.HubURL = "http://flag.example:9443"
	if got := root.resolvedHubURL(); got != "http://flag.example:9443" {
		t.Fatalf("direct explicit hub URL = %q", got)
	}
}
