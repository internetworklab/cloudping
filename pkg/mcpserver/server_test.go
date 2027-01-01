package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type testIPInfoAdapter struct{ name string }

func (a testIPInfoAdapter) GetName() string { return a.name }
func (a testIPInfoAdapter) GetIPInfo(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &ipinfo.BasicIPInfo{ASN: "AS64500", ISP: "MCP test provider", Location: ip}, nil
}

func newMCPTestServer(t *testing.T, sources source.StaticProvider, executor task.Executor) (*httptest.Server, task.Store) {
	t.Helper()
	store := task.NewMemoryStore()
	if executor == nil {
		executor = &taskmock.Executor{Store: store}
	}
	hub := taskapi.New(store, taskapi.Config{Sources: sources, Executor: executor, HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = hub.Close() })
	providers := ipinfo.NewIPInfoProviderRegistry()
	providers.RegisterAdapter(testIPInfoAdapter{name: "mock-ipinfo"})
	handler, err := NewHandler(Config{Tasks: hub, IPInfo: providers, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject := r.Header.Get("X-Test-Subject")
		if subject == "" {
			subject = "owner"
		}
		if subject != "none" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, subject))
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, store
}

type subjectRoundTripper struct{ subject string }

func (t subjectRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set("X-Test-Subject", t.subject)
	return http.DefaultTransport.RoundTrip(r)
}

func newMCPTestClient(t *testing.T, endpoint, subject string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "cloudping-test-client", Version: "v1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: endpoint + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: subjectRoundTripper{subject: subject}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func decodeMeasurement(t *testing.T, result *mcp.CallToolResult) MeasurementResult {
	t.Helper()
	if result == nil {
		t.Fatal("missing tool result")
	}
	if result.IsError {
		data, _ := json.Marshal(result.Content)
		t.Fatalf("tool returned error: %s", data)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var measurement MeasurementResult
	if err := json.Unmarshal(data, &measurement); err != nil {
		t.Fatalf("decode structured Task result: %v; json=%s", err, data)
	}
	return measurement
}

func rawRPC(t *testing.T, endpoint, method string, id int) map[string]any {
	t.Helper()
	meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    ProtocolVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "raw-test", "version": "v1"},
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": map[string]any{"_meta": meta}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", ProtocolVersion)
	req.Header.Set("Mcp-Method", method)
	req.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s HTTP status = %d", method, response.StatusCode)
	}
	var decoded map[string]any
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["error"] != nil {
		t.Fatalf("%s JSON-RPC error = %+v", method, decoded["error"])
	}
	return decoded
}

func rpcResult(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing JSON-RPC result: %+v", response)
	}
	if result["resultType"] != "complete" {
		t.Fatalf("resultType = %v, want complete", result["resultType"])
	}
	return result
}

func TestMCPDiscoverAndTools(t *testing.T) {
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "udp"}}}, nil)
	discover := rpcResult(t, rawRPC(t, server.URL, "server/discover", 1))
	versions, ok := discover["supportedVersions"].([]any)
	if !ok || len(versions) != 1 || versions[0] != ProtocolVersion {
		t.Fatalf("discover versions = %v", discover["supportedVersions"])
	}
	if discover["cacheScope"] != "private" || discover["ttlMs"] != float64(0) {
		t.Fatalf("discover cache policy = %q/%v", discover["cacheScope"], discover["ttlMs"])
	}
	tools := rpcResult(t, rawRPC(t, server.URL, "tools/list", 2))
	if _, ok := tools["tools"].([]any); !ok {
		t.Fatalf("tools/list missing tools: %+v", tools)
	}

	client := newMCPTestClient(t, server.URL, "owner")
	if got := client.InitializeResult().ProtocolVersion; got != ProtocolVersion {
		t.Fatalf("negotiated protocol = %q, want %q", got, ProtocolVersion)
	}
	ctx := context.Background()
	toolList, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantTools := []string{"dns", "ip-query", "ping", "task-cancel", "task-get", "traceroute"}
	gotTools := make([]string, 0, len(toolList.Tools))
	for _, tool := range toolList.Tools {
		gotTools = append(gotTools, tool.Name)
	}
	slices.Sort(gotTools)
	if !slices.Equal(gotTools, wantTools) {
		t.Fatalf("tools = %v, want %v", gotTools, wantTools)
	}

	pingResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"mock-source"}, Count: 2, IntervalMS: 1, PacketTimeoutMS: 100,
	}})
	if err != nil {
		t.Fatal(err)
	}
	ping := decodeMeasurement(t, pingResult)
	if ping.Task.Kind != task.KindPing || ping.Task.Status != task.StatusCompleted || !ping.Terminal {
		t.Fatalf("ping Task = %+v", ping.Task)
	}
	if ping.Task.Client == nil || ping.Task.Client.Name != "mcp" || ping.Task.Spec.Count != 2 {
		t.Fatalf("ping client/spec = %+v %+v", ping.Task.Client, ping.Task.Spec)
	}
	if len(ping.Events) < 3 || ping.NextStreamSeq != ping.Task.LastEventSeq+1 {
		t.Fatalf("ping events/cursor = %d/%d, watermark %d", len(ping.Events), ping.NextStreamSeq, ping.Task.LastEventSeq)
	}

	gotTask, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{TaskID: ping.Task.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, gotTask); got.Task.TaskID != ping.Task.TaskID || len(got.Events) != len(ping.Events) {
		t.Fatalf("task-get mismatch: %+v", got)
	}
	cancelled, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-cancel", Arguments: TaskArgs{TaskID: ping.Task.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, cancelled); got.Task.Status != task.StatusCompleted {
		t.Fatalf("terminal cancel is not idempotent: %+v", got.Task)
	}

	traceResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "traceroute", Arguments: TracerouteArgs{
		IP: "192.0.2.1", From: []string{"mock-source"}, Count: 1, MaxHops: 3, IntervalMS: 1, PacketTimeoutMS: 100,
	}})
	if err != nil {
		t.Fatal(err)
	}
	trace := decodeMeasurement(t, traceResult)
	if trace.Task.Kind != task.KindTraceroute || trace.Task.Status != task.StatusCompleted || trace.Task.Spec.MaxHops != 3 {
		t.Fatalf("traceroute Task = %+v", trace.Task)
	}

	resourceList, err := client.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resourceList.Resources) != 2 {
		t.Fatalf("resources = %+v", resourceList.Resources)
	}
	templates, err := client.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(templates.ResourceTemplates) != 1 || templates.ResourceTemplates[0].URITemplate != TaskPageURITemplate {
		t.Fatalf("resource templates = %+v", templates.ResourceTemplates)
	}
	sourcesResource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: SourcesURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(sourcesResource.Contents) != 1 || !strings.Contains(sourcesResource.Contents[0].Text, "mock-source") {
		t.Fatalf("sources resource = %+v", sourcesResource.Contents)
	}
	if sourcesResource.CacheScope != "private" || sourcesResource.TTLMs != 0 {
		t.Fatalf("sources cache policy = %q/%d", sourcesResource.CacheScope, sourcesResource.TTLMs)
	}
	taskResource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: TaskResourceURIPrefix + ping.Task.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	if len(taskResource.Contents) != 1 || !strings.Contains(taskResource.Contents[0].Text, ping.Task.TaskID) {
		t.Fatalf("Task resource = %+v", taskResource.Contents)
	}
	ipResource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: IPInfoProvidersURI})
	if err != nil {
		t.Fatal(err)
	}
	if len(ipResource.Contents) != 1 || !strings.Contains(ipResource.Contents[0].Text, "mock-ipinfo") {
		t.Fatalf("IPInfo resource = %+v", ipResource.Contents)
	}
	ipResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ip-query", Arguments: IPQueryArgs{IP: "192.0.2.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if ipResult.IsError {
		t.Fatalf("ip-query failed: %+v", ipResult.Content)
	}
	ipData, _ := json.Marshal(ipResult.StructuredContent)
	if !bytes.Contains(ipData, []byte("AS64500")) || !bytes.Contains(ipData, []byte("mock-ipinfo")) {
		t.Fatalf("ip-query structured result = %s", ipData)
	}
}

func TestMCPValidationAndOwnerIsolation(t *testing.T) {
	server, store := newMCPTestServer(t, source.StaticProvider{
		{SourceID: "source-a", NodeName: "source-a", Capabilities: []string{"ping"}},
		{SourceID: "source-b", NodeName: "source-b", Capabilities: []string{"ping"}},
	}, nil)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	missingFrom, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{Destinations: []string{"192.0.2.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !missingFrom.IsError {
		t.Fatal("multiple visible sources accepted an implicit fan-out")
	}
	explicit, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"source-a"}, Count: 1, IntervalMS: 1, PacketTimeoutMS: 100,
	}})
	if err != nil {
		t.Fatal(err)
	}
	created := decodeMeasurement(t, explicit)

	udpRejected, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"source-a"}, L4PacketType: "udp",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !udpRejected.IsError {
		t.Fatal("UDP Task accepted a source without udp capability")
	}

	other := newMCPTestClient(t, server.URL, "other")
	foreign, err := other.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{TaskID: created.Task.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if !foreign.IsError {
		t.Fatal("cross-owner task-get succeeded")
	}
	if _, err := other.ReadResource(ctx, &mcp.ReadResourceParams{URI: TaskResourceURIPrefix + created.Task.TaskID}); err == nil {
		t.Fatal("cross-owner Task resource read succeeded")
	}
	page, err := store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("foreign owner can see Tasks: %+v", page.Items)
	}

	anonymous := newMCPTestClient(t, server.URL, "none")
	unauthenticated, err := anonymous.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"source-a"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !unauthenticated.IsError {
		t.Fatal("missing subject was accepted")
	}
	invalid, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"source-a"}, Count: maxPingCount + 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !invalid.IsError {
		t.Fatal("out-of-range count accepted")
	}
	badIP, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ip-query", Arguments: IPQueryArgs{IP: "not-an-ip"}})
	if err != nil {
		t.Fatal(err)
	}
	if !badIP.IsError {
		t.Fatal("invalid IP accepted")
	}
}

type blockingExecutor struct {
	started   chan task.Task
	cancelled chan string
}

func (e *blockingExecutor) Execute(ctx context.Context, created task.Task) error {
	e.started <- created
	<-ctx.Done()
	e.cancelled <- created.TaskID
	return ctx.Err()
}

func TestMCPTaskCancelStopsRemoteTask(t *testing.T) {
	executor := &blockingExecutor{started: make(chan task.Task, 1), cancelled: make(chan string, 1)}
	server, _ := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping"}}}, executor)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	result := make(chan error, 1)
	go func() {
		_, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: PingArgs{
			Destinations: []string{"192.0.2.1"}, From: []string{"mock-source"}, Count: 5, IntervalMS: 1000, PacketTimeoutMS: 1000,
		}})
		result <- err
	}()
	var created task.Task
	select {
	case created = <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not start")
	}
	cancelResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-cancel", Arguments: TaskArgs{TaskID: created.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, cancelResult); got.Task.TaskID != created.TaskID {
		t.Fatalf("task-cancel returned Task %q, want %q", got.Task.TaskID, created.TaskID)
	}
	select {
	case taskID := <-executor.cancelled:
		if taskID != created.TaskID {
			t.Fatalf("cancelled Task = %q, want %q", taskID, created.TaskID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("remote executor was not cancelled by task-cancel")
	}
	if err := <-result; err != nil {
		t.Fatalf("ping after explicit Task cancellation: %v", err)
	}
}

func TestMCPHandlerRequiresHubServices(t *testing.T) {
	if _, err := NewHandler(Config{}); err == nil {
		t.Fatal("nil Hub services were accepted")
	}
	if ProtocolVersion != "2026-07-28" {
		t.Fatalf("protocol version = %q", ProtocolVersion)
	}
	if got := fmt.Sprintf("%s", TaskURITemplate); got != "cloudping://tasks/{taskID}" {
		t.Fatalf("Task URI template = %q", got)
	}
}

func TestEventObjectsRejectsOversizedResult(t *testing.T) {
	payload := json.RawMessage("[" + strings.Repeat("1,", maxMeasurementBytes/2) + "1]")
	if _, err := eventObjects([]task.TaskEvent{{Payload: payload}}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized event result error = %v", err)
	}
}

func appendLongTaskEvents(t *testing.T, store task.Store, created task.Task, count int) {
	t.Helper()
	cell := created.Plan.Cells[0]
	for index := 0; index < count; index++ {
		sample, err := store.AllocateSampleSeq(context.Background(), created.TaskID, cell.CellKey)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.AppendEvent(context.Background(), task.TaskEvent{
			SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: 1,
			Category: task.CategoryProbe, Type: "probe.icmp.result.v1", ReceivedAt: time.Now().UTC(),
			Source: &created.Plan.Sources[0], Target: &created.Plan.Targets[0],
			Cell:      &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
			Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
			Outcome:   &task.Outcome{Status: "ok"},
			Payload:   json.RawMessage(fmt.Sprintf(`{"protocol_seq":%d,"rtt_ns":[1],"replies":[]}`, sample)),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestMCPLongTaskEventPages(t *testing.T) {
	server, store := newMCPTestServer(t, source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping"}}}, nil)
	created, err := task.NewTask("long-task", task.Owner{OwnerID: "subject:owner", Subject: "owner"}, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "mock-source"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: maxMeasurementEvents + 1,
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(context.Background(), created, "long-key", "hash"); err != nil {
		t.Fatal(err)
	}
	appendLongTaskEvents(t, store, created, maxMeasurementEvents+1)
	client := newMCPTestClient(t, server.URL, "owner")
	ctx := context.Background()
	firstResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{TaskID: created.TaskID, Limit: maxMeasurementEvents}})
	if err != nil {
		t.Fatal(err)
	}
	first := decodeMeasurement(t, firstResult)
	if len(first.Events) != maxMeasurementEvents || !first.HasMore || first.NextAfterStreamSeq == nil || *first.NextAfterStreamSeq != maxMeasurementEvents {
		t.Fatalf("first long Task page = events %d, more %v, cursor %v", len(first.Events), first.HasMore, first.NextAfterStreamSeq)
	}
	secondResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-get", Arguments: TaskArgs{
		TaskID: created.TaskID, AfterStreamSeq: *first.NextAfterStreamSeq, Limit: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	second := decodeMeasurement(t, secondResult)
	if len(second.Events) != 1 || second.HasMore || second.Events[0]["stream_seq"] != float64(maxMeasurementEvents+1) {
		t.Fatalf("second long Task page = %+v", second)
	}
	resource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: fmt.Sprintf("%s%s?after_stream_seq=%d&limit=1", TaskResourceURIPrefix, created.TaskID, maxMeasurementEvents)})
	if err != nil {
		t.Fatal(err)
	}
	var resourceMeasurement MeasurementResult
	if err := json.Unmarshal([]byte(resource.Contents[0].Text), &resourceMeasurement); err != nil {
		t.Fatal(err)
	}
	if len(resourceMeasurement.Events) != 1 || resourceMeasurement.Events[0]["stream_seq"] != float64(maxMeasurementEvents+1) {
		t.Fatalf("long Task resource page = %+v", resourceMeasurement)
	}
	cancelResult, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "task-cancel", Arguments: TaskArgs{TaskID: created.TaskID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeMeasurement(t, cancelResult); !got.HasMore || got.Task.Status != task.StatusCancelled {
		t.Fatalf("long Task cancel result = more %v, status %s", got.HasMore, got.Task.Status)
	}
}
