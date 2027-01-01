package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPPingTCPSchema(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "tcp"}}}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	toolList, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range toolList.Tools {
		if tool.Name == "tcp-ping" {
			t.Fatal("TCP must use the existing ping tool")
		}
		if tool.Name != "ping" {
			continue
		}
		found = true
		if !strings.Contains(tool.Description, "TCP") {
			t.Fatalf("ping description does not advertise TCP: %q", tool.Description)
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"icmp, udp, or tcp", "host:port", "[IPv6]:port", "ping and tcp capabilities"} {
			if !bytes.Contains(schema, []byte(want)) {
				t.Errorf("ping input schema does not contain %q: %s", want, schema)
			}
		}
	}
	if !found {
		t.Fatal("ping tool is missing")
	}
}

func TestMCPPingTCPTask(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{
		{SourceID: "ping-only", NodeName: "ping-only", Capabilities: []string{"ping"}},
		{SourceID: "tcp-capable", NodeName: "tcp-capable", Capabilities: []string{"ping", "tcp"}},
	}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	destinations := []string{"example.com:443", "192.0.2.1:80", "[2001:db8::1]:8443", "localhost:8080"}
	call, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: destinations, Count: maxPingCount, IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "tcp",
	}})
	if err != nil {
		t.Fatal(err)
	}
	measurement := decodeMeasurement(t, call)
	if measurement.Task.Kind != task.KindPing || measurement.Task.Spec.L4PacketType != "tcp" || measurement.Task.Plan.Effective.L4PacketType != "tcp" {
		t.Fatalf("TCP Task kind/protocol = %s/%q/%q", measurement.Task.Kind, measurement.Task.Spec.L4PacketType, measurement.Task.Plan.Effective.L4PacketType)
	}
	if measurement.Task.Spec.Count != maxPingCount || measurement.Task.Status != task.StatusCompleted || !measurement.Terminal {
		t.Fatalf("TCP Task count/status/terminal = %d/%s/%v", measurement.Task.Spec.Count, measurement.Task.Status, measurement.Terminal)
	}
	if len(measurement.Task.Plan.Sources) != 1 || measurement.Task.Plan.Sources[0].NodeName != "tcp-capable" {
		t.Fatalf("TCP Source selection = %+v", measurement.Task.Plan.Sources)
	}
	if len(measurement.Task.Spec.Targets) != len(destinations) || len(measurement.Task.Plan.Cells) != len(destinations) {
		t.Fatalf("TCP targets/cells = %+v/%+v", measurement.Task.Spec.Targets, measurement.Task.Plan.Cells)
	}
	for index, destination := range destinations {
		target := measurement.Task.Spec.Targets[index]
		if target.Kind != "host" || target.Input != destination {
			t.Errorf("TCP target %d = %+v, want host %q", index, target, destination)
		}
	}
	tcpEvents := 0
	for _, event := range measurement.Events {
		if event["type"] == "probe.tcp.result.v1" {
			tcpEvents++
		}
	}
	if tcpEvents == 0 {
		t.Fatalf("TCP Task returned no probe.tcp.result.v1 events: %+v", measurement.Events)
	}
	getCall, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{TaskID: measurement.Task.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	got := decodeMeasurement(t, getCall)
	if got.Task.TaskID != measurement.Task.TaskID || len(got.Events) != len(measurement.Events) {
		t.Fatalf("TCP task-get mismatch: %+v", got)
	}
}

func TestMCPPingTCPRejectsInvalidTargets(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "udp", "tcp"}}}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	tests := []struct {
		name string
		args PingArgs
		want string
	}{
		{name: "missing port", args: PingArgs{Destinations: []string{"example.com"}, L4PacketType: "tcp"}, want: "host:port"},
		{name: "unbracketed IPv6", args: PingArgs{Destinations: []string{"2001:db8::1:443"}, L4PacketType: "tcp"}, want: "[IPv6]:port"},
		{name: "missing host", args: PingArgs{Destinations: []string{":443"}, L4PacketType: "tcp"}, want: "host:port"},
		{name: "bracketed hostname", args: PingArgs{Destinations: []string{"[example.com]:443"}, L4PacketType: "tcp"}, want: "[IPv6]:port"},
		{name: "invalid host", args: PingArgs{Destinations: []string{"bad host:443"}, L4PacketType: "tcp"}, want: "invalid TCP destination"},
		{name: "service port", args: PingArgs{Destinations: []string{"example.com:https"}, L4PacketType: "tcp"}, want: "integer from 1 to 65535"},
		{name: "signed port", args: PingArgs{Destinations: []string{"example.com:+443"}, L4PacketType: "tcp"}, want: "integer from 1 to 65535"},
		{name: "zero port", args: PingArgs{Destinations: []string{"example.com:0"}, L4PacketType: "tcp"}, want: "integer from 1 to 65535"},
		{name: "oversized port", args: PingArgs{Destinations: []string{"example.com:65536"}, L4PacketType: "tcp"}, want: "integer from 1 to 65535"},
		{name: "ICMP port", args: PingArgs{Destinations: []string{"example.com:443"}, L4PacketType: "icmp"}, want: "must not include a port"},
		{name: "UDP port", args: PingArgs{Destinations: []string{"example.com:443"}, L4PacketType: "udp"}, want: "must not include a port"},
		{name: "too many destinations", args: PingArgs{Destinations: []string{"a.example:1", "b.example:2", "c.example:3", "d.example:4", "e.example:5"}, L4PacketType: "tcp"}, want: "destinations must contain 1 to 4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			call, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: test.args})
			if err != nil {
				t.Fatal(err)
			}
			if call == nil || !call.IsError {
				t.Fatalf("invalid TCP arguments succeeded: %+v", call)
			}
			content, _ := json.Marshal(call.Content)
			if !bytes.Contains(content, []byte(test.want)) {
				t.Fatalf("validation error does not contain %q: %s", test.want, content)
			}
		})
	}
	trace, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "traceroute", Arguments: TracerouteArgs{
		IP: "example.com:443", From: []string{"mock-source"}, L4PacketType: "tcp",
	}})
	if err != nil {
		t.Fatal(err)
	}
	content, _ := json.Marshal(trace.Content)
	if !trace.IsError || !bytes.Contains(content, []byte("icmp or udp for traceroute")) {
		t.Fatalf("traceroute accepted TCP: %+v", trace)
	}
}

func TestMCPPingTCPRequiresPingAndTCPCapabilities(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{
		{SourceID: "ping-only", NodeName: "ping-only", Capabilities: []string{"ping"}},
		{SourceID: "tcp-only", NodeName: "tcp-only", Capabilities: []string{"tcp"}},
		{SourceID: "udp-capable", NodeName: "udp-capable", Capabilities: []string{"ping", "udp"}},
		{SourceID: "tcp-capable", NodeName: "tcp-capable", Capabilities: []string{"ping", "tcp"}},
	}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	for _, sourceName := range []string{"ping-only", "tcp-only", "udp-capable"} {
		call, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
			Destinations: []string{"example.com:443"}, From: []string{sourceName}, L4PacketType: "tcp",
		}})
		if err != nil {
			t.Fatal(err)
		}
		content, _ := json.Marshal(call.Content)
		if !call.IsError || !bytes.Contains(content, []byte("capabilities required for tcp")) {
			t.Errorf("Source %q without ping+tcp was accepted: %+v", sourceName, call)
		}
	}
	for _, test := range []struct {
		protocol string
		from     string
	}{
		{protocol: "icmp", from: "ping-only"},
		{protocol: "udp", from: "udp-capable"},
	} {
		call, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
			Destinations: []string{"192.0.2.1"}, From: []string{test.from}, L4PacketType: test.protocol, IntervalMS: 1,
		}})
		if err != nil {
			t.Fatal(err)
		}
		measurement := decodeMeasurement(t, call)
		if measurement.Task.Spec.L4PacketType != test.protocol || measurement.Task.Status != task.StatusCompleted {
			t.Errorf("existing %s ping behavior changed: %+v", test.protocol, measurement.Task)
		}
	}
}

func TestMCPTCPTaskCancelStopsRemoteTask(t *testing.T) {
	executor := &blockingExecutor{started: make(chan task.Task, 1), cancelled: make(chan string, 1)}
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "tcp"}}}, executor)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	result := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
			Destinations: []string{"example.com:443"}, From: []string{"mock-source"}, L4PacketType: "tcp", Count: maxPingCount, IntervalMS: 1000, PacketTimeoutMS: 1000,
		}})
		result <- err
	}()
	var created task.Task
	select {
	case created = <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("TCP executor did not start")
	}
	if created.Kind != task.KindPing || created.Spec.L4PacketType != "tcp" {
		t.Fatalf("cancelled TCP Task = kind %s, protocol %q", created.Kind, created.Spec.L4PacketType)
	}
	cancelCall, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-cancel", Arguments: TaskArgs{TaskID: created.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, cancelCall); got.Task.TaskID != created.TaskID {
		t.Fatalf("task-cancel returned Task %q, want %q", got.Task.TaskID, created.TaskID)
	}
	select {
	case taskID := <-executor.cancelled:
		if taskID != created.TaskID {
			t.Fatalf("cancelled Task = %q, want %q", taskID, created.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("remote executor was not cancelled by TCP task-cancel")
	}
	if err := <-result; err != nil {
		t.Fatalf("TCP ping after explicit Task cancellation: %v", err)
	}
	getCall, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{TaskID: created.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, getCall); got.Task.Status != task.StatusCancelled || !got.Terminal {
		t.Fatalf("cancelled TCP Task = status %s, terminal %v", got.Task.Status, got.Terminal)
	}
}

func TestMCPMeasurementTimeoutCancelsTCPTask(t *testing.T) {
	store := task.NewMemoryStore()
	executor := &blockingExecutor{started: make(chan task.Task, 1), cancelled: make(chan string, 1)}
	hub := taskapi.New(store, taskapi.Config{Executor: executor, HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = hub.Close() })
	s := &server{tasks: hub}
	ownerCtx := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "owner")
	ctx, cancel := context.WithTimeout(ownerCtx, 100*time.Millisecond)
	defer cancel()
	measurement, err := s.runMeasurement(ctx, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "mock-source"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}},
		L4PacketType: "tcp", Count: maxPingCount, IntervalMS: 1000, PacketTimeoutMS: 1000,
	})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TCP measurement timeout error = %v", err)
	}
	var measurementErr *MeasurementError
	if !errors.As(err, &measurementErr) || measurementErr.TaskID == "" || measurement.Task.TaskID != measurementErr.TaskID {
		t.Fatalf("timeout did not retain the durable Task handle: result=%+v error=%+v", measurement, measurementErr)
	}
	select {
	case created := <-executor.started:
		if created.TaskID != measurementErr.TaskID || created.Kind != task.KindPing {
			t.Fatalf("timeout Task = %q/%s, want %q/ping", created.TaskID, created.Kind, measurementErr.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TCP executor did not start before timeout")
	}
	select {
	case taskID := <-executor.cancelled:
		if taskID != measurementErr.TaskID {
			t.Fatalf("timeout cancelled Task %q, want %q", taskID, measurementErr.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unfinished TCP Task was not cancelled after timeout")
	}
}
