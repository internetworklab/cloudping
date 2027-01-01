package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
)

func TestKongPingTCPFlagIsPingOnly(t *testing.T) {
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "--tcp", "example.com:443"}); err != nil {
		t.Fatal(err)
	}
	if !root.Ping.TCP || root.Ping.Target != "example.com:443" {
		t.Fatalf("parsed TCP Ping = %+v", root.Ping)
	}

	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"traceroute", "--tcp", "example.com:443"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("traceroute --tcp error = %v", err)
	}
}

func TestPingRendererTCPOutputAndTimeout(t *testing.T) {
	created := task.Task{
		TaskID: "tcp-render-task", Kind: task.KindPing,
		Plan: task.Plan{
			Sources:   []task.Source{{SourceID: "S1", NodeName: "S1"}},
			Targets:   []task.Target{{TargetID: "T000001", Kind: "host", Input: "example.com:443"}},
			Cells:     []task.Cell{{CellKey: task.MakeCellKey("S1", "T000001"), SourceID: "S1", TargetID: "T000001"}},
			Effective: task.Effective{L4PacketType: "tcp"},
		},
	}
	var output bytes.Buffer
	renderer := newPingRenderer(&output, created)
	reply := rendererProbe(t, created, "probe.tcp.result.v1", 1, 1, 0, "ok", 1250000)
	var payload task.ProbePayload
	if err := json.Unmarshal(reply.Event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	mss, headerLen := 1460, 32
	payload.Replies[0].PeerPort = 443
	payload.Replies[0].MSS = &mss
	payload.Replies[0].TCPHeaderLen = &headerLen
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	reply.Event.Payload = encoded
	if err := renderer.Handle(reply); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Handle(rendererProbe(t, created, "probe.tcp.result.v1", 2, 2, 0, "timeout", 0)); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		"TCP PING example.com:443 from S1",
		"tcp_seq=1 port=443 ttl=54 mss=1460 tcp_header_len=32 time=1.250 ms",
		"Request timeout for tcp_seq=2",
		"2 packets transmitted, 1 received, 50.0% packet loss",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("TCP Ping output missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "icmp_seq") {
		t.Fatalf("TCP Ping output used ICMP sequence label:\n%s", text)
	}
}

func TestPingTCPCreatesUnifiedPingTask(t *testing.T) {
	client := &fakeTaskAPIClient{sources: []source.Info{{NodeName: "S1", Capabilities: []string{"ping", "tcp"}}}}
	cmd := continuousPingCommand()
	cmd.TCP = true
	cmd.Count = 1
	cmd.Target = "example.com:443"
	cmd.Probe.Source = []string{"S1"}
	if err := cmd.RunWithClient(context.Background(), client, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if client.kind != task.KindPing || client.spec.L4PacketType != "tcp" {
		t.Fatalf("created kind/protocol = %q/%q", client.kind, client.spec.L4PacketType)
	}
	if len(client.spec.Targets) != 1 || client.spec.Targets[0].Kind != "host" || client.spec.Targets[0].Input != "example.com:443" {
		t.Fatalf("TCP targets = %+v", client.spec.Targets)
	}
}

func TestPingTCPRejectsProtocolCombinationsAndInvalidTargets(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		icmp   bool
		udp    bool
		want   string
	}{
		{name: "ICMP", target: "example.com:443", icmp: true, want: "mutually exclusive"},
		{name: "UDP", target: "example.com:443", udp: true, want: "mutually exclusive"},
		{name: "missing port", target: "example.com", want: "host:port"},
		{name: "unbracketed IPv6", target: "2001:db8::1:443", want: "host:port"},
		{name: "zero port", target: "example.com:0", want: "between 1 and 65535"},
		{name: "large port", target: "example.com:65536", want: "between 1 and 65535"},
		{name: "service name", target: "example.com:https", want: "between 1 and 65535"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeTaskAPIClient{}
			cmd := continuousPingCommand()
			cmd.TCP = true
			cmd.Target = test.target
			cmd.Probe.ICMP = test.icmp
			cmd.Probe.UDP = test.udp
			err := cmd.RunWithClient(context.Background(), client, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if client.spec.Targets != nil {
				t.Fatal("invalid TCP command reached CreateTask")
			}
		})
	}
}

func TestPingTCPSourceSelectionRequiresPingAndTCPCapabilities(t *testing.T) {
	items := []source.Info{
		{NodeName: "icmp-only", Capabilities: []string{"ping"}},
		{NodeName: "tcp-only", Capabilities: []string{"tcp"}},
		{NodeName: "capable", Capabilities: []string{"ping", "tcp"}},
	}
	client := &fakeTaskAPIClient{sources: items}
	sources, err := selectSources(context.Background(), client, nil, "tcp")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].NodeName != "capable" {
		t.Fatalf("automatic TCP sources = %+v", sources)
	}
	sources, err = selectSources(context.Background(), client, []string{"capable", "capable"}, "tcp")
	if err != nil || len(sources) != 1 || sources[0].NodeName != "capable" {
		t.Fatalf("explicit TCP sources = %+v, error = %v", sources, err)
	}
	if _, err := selectSources(context.Background(), client, []string{"icmp-only"}, "tcp"); err == nil || !strings.Contains(err.Error(), "lacks ping and tcp") {
		t.Fatalf("incapable explicit source error = %v", err)
	}
	client.sources = items[:2]
	if _, err := selectSources(context.Background(), client, nil, "tcp"); err == nil || !strings.Contains(err.Error(), "no sources with ping and tcp") {
		t.Fatalf("incapable automatic source error = %v", err)
	}
}

func TestTaskBatchRunnerTCPRemainsBounded(t *testing.T) {
	client := &fakeTaskAPIClient{sources: []source.Info{{NodeName: "S1", Capabilities: []string{"ping", "tcp"}}}}
	runner := &TaskBatchRunner{Client: client}
	args := []string{"--tcp", "--count=99", "--interval=5s", "--timeout=5s", "--source=S1", "[2001:db8::1]:443"}
	if err := runner.Run(context.Background(), BatchCommandPing, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if client.kind != task.KindPing || client.spec.L4PacketType != "tcp" || client.spec.Count != 5 {
		t.Fatalf("bounded TCP spec = %+v, kind = %q", client.spec, client.kind)
	}
	if client.spec.IntervalMS != 1000 || client.spec.PacketTimeoutMS != 1000 {
		t.Fatalf("bounded TCP durations = %+v", client.spec)
	}
}
