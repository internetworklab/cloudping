package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dnsResultExecutor emits the production DNS event shape without performing
// network I/O, allowing the MCP tests to verify generic v1 event preservation.
type dnsResultExecutor struct {
	store    task.Store
	failures chan error
}

func newDNSResultExecutor(store task.Store) *dnsResultExecutor {
	return &dnsResultExecutor{store: store, failures: make(chan error, 1)}
}

func (e *dnsResultExecutor) Execute(ctx context.Context, created task.Task) (err error) {
	defer func() {
		if err != nil {
			e.failures <- err
		}
	}()
	if _, err := task.TransitionTask(ctx, e.store, created.TaskID, task.StatusRunning, nil); err != nil {
		return err
	}
	for _, cell := range created.Plan.Cells {
		source, target, err := dnsCellIdentities(created, cell)
		if err != nil {
			return err
		}
		if target.DNS == nil {
			return fmt.Errorf("DNS target %s has no DNS metadata", target.TargetID)
		}
		for round := 0; round < created.Plan.Effective.Count; round++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			sample, err := e.store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			payload, err := json.Marshal(task.DNSResultPayload{
				Resolver: target.DNS.Resolver, Query: target.Input, QueryType: target.DNS.QueryType,
				Transport: target.DNS.Transport, ServerName: target.DNS.ServerName, Rcode: "NOERROR",
				Answers: []string{"192.0.2.1"}, ElapsedNS: 125000, StartedAt: now,
			})
			if err != nil {
				return err
			}
			agentEventID := fmt.Sprintf("dns-test:%s:%d", cell.CellKey, sample)
			_, err = e.store.AppendEvent(ctx, task.TaskEvent{
				SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
				Category: task.CategoryProbe, Type: "probe.dns.result.v1", OccurredAt: &now, ReceivedAt: now,
				AgentEventID: &agentEventID, Source: &source, Target: &target,
				Cell:      &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
				Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
				Outcome:   &task.Outcome{Status: "ok"}, MatrixEligible: true, Payload: payload,
			})
			if err != nil {
				return err
			}
		}
	}
	_, err = task.TransitionTask(ctx, e.store, created.TaskID, task.StatusCompleted, nil)
	return err
}

func requireDNSCompleted(t *testing.T, executor *dnsResultExecutor, measurement MeasurementResult) {
	t.Helper()
	if measurement.Task.Status == task.StatusCompleted {
		return
	}
	select {
	case err := <-executor.failures:
		t.Fatalf("DNS executor failed: %v", err)
	default:
		t.Fatalf("DNS Task status = %s, reason = %+v", measurement.Task.Status, measurement.Task.StatusReason)
	}
}

func dnsCellIdentities(created task.Task, cell task.Cell) (task.Source, task.Target, error) {
	for _, source := range created.Plan.Sources {
		if source.SourceID != cell.SourceID {
			continue
		}
		for _, target := range created.Plan.Targets {
			if target.TargetID == cell.TargetID {
				return source, target, nil
			}
		}
	}
	return task.Source{}, task.Target{}, fmt.Errorf("DNS cell %s has no planned identities", cell.CellKey)
}

func callDNS(t *testing.T, client *mcp.ClientSession, args DNSArgs) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "dns", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func requireDNSToolError(t *testing.T, result *mcp.CallToolResult, want string) {
	t.Helper()
	if result == nil || !result.IsError {
		t.Fatalf("DNS arguments unexpectedly succeeded: %+v", result)
	}
	content, _ := json.Marshal(result.Content)
	if !strings.Contains(string(content), want) {
		t.Fatalf("DNS error does not contain %q: %s", want, content)
	}
}

func TestMCPDNSToolSchema(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "dns-source", NodeName: "dns-source", Capabilities: []string{"dns"}}}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	tools, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var dnsTool *mcp.Tool
	for _, tool := range tools.Tools {
		if tool.Name == "http" {
			t.Fatal("HTTP tool must remain unregistered")
		}
		if tool.Name == "dns" {
			dnsTool = tool
		}
	}
	if dnsTool == nil {
		t.Fatal("dns tool is missing")
	}
	if !strings.Contains(dnsTool.Description, "explicitly") || !strings.Contains(dnsTool.Description, "DoH") {
		t.Fatalf("DNS description does not restrict DoH to explicit requests: %q", dnsTool.Description)
	}
	schema, err := json.Marshal(dnsTool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"targets", "from", "resolvers", "address", "server_name", "query_type", "transport", "count", "interval_ms", "pkt_timeout_ms"} {
		if !strings.Contains(string(schema), `"`+field+`"`) {
			t.Errorf("DNS schema does not contain %q: %s", field, schema)
		}
	}
}

func TestMCPDNSMeasurement(t *testing.T) {
	executor := newDNSResultExecutor(nil)
	server, store := newMCPTestServer(t, source.StaticProvider{
		{SourceID: "ping-only", NodeName: "ping-only", Capabilities: []string{"ping"}},
		{SourceID: "dns-source", NodeName: "dns-source", Capabilities: []string{"dns"}},
	}, executor)
	executor.store = store
	client := newMCPTestClient(t, server.URL, "owner")

	result := callDNS(t, client, DNSArgs{
		Targets:   []string{"Example.COM.", "example.net"},
		Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}, {Address: "2001:db8::53"}},
		QueryType: "TXT", Transport: "TCP", Count: 2, IntervalMS: 1, PacketTimeoutMS: task.MaxDNSPacketTimeoutMS,
	})
	measurement := decodeMeasurement(t, result)
	requireDNSCompleted(t, executor, measurement)
	if measurement.Task.Kind != task.KindDNS || measurement.Task.Status != task.StatusCompleted || !measurement.Terminal {
		t.Fatalf("DNS Task kind/status/terminal = %s/%s/%v", measurement.Task.Kind, measurement.Task.Status, measurement.Terminal)
	}
	if measurement.Task.Client == nil || measurement.Task.Client.Name != "mcp" {
		t.Fatalf("DNS Task client = %+v", measurement.Task.Client)
	}
	if measurement.Task.Spec.DNS == nil || measurement.Task.Spec.DNS.QueryType != task.DNSQueryTypeTXT || measurement.Task.Spec.DNS.Transport != task.DNSTransportTCP {
		t.Fatalf("DNS spec = %+v", measurement.Task.Spec.DNS)
	}
	if len(measurement.Task.Plan.Sources) != 1 || measurement.Task.Plan.Sources[0].NodeName != "dns-source" {
		t.Fatalf("DNS Source selection included a non-DNS node: %+v", measurement.Task.Plan.Sources)
	}
	for _, target := range measurement.Task.Spec.Targets {
		if target.Kind != string(task.KindDNS) {
			t.Errorf("DNS input target kind = %q", target.Kind)
		}
	}
	if len(measurement.Task.Plan.Targets) != 4 || len(measurement.Task.Plan.Cells) != 4 {
		t.Fatalf("DNS query/resolver expansion = %d targets/%d cells, want 4/4", len(measurement.Task.Plan.Targets), len(measurement.Task.Plan.Cells))
	}
	for _, target := range measurement.Task.Plan.Targets {
		if target.Kind != string(task.KindDNS) || target.DNS == nil || target.DNS.QueryType != task.DNSQueryTypeTXT || target.DNS.Transport != task.DNSTransportTCP {
			t.Errorf("expanded DNS target = %+v", target)
		}
	}
	dnsEvents := 0
	for _, event := range measurement.Events {
		if event["type"] != "probe.dns.result.v1" {
			continue
		}
		dnsEvents++
		operation, _ := event["operation"].(map[string]any)
		if operation["final"] != true || event["matrix_eligible"] != true {
			t.Errorf("DNS event is not a final matrix result: %+v", event)
		}
		payload, _ := event["payload"].(map[string]any)
		if payload["query_type"] != task.DNSQueryTypeTXT || payload["transport"] != task.DNSTransportTCP || payload["rcode"] != "NOERROR" || payload["elapsed_ns"] != float64(125000) {
			t.Errorf("DNS result payload was not preserved: %+v", payload)
		}
	}
	if dnsEvents != 8 {
		t.Fatalf("final DNS event count = %d, want two rounds across four cells", dnsEvents)
	}
	if measurement.NextStreamSeq != measurement.Task.LastEventSeq+1 {
		t.Fatalf("DNS stream cursor = %d, Task watermark = %d", measurement.NextStreamSeq, measurement.Task.LastEventSeq)
	}

	defaults := decodeMeasurement(t, callDNS(t, client, DNSArgs{
		Targets: []string{"example.org"}, From: []string{"dns-source"},
		Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.54"}},
	}))
	if defaults.Task.Spec.DNS.QueryType != task.DNSQueryTypeA || defaults.Task.Spec.DNS.Transport != task.DNSTransportUDP ||
		defaults.Task.Spec.Count != 1 || defaults.Task.Spec.IntervalMS != 1000 || defaults.Task.Spec.PacketTimeoutMS != 1000 {
		t.Fatalf("DNS defaults = %+v", defaults.Task.Spec)
	}
}

func TestMCPDNSExplicitDoH(t *testing.T) {
	executor := newDNSResultExecutor(nil)
	server, store := newMCPTestServer(t, source.StaticProvider{{SourceID: "dns-source", NodeName: "dns-source", Capabilities: []string{"dns"}}}, executor)
	executor.store = store
	client := newMCPTestClient(t, server.URL, "owner")
	measurement := decodeMeasurement(t, callDNS(t, client, DNSArgs{
		Targets: []string{"example.com"}, From: []string{"dns-source"}, Transport: task.DNSTransportHTTP2,
		Resolvers: []task.DNSResolverSpec{{Address: "https://192.0.2.53/dns-query", ServerName: "DNS.EXAMPLE."}},
	}))
	requireDNSCompleted(t, executor, measurement)
	resolver := measurement.Task.Spec.DNS.Resolvers[0]
	if resolver.Address != "https://192.0.2.53:443/dns-query" || resolver.ServerName != "dns.example" {
		t.Fatalf("normalized DoH resolver = %+v", resolver)
	}
	for _, event := range measurement.Events {
		if event["type"] != "probe.dns.result.v1" {
			continue
		}
		payload, _ := event["payload"].(map[string]any)
		if payload["resolver"] != resolver.Address || payload["server_name"] != resolver.ServerName || payload["transport"] != task.DNSTransportHTTP2 {
			t.Fatalf("DoH result payload = %+v", payload)
		}
		return
	}
	t.Fatal("DoH Task returned no final DNS event")
}

func TestMCPDNSValidation(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "dns-source", NodeName: "dns-source", Capabilities: []string{"dns"}}}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	base := func() DNSArgs {
		return DNSArgs{Targets: []string{"example.com"}, From: []string{"dns-source"}, Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}}}
	}
	tests := []struct {
		name   string
		mutate func(*DNSArgs)
		want   string
	}{
		{name: "missing targets", mutate: func(args *DNSArgs) { args.Targets = []string{} }, want: "targets must contain 1 to 4"},
		{name: "too many targets", mutate: func(args *DNSArgs) {
			args.Targets = []string{"a.example", "b.example", "c.example", "d.example", "e.example"}
		}, want: "targets must contain 1 to 4"},
		{name: "blank target", mutate: func(args *DNSArgs) { args.Targets = []string{" "} }, want: "targets cannot be empty"},
		{name: "invalid target", mutate: func(args *DNSArgs) { args.Targets = []string{"bad name"} }, want: "valid hostname"},
		{name: "missing resolvers", mutate: func(args *DNSArgs) { args.Resolvers = []task.DNSResolverSpec{} }, want: "resolvers must contain 1 to 4"},
		{name: "too many resolvers", mutate: func(args *DNSArgs) {
			args.Resolvers = []task.DNSResolverSpec{{Address: "192.0.2.1"}, {Address: "192.0.2.2"}, {Address: "192.0.2.3"}, {Address: "192.0.2.4"}, {Address: "192.0.2.5"}}
		}, want: "resolvers must contain 1 to 4"},
		{name: "blank resolver", mutate: func(args *DNSArgs) { args.Resolvers = []task.DNSResolverSpec{{Address: " "}} }, want: "resolver address cannot be empty"},
		{name: "hostname resolver", mutate: func(args *DNSArgs) { args.Resolvers = []task.DNSResolverSpec{{Address: "resolver.example:53"}} }, want: "DNS resolver must use IP"},
		{name: "too many sources", mutate: func(args *DNSArgs) { args.From = []string{"a", "b", "c", "d", "e"} }, want: "at most 4 sources"},
		{name: "count", mutate: func(args *DNSArgs) { args.Count = maxDNSCount + 1 }, want: "count must be between 1 and 5"},
		{name: "interval", mutate: func(args *DNSArgs) { args.IntervalMS = maxIntervalMS + 1 }, want: "interval_ms must be between 1 and 1000"},
		{name: "timeout below engine minimum", mutate: func(args *DNSArgs) { args.PacketTimeoutMS = task.MinDNSPacketTimeoutMS - 1 }, want: "pkt_timeout_ms must be between 10 and 10000"},
		{name: "timeout above engine maximum", mutate: func(args *DNSArgs) { args.PacketTimeoutMS = task.MaxDNSPacketTimeoutMS + 1 }, want: "pkt_timeout_ms must be between 10 and 10000"},
		{name: "query type", mutate: func(args *DNSArgs) { args.QueryType = "any" }, want: "query_type must be"},
		{name: "transport", mutate: func(args *DNSArgs) { args.Transport = "https" }, want: "transport must be"},
		{name: "UDP server name", mutate: func(args *DNSArgs) { args.Resolvers[0].ServerName = "dns.example" }, want: "server_name is only valid"},
		{name: "DoH is not inferred", mutate: func(args *DNSArgs) { args.Resolvers[0].Address = "https://192.0.2.53/dns-query" }, want: "DNS resolver must use IP"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := base()
			test.mutate(&args)
			requireDNSToolError(t, callDNS(t, client, args), test.want)
		})
	}
}

func TestMCPDNSRequiresDNSCapability(t *testing.T) {
	executor := newDNSResultExecutor(nil)
	server, store := newMCPTestServer(t, source.StaticProvider{
		{SourceID: "ping-only", NodeName: "ping-only", Capabilities: []string{"ping", "udp", "tcp"}},
		{SourceID: "dns-only", NodeName: "dns-only", Capabilities: []string{"dns"}},
	}, executor)
	executor.store = store
	client := newMCPTestClient(t, server.URL, "owner")
	rejected := callDNS(t, client, DNSArgs{Targets: []string{"example.com"}, From: []string{"ping-only"}, Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}}})
	requireDNSToolError(t, rejected, "capabilities required for dns")
	accepted := decodeMeasurement(t, callDNS(t, client, DNSArgs{Targets: []string{"example.com"}, From: []string{"dns-only"}, Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}}}))
	requireDNSCompleted(t, executor, accepted)
	if len(accepted.Task.Plan.Sources) != 1 || accepted.Task.Plan.Sources[0].NodeName != "dns-only" {
		t.Fatalf("dns-only Source was rejected: %+v", accepted.Task.Plan.Sources)
	}
}

func TestMCPDNSExpandedCellsUseTaskLimit(t *testing.T) {
	executor := newDNSResultExecutor(nil)
	sources := source.StaticProvider{
		{SourceID: "dns-a", NodeName: "dns-a", Capabilities: []string{"dns"}},
		{SourceID: "dns-b", NodeName: "dns-b", Capabilities: []string{"dns"}},
		{SourceID: "dns-c", NodeName: "dns-c", Capabilities: []string{"dns"}},
		{SourceID: "dns-d", NodeName: "dns-d", Capabilities: []string{"dns"}},
	}
	server, store := newMCPTestServer(t, sources, executor)
	executor.store = store
	client := newMCPTestClient(t, server.URL, "owner")
	measurement := decodeMeasurement(t, callDNS(t, client, DNSArgs{
		Targets:   []string{"a.example", "b.example", "c.example", "d.example"},
		From:      []string{"dns-a", "dns-b", "dns-c", "dns-d"},
		Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.1"}, {Address: "192.0.2.2"}, {Address: "192.0.2.3"}, {Address: "192.0.2.4"}},
	}))
	requireDNSCompleted(t, executor, measurement)
	if len(measurement.Task.Plan.Targets) != 16 || len(measurement.Task.Plan.Cells) != 64 {
		t.Fatalf("maximum bounded DNS plan = %d targets/%d cells, want 16/64", len(measurement.Task.Plan.Targets), len(measurement.Task.Plan.Cells))
	}
	if len(measurement.Task.Plan.Cells) > task.MaxTaskCells {
		t.Fatalf("DNS plan exceeds Task cell limit: %d", len(measurement.Task.Plan.Cells))
	}
}

func TestMCPDNSTaskCancelStopsRemoteTask(t *testing.T) {
	executor := &blockingExecutor{started: make(chan task.Task, 1), cancelled: make(chan string, 1)}
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "dns-source", NodeName: "dns-source", Capabilities: []string{"dns"}}}, executor)
	client := newMCPTestClient(t, server.URL, "owner")
	result := make(chan error, 1)
	go func() {
		_, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "dns", Arguments: DNSArgs{
			Targets: []string{"example.com"}, From: []string{"dns-source"}, Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}},
			Count: maxDNSCount, IntervalMS: 1000, PacketTimeoutMS: 1000,
		}})
		result <- err
	}()
	var created task.Task
	select {
	case created = <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("DNS executor did not start")
	}
	if created.Kind != task.KindDNS || created.Spec.DNS == nil || created.Spec.Targets[0].Kind != string(task.KindDNS) {
		t.Fatalf("cancelled DNS Task = %+v", created)
	}
	cancelResult, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "task-cancel", Arguments: TaskArgs{TaskID: created.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, cancelResult); got.Task.TaskID != created.TaskID {
		t.Fatalf("task-cancel returned Task %q, want %q", got.Task.TaskID, created.TaskID)
	}
	select {
	case taskID := <-executor.cancelled:
		if taskID != created.TaskID {
			t.Fatalf("cancelled DNS Task = %q, want %q", taskID, created.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("remote executor was not cancelled by DNS task-cancel")
	}
	if err := <-result; err != nil {
		t.Fatalf("DNS call after explicit Task cancellation: %v", err)
	}
}

func TestMCPDNSMeasurementTimeoutCancelsTask(t *testing.T) {
	store := task.NewMemoryStore()
	executor := &blockingExecutor{started: make(chan task.Task, 1), cancelled: make(chan string, 1)}
	hub := taskapi.New(store, taskapi.Config{Executor: executor, HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = hub.Close() })
	s := &server{tasks: hub}
	ownerCtx := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "owner")
	ctx, cancel := context.WithTimeout(ownerCtx, 100*time.Millisecond)
	defer cancel()
	measurement, err := s.runMeasurement(ctx, task.KindDNS, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "dns-source"}}, Targets: []task.TargetSpec{{Kind: string(task.KindDNS), Input: "example.com"}},
		DNS:   &task.DNSSpec{Resolvers: []task.DNSResolverSpec{{Address: "192.0.2.53"}}, QueryType: task.DNSQueryTypeA, Transport: task.DNSTransportUDP},
		Count: maxDNSCount, IntervalMS: 1000, PacketTimeoutMS: 1000,
	})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("DNS measurement timeout error = %v", err)
	}
	var measurementErr *MeasurementError
	if !errors.As(err, &measurementErr) || measurementErr.TaskID == "" || measurement.Task.TaskID != measurementErr.TaskID {
		t.Fatalf("DNS timeout did not retain the durable Task handle: result=%+v error=%+v", measurement, measurementErr)
	}
	select {
	case created := <-executor.started:
		if created.TaskID != measurementErr.TaskID || created.Kind != task.KindDNS {
			t.Fatalf("timeout Task = %q/%s, want %q/dns", created.TaskID, created.Kind, measurementErr.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DNS executor did not start before timeout")
	}
	select {
	case taskID := <-executor.cancelled:
		if taskID != measurementErr.TaskID {
			t.Fatalf("timeout cancelled DNS Task %q, want %q", taskID, measurementErr.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unfinished DNS Task was not cancelled after timeout")
	}
}
