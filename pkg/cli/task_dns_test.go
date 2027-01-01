package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func testDNSCommand() *TaskDNSCmd {
	return &TaskDNSCmd{
		Source: []string{"S1"}, Transport: taskclient.TransportNDJSON,
		Interval: time.Millisecond, Timeout: 100 * time.Millisecond, Count: 1,
		QueryType: task.DNSQueryTypeA, DNSTransport: task.DNSTransportUDP,
		Resolver: []string{"1.1.1.1"}, Targets: []string{"example.com"},
	}
}

func testDNSClient() *fakeTaskAPIClient {
	return &fakeTaskAPIClient{sources: []source.Info{{NodeName: "S1", Capabilities: []string{"dns"}}}}
}

func TestKongDNSDefaultsAndDistinctTransports(t *testing.T) {
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"dns", "--resolver=1.1.1.1", "example.com"}); err != nil {
		t.Fatal(err)
	}
	if root.DNS.QueryType != "a" || root.DNS.DNSTransport != "udp" || root.DNS.Transport != taskclient.TransportAuto || root.DNS.Count != 1 {
		t.Fatalf("DNS defaults = %+v", root.DNS)
	}

	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{
		"dns", "--source=S1", "--transport=ndjson", "--dns-transport=tls", "--query-type=txt",
		"--resolver=tls://1.1.1.1", "--server-name=tls://1.1.1.1=dns.example",
		"--count=2", "--interval=10ms", "--timeout=20ms", "example.com", "example.org",
	}
	if _, err := parser.Parse(args); err != nil {
		t.Fatal(err)
	}
	cmd := root.DNS
	if cmd.Transport != taskclient.TransportNDJSON || cmd.DNSTransport != "tls" || cmd.QueryType != "txt" || cmd.Count != 2 || len(cmd.Targets) != 2 {
		t.Fatalf("parsed DNS command = %+v", cmd)
	}
	if len(cmd.Resolver) != 1 || len(cmd.ServerName) != 1 || cmd.ServerName[0] != "tls://1.1.1.1=dns.example" {
		t.Fatalf("parsed DNS resolvers = %+v, server names = %+v", cmd.Resolver, cmd.ServerName)
	}
}

func TestDNSCommandCreatesStructuredSpecWithoutClientPlanExpansion(t *testing.T) {
	client := testDNSClient()
	cmd := testDNSCommand()
	cmd.Count = 2
	cmd.DNSTransport = task.DNSTransportTLS
	cmd.Resolver = []string{"tls://1.1.1.1", "tls://[2001:db8::1]:853"}
	cmd.ServerName = []string{"tls://1.1.1.1=dns.one.example", "tls://[2001:db8::1]:853=dns.two.example"}
	cmd.Targets = []string{"example.com", "example.org"}
	var eventTransport taskclient.Transport
	client.subscribe = func(_ context.Context, transport taskclient.Transport, _ func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		eventTransport = transport
		return taskclient.SubscribeReport{}, nil
	}
	if err := cmd.RunWithClient(context.Background(), client, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if client.kind != task.KindDNS || eventTransport != taskclient.TransportNDJSON {
		t.Fatalf("created kind = %q, event transport = %q", client.kind, eventTransport)
	}
	spec := client.spec
	if spec.DNS == nil || spec.DNS.QueryType != "a" || spec.DNS.Transport != "tls" || len(spec.DNS.Resolvers) != 2 {
		t.Fatalf("DNS spec = %+v", spec.DNS)
	}
	if spec.DNS.Resolvers[0].Address != "tls://1.1.1.1" || spec.DNS.Resolvers[0].ServerName != "dns.one.example" || spec.DNS.Resolvers[1].ServerName != "dns.two.example" {
		t.Fatalf("DNS resolvers = %+v", spec.DNS.Resolvers)
	}
	if len(spec.Targets) != 2 || spec.Targets[0].Kind != "dns" || spec.Targets[1].Input != "example.org" {
		t.Fatalf("unexpanded DNS targets = %+v", spec.Targets)
	}
	if spec.Count != 2 || spec.IntervalMS != 1 || spec.PacketTimeoutMS != 100 || spec.L4PacketType != "" || spec.PreferV4 || spec.PreferV6 {
		t.Fatalf("DNS common spec = %+v", spec)
	}
}

func TestDNSSourceSelectionRequiresDNSCapability(t *testing.T) {
	client := &fakeTaskAPIClient{sources: []source.Info{
		{NodeName: "ping-only", Capabilities: []string{"ping", "tcp"}},
		{NodeName: "dns-only", Capabilities: []string{"dns"}},
	}}
	sources, err := selectDNSSources(context.Background(), client, nil)
	if err != nil || len(sources) != 1 || sources[0].NodeName != "dns-only" {
		t.Fatalf("automatic DNS sources = %+v, error = %v", sources, err)
	}
	sources, err = selectDNSSources(context.Background(), client, []string{"dns-only", "dns-only"})
	if err != nil || len(sources) != 1 {
		t.Fatalf("explicit duplicate DNS sources = %+v, error = %v", sources, err)
	}
	if _, err := selectDNSSources(context.Background(), client, []string{"ping-only"}); err == nil || !strings.Contains(err.Error(), "lacks dns capability") {
		t.Fatalf("incapable explicit source error = %v", err)
	}
	client.sources = client.sources[:1]
	if _, err := selectDNSSources(context.Background(), client, nil); err == nil || !strings.Contains(err.Error(), "no sources with dns capability") {
		t.Fatalf("incapable automatic source error = %v", err)
	}
}

func TestDNSCommandRejectsInvalidInputBeforeCreate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*TaskDNSCmd)
		want   string
	}{
		{name: "continuous", mutate: func(cmd *TaskDNSCmd) { cmd.Count = 0 }, want: "does not support continuous"},
		{name: "large count", mutate: func(cmd *TaskDNSCmd) { cmd.Count = 1001 }, want: "between 1 and 1000"},
		{name: "missing targets", mutate: func(cmd *TaskDNSCmd) { cmd.Targets = nil }, want: "at least one query name"},
		{name: "missing resolver", mutate: func(cmd *TaskDNSCmd) { cmd.Resolver = nil }, want: "at least one resolver"},
		{name: "bad query", mutate: func(cmd *TaskDNSCmd) { cmd.QueryType = "soa" }, want: "query-type"},
		{name: "bad transport", mutate: func(cmd *TaskDNSCmd) { cmd.DNSTransport = "quic" }, want: "dns-transport"},
		{name: "short timeout", mutate: func(cmd *TaskDNSCmd) { cmd.Timeout = time.Millisecond }, want: "between 10ms and 10s"},
		{name: "long timeout", mutate: func(cmd *TaskDNSCmd) { cmd.Timeout = 11 * time.Second }, want: "between 10ms and 10s"},
		{name: "bad assignment", mutate: func(cmd *TaskDNSCmd) { cmd.ServerName = []string{"bad"} }, want: "resolver=name"},
		{name: "unknown assignment", mutate: func(cmd *TaskDNSCmd) { cmd.DNSTransport = "tls"; cmd.ServerName = []string{"8.8.8.8=dns.example"} }, want: "unknown resolver"},
		{name: "duplicate assignment", mutate: func(cmd *TaskDNSCmd) { cmd.ServerName = []string{"1.1.1.1=one.example", "1.1.1.1=two.example"} }, want: "duplicate server-name"},
		{name: "insecure assignment", mutate: func(cmd *TaskDNSCmd) { cmd.ServerName = []string{"1.1.1.1=dns.example"} }, want: "requires dns-transport"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := testDNSClient()
			cmd := testDNSCommand()
			test.mutate(cmd)
			err := cmd.RunWithClient(context.Background(), client, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if client.kind != "" || client.spec.Targets != nil {
				t.Fatal("invalid DNS command reached CreateTask")
			}
		})
	}
}

func TestTaskBatchRunnerDNSBoundsInputAndResolverMappings(t *testing.T) {
	client := &fakeTaskAPIClient{sources: []source.Info{
		{NodeName: "S1", Capabilities: []string{"dns"}},
		{NodeName: "S2", Capabilities: []string{"dns"}},
	}}
	runner := &TaskBatchRunner{Client: client, Limits: BatchLimits{MaxDNSCount: 2, MaxSources: 1}}
	args := []string{
		"--dns-transport=tls", "--count=99", "--interval=5s", "--timeout=5s", "--source=S1", "--source=S2",
		"--resolver=tls://1.0.0.1", "--resolver=tls://1.0.0.2", "--resolver=tls://1.0.0.3", "--resolver=tls://1.0.0.4", "--resolver=tls://1.0.0.5",
		"--server-name=tls://1.0.0.1=one.example", "--server-name=tls://1.0.0.2=two.example",
		"--server-name=tls://1.0.0.3=three.example", "--server-name=tls://1.0.0.4=four.example", "--server-name=tls://1.0.0.5=five.example",
		"example.com",
	}
	if err := runner.Run(context.Background(), BatchCommandDNS, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	spec := client.spec
	if client.kind != task.KindDNS || spec.Count != 2 || spec.IntervalMS != 1000 || spec.PacketTimeoutMS != 1000 || len(spec.Sources) != 1 {
		t.Fatalf("bounded DNS spec = %+v, kind = %q", spec, client.kind)
	}
	if spec.DNS == nil || len(spec.DNS.Resolvers) != 4 {
		t.Fatalf("bounded DNS resolvers = %+v", spec.DNS)
	}
	for index, resolver := range spec.DNS.Resolvers {
		if strings.Contains(resolver.Address, "1.0.0.5") || strings.Contains(resolver.ServerName, "five.example") {
			t.Fatalf("discarded resolver mapping survived: %+v", resolver)
		}
		if resolver.ServerName == "" {
			t.Fatalf("retained resolver %d lost server_name: %+v", index, resolver)
		}
	}
}

func TestTaskBatchRunnerDNSRequiresOneQueryName(t *testing.T) {
	client := testDNSClient()
	runner := &TaskBatchRunner{Client: client}
	err := runner.Run(context.Background(), BatchCommandDNS, []string{"--resolver=1.1.1.1", "one.example", "two.example"}, &bytes.Buffer{})
	var usage *BatchUsageError
	if !errors.As(err, &usage) || !strings.Contains(err.Error(), "exactly one query name") {
		t.Fatalf("multiple query error = %v", err)
	}
	if client.kind != "" {
		t.Fatal("invalid DNS batch command reached CreateTask")
	}
}

func TestTaskBatchRunnerDNSUsesFiniteDefaultCount(t *testing.T) {
	client := testDNSClient()
	runner := &TaskBatchRunner{Client: client}
	args := []string{"--count=0", "--source=S1", "--resolver=1.1.1.1", "example.com"}
	if err := runner.Run(context.Background(), BatchCommandDNS, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if client.spec.Count != 1 {
		t.Fatalf("DNS batch default count = %d, want 1", client.spec.Count)
	}
}

func TestInterruptedDNSCancelsTaskAndKeepsResults(t *testing.T) {
	client := testDNSClient()
	cmd := testDNSCommand()
	cmd.Count = 2
	ctx, cancel := context.WithCancel(context.Background())
	client.subscribe = func(ctx context.Context, _ taskclient.Transport, handle func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		if err := handle(dnsResultMessage(t, client.created, 1, "ok", "NOERROR", []string{"192.0.2.1"}, nil)); err != nil {
			return taskclient.SubscribeReport{}, err
		}
		payload, err := json.Marshal(task.StateChangePayload{FromState: task.StatusRunning, ToState: task.StatusCancelled, Revision: 3})
		if err != nil {
			return taskclient.SubscribeReport{}, err
		}
		event := task.TaskEvent{TaskID: client.created.TaskID, Category: task.CategoryTask, Type: "task.state_changed.v1", Payload: payload}
		if err := handle(task.StreamMessage{TaskID: client.created.TaskID, Event: &event}); err != nil {
			return taskclient.SubscribeReport{}, err
		}
		cancel()
		<-ctx.Done()
		return taskclient.SubscribeReport{}, nil
	}
	var output bytes.Buffer
	if err := cmd.RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	if client.cancelledID != client.created.TaskID {
		t.Fatalf("cancelled task = %q, want %q", client.cancelledID, client.created.TaskID)
	}
	if !strings.Contains(output.String(), "answer=192.0.2.1") || strings.Contains(output.String(), "task cancelled") {
		t.Fatalf("interrupted DNS output = %s", output.String())
	}
}

func dnsRendererTask(t *testing.T) task.Task {
	t.Helper()
	spec := task.Spec{
		Sources: []task.SourceSpec{{NodeName: "S1"}}, Targets: []task.TargetSpec{{Kind: "dns", Input: "example.com"}},
		Count: 1, IntervalMS: 1, PacketTimeoutMS: 100,
		DNS: &task.DNSSpec{Resolvers: []task.DNSResolverSpec{{Address: "1.1.1.1", ServerName: ""}}, QueryType: "a", Transport: "udp"},
	}
	created, err := task.NewTask("dns-render-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, task.KindDNS, spec, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func dnsResultMessage(t *testing.T, created task.Task, sample int64, status, rcode string, answers []string, probeErr *task.Error) task.StreamMessage {
	t.Helper()
	cell := created.Plan.Cells[0]
	source := created.Plan.Sources[0]
	target := created.Plan.Targets[0]
	payload := task.DNSResultPayload{
		Resolver: target.DNS.Resolver, Query: target.Input, QueryType: target.DNS.QueryType, Transport: target.DNS.Transport,
		ServerName: target.DNS.ServerName, Rcode: rcode, Answers: answers, ElapsedNS: 1250000, StartedAt: time.Now().UTC(),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := task.TaskEvent{
		SchemaVersion: task.SchemaVersion, EventID: task.EventID(created.TaskID, sample), TaskID: created.TaskID, StreamSeq: sample,
		Generation: 1, Category: task.CategoryProbe, Type: "probe.dns.result.v1", OccurredAt: &now, ReceivedAt: now, PersistedAt: now,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
		Outcome:   &task.Outcome{Status: status}, MatrixEligible: true, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	}
	return task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "event.v1", TaskID: created.TaskID, SubscriptionID: "sub", Event: &event}
}

func TestDNSRendererShowsFinalAnswersErrorsAndTruncation(t *testing.T) {
	created := dnsRendererTask(t)
	var output bytes.Buffer
	renderer := newDNSRenderer(&output, created)
	nonFinal := dnsResultMessage(t, created, 1, "ok", "NOERROR", []string{"192.0.2.1"}, nil)
	nonFinal.Event.Operation.Final = false
	if err := renderer.Handle(nonFinal); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("non-final DNS event produced output: %s", output.String())
	}
	success := dnsResultMessage(t, created, 1, "ok", "NOERROR", []string{"192.0.2.1", "192.0.2.2"}, nil)
	var payload task.DNSResultPayload
	if err := json.Unmarshal(success.Event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	payload.AnswersTruncated = true
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	success.Event.Payload = encoded
	if err := renderer.Handle(success); err != nil {
		t.Fatal(err)
	}
	servfail := dnsResultMessage(t, created, 2, "servfail", "SERVFAIL", []string{}, &task.Error{Message: "the DNS resolver returned SERVFAIL"})
	if err := renderer.Handle(servfail); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		"S1: query=example.com type=a resolver=1.1.1.1:53 transport=udp status=ok rcode=NOERROR elapsed=1.250ms",
		"answer=192.0.2.1", "answer=192.0.2.2", "answers_truncated=true",
		"status=servfail rcode=SERVFAIL", "answers=-", "error=the DNS resolver returned SERVFAIL",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("DNS output missing %q:\n%s", expected, text)
		}
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
}

func TestDNSRendererRejectsMalformedEventsAndReturnsTerminalFailure(t *testing.T) {
	created := dnsRendererTask(t)
	renderer := newDNSRenderer(&outputDiscard{}, created)
	wrongType := dnsResultMessage(t, created, 1, "ok", "NOERROR", nil, nil)
	wrongType.Event.Type = "probe.icmp.result.v1"
	if err := renderer.Handle(wrongType); err == nil || !strings.Contains(err.Error(), "unsupported probe event") {
		t.Fatalf("wrong event type error = %v", err)
	}
	unknownSource := dnsResultMessage(t, created, 1, "ok", "NOERROR", nil, nil)
	unknownSource.Event.Source.SourceID = "unknown"
	if err := renderer.Handle(unknownSource); err == nil || !strings.Contains(err.Error(), "unknown source") {
		t.Fatalf("unknown source error = %v", err)
	}
	reason := &task.Error{Message: "executor failed"}
	payload, err := json.Marshal(task.StateChangePayload{FromState: task.StatusRunning, ToState: task.StatusFailed, Revision: 2, Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	event := task.TaskEvent{TaskID: created.TaskID, Category: task.CategoryTask, Type: "task.state_changed.v1", Payload: payload}
	if err := renderer.Handle(task.StreamMessage{Event: &event}); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Finish(); err == nil || !strings.Contains(err.Error(), "executor failed") {
		t.Fatalf("terminal failure = %v", err)
	}
}

type outputDiscard struct{}

func (*outputDiscard) Write(value []byte) (int, error) { return len(value), nil }
