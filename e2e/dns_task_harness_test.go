package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
)

const (
	dnsE2ESource    = "agent-dns-e2e"
	dnsE2EEventType = "probe.dns.result.v1"
)

var dnsE2ECounterStore = pkgmyprom.NewCounterStore()

type dnsE2EQueryKey struct {
	name      string
	queryType uint16
}

type dnsE2EResolver struct {
	address  string
	mu       sync.Mutex
	counts   map[dnsE2EQueryKey]int
	observed chan dnsE2EQueryKey
}

func (resolver *dnsE2EResolver) count(key dnsE2EQueryKey) int {
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	return resolver.counts[key]
}

func writeDNSE2EResponse(t *testing.T, writer dns.ResponseWriter, request *dns.Msg, rcode uint16, answerTexts []string) {
	answers := make([]dns.RR, 0, len(answerTexts))
	for _, text := range answerTexts {
		answer, err := dns.New(text)
		if err != nil {
			t.Errorf("construct local DNS answer %q: %v", text, err)
			return
		}
		answers = append(answers, answer)
	}
	response := &dns.Msg{MsgHeader: request.MsgHeader, Question: request.Question, Answer: answers}
	response.Response = true
	response.Authoritative = true
	response.RecursionAvailable = true
	response.Rcode = rcode
	if err := response.Pack(); err != nil {
		t.Errorf("pack local DNS response: %v", err)
		return
	}
	if _, err := response.WriteTo(writer); err != nil {
		t.Errorf("write local DNS response: %v", err)
	}
}

// startDNSE2EResolver starts a real UDP DNS server on a loopback ephemeral
// port. The secondary resolver returns NXDOMAIN; the primary also has names
// which deliberately remain unanswered for timeout and cancellation tests.
func startDNSE2EResolver(t *testing.T, secondary bool) *dnsE2EResolver {
	t.Helper()
	resolver := &dnsE2EResolver{counts: make(map[dnsE2EQueryKey]int), observed: make(chan dnsE2EQueryKey, 64)}
	handler := dns.HandlerFunc(func(_ context.Context, writer dns.ResponseWriter, request *dns.Msg) {
		if len(request.Question) != 1 {
			t.Errorf("local DNS server received %d questions", len(request.Question))
			writeDNSE2EResponse(t, writer, request, dns.RcodeServerFailure, nil)
			return
		}
		question := request.Question[0]
		key := dnsE2EQueryKey{name: strings.ToLower(question.Header().Name), queryType: dns.RRToType(question)}
		resolver.mu.Lock()
		resolver.counts[key]++
		resolver.mu.Unlock()
		resolver.observed <- key

		if secondary {
			writeDNSE2EResponse(t, writer, request, dns.RcodeNameError, nil)
			return
		}
		if key.name == "timeout.test." || key.name == "cancel.test." {
			return
		}
		switch {
		case key.queryType == dns.TypeA:
			writeDNSE2EResponse(t, writer, request, dns.RcodeSuccess, []string{
				fmt.Sprintf("%s 60 IN A 192.0.2.10", key.name), fmt.Sprintf("%s 60 IN A 192.0.2.11", key.name),
			})
		case key.name == "txt.test." && key.queryType == dns.TypeTXT:
			writeDNSE2EResponse(t, writer, request, dns.RcodeSuccess, []string{"txt.test. 60 IN TXT \"alpha\" \"beta\""})
		case key.name == "7.100.51.198.in-addr.arpa." && key.queryType == dns.TypePTR:
			writeDNSE2EResponse(t, writer, request, dns.RcodeSuccess, []string{key.name + " 60 IN PTR ptr.test."})
		default:
			writeDNSE2EResponse(t, writer, request, dns.RcodeNameError, nil)
		}
	})

	packetConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for local DNS resolver: %v", err)
	}
	resolver.address = packetConn.LocalAddr().String()
	server := &dns.Server{Net: "udp", Handler: handler, PacketConn: packetConn, Addr: resolver.address}
	started := make(chan struct{})
	server.NotifyStartedFunc = func(context.Context) { close(started) }
	serveError := make(chan error, 1)
	go func() { serveError <- server.ListenAndServe() }()
	select {
	case <-started:
	case err := <-serveError:
		t.Fatalf("start local DNS resolver: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("local DNS resolver did not start")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		server.Shutdown(ctx)
		select {
		case err := <-serveError:
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Errorf("local DNS resolver stopped with error: %v", err)
			}
		case <-ctx.Done():
			t.Errorf("local DNS resolver did not stop: %v", ctx.Err())
		}
	})
	return resolver
}

func waitDNSE2EQuery(ctx context.Context, resolver *dnsE2EResolver, want dnsE2EQueryKey) error {
	for {
		select {
		case key := <-resolver.observed:
			if key == want {
				return nil
			}
		case <-ctx.Done():
			return fmt.Errorf("wait for local DNS query %+v: %w", want, ctx.Err())
		}
	}
}

type dnsE2ERequest struct {
	from          []string
	protocol      string
	intervalMS    int
	packetTimeout int
	parameter     dnsprobe.LookupParameter
}

// dnsE2ERunner observes the production PingHandler without replacing its DNS
// implementation or manufacturing any probe events.
type dnsE2ERunner struct {
	handler    *pkghandler.PingHandler
	mu         sync.Mutex
	requests   []dnsE2ERequest
	cancelOnce sync.Once
	cancelled  chan struct{}
}

func (runner *dnsE2ERunner) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	recorded := dnsE2ERequest{}
	if request != nil {
		recorded.from = append([]string(nil), request.From...)
		recorded.intervalMS = request.IntvMilliseconds
		recorded.packetTimeout = request.PktTimeoutMilliseconds
		if request.L7PacketType != nil {
			recorded.protocol = string(*request.L7PacketType)
		}
		if len(request.DNSTargets) == 1 {
			recorded.parameter = request.DNSTargets[0]
		}
	}
	runner.mu.Lock()
	runner.requests = append(runner.requests, recorded)
	runner.mu.Unlock()
	if recorded.parameter.Target == "cancel.test" {
		context.AfterFunc(ctx, func() { runner.cancelOnce.Do(func() { close(runner.cancelled) }) })
	}
	return runner.handler.Probe(ctx, request)
}

func (runner *dnsE2ERunner) requestsFor(target string) []dnsE2ERequest {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	var result []dnsE2ERequest
	for _, request := range runner.requests {
		if request.parameter.Target == target {
			result = append(result, request)
		}
	}
	return result
}

func newDNSE2EEnvironment(t *testing.T, ctx context.Context) (*testEnvironment, *dnsE2ERunner) {
	t.Helper()
	_, loopback, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	runner := &dnsE2ERunner{
		handler: &pkghandler.PingHandler{RespondRange: []net.IPNet{*loopback}, CounterStore: dnsE2ECounterStore}, cancelled: make(chan struct{}),
	}
	config := backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}
	agent, offer, err := backhaul.NewAgent(ctx, config, dnsE2ESource, runner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	peer, answer, err := backhaul.NewHub(config).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, agent, peer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, peer, agent.AddCandidate) }()
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registry.OpenConnection(dnsE2ESource)
	if err := registry.Register(dnsE2ESource, nodereg.RegisterPayload{NodeName: dnsE2ESource}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes(dnsE2ESource, &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: dnsE2ESource, nodereg.AttributeKeyDNSProbeCapability: "true",
		nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul(dnsE2ESource, peer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.CloseConnection(dnsE2ESource) })
	return newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry}), runner
}

func dnsE2ESpec(target, queryType string, resolvers []string, count, intervalMS, timeoutMS int) task.Spec {
	resolverSpecs := make([]task.DNSResolverSpec, 0, len(resolvers))
	for _, address := range resolvers {
		resolverSpecs = append(resolverSpecs, task.DNSResolverSpec{Address: address})
	}
	return task.Spec{
		Sources: []task.SourceSpec{{NodeName: dnsE2ESource}}, Targets: []task.TargetSpec{{Kind: string(task.KindDNS), Input: target}},
		Count: count, IntervalMS: intervalMS, PacketTimeoutMS: timeoutMS,
		DNS: &task.DNSSpec{Resolvers: resolverSpecs, QueryType: queryType, Transport: task.DNSTransportUDP},
	}
}

func createDNSE2ETask(t *testing.T, ctx context.Context, environment *testEnvironment, spec task.Spec, clientName string) task.Task {
	t.Helper()
	body, err := json.Marshal(taskapi.CreateTaskRequest{Kind: task.KindDNS, Spec: spec, Client: &task.Client{Name: clientName}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, environment.server.URL+"/api/v1/tasks", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", fmt.Sprintf("dns-e2e-%d", time.Now().UnixNano()))
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("create DNS Task = %d: %+v", response.StatusCode, problem)
	}
	var created task.Task
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	return created
}

func waitDNSE2ETask(t *testing.T, ctx context.Context, environment *testEnvironment, taskID string, ready func(task.Task) bool) task.Task {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		stored, err := environment.store.GetTask(ctx, taskID, "subject:owner")
		if err != nil {
			t.Fatal(err)
		}
		if ready(stored) {
			return stored
		}
		select {
		case <-ctx.Done():
			t.Fatalf("DNS Task %s did not reach the expected state: %+v; %v", taskID, stored, ctx.Err())
		case <-ticker.C:
		}
	}
}

func readDNSE2EEvents(t *testing.T, ctx context.Context, environment *testEnvironment, stored task.Task) []task.TaskEvent {
	t.Helper()
	page, err := environment.store.ReadEvents(ctx, task.EventQuery{TaskID: stored.TaskID, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(page.Items)) != stored.LastEventSeq {
		t.Fatalf("DNS Task events = %d, watermark = %d", len(page.Items), stored.LastEventSeq)
	}
	for index, event := range page.Items {
		if event.StreamSeq != int64(index+1) || event.EventID != task.EventID(stored.TaskID, int64(index+1)) {
			t.Fatalf("DNS event log is not contiguous at %d: %+v", index, event)
		}
	}
	return page.Items
}

func dnsE2EProbeEvents(events []task.TaskEvent) []task.TaskEvent {
	result := make([]task.TaskEvent, 0, len(events))
	for _, event := range events {
		if event.Category == task.CategoryProbe {
			result = append(result, event)
		}
	}
	return result
}

func assertDNSE2EResult(t *testing.T, event task.TaskEvent, query, queryType, resolver, rcode, outcome string, answers []string) task.DNSResultPayload {
	t.Helper()
	if event.Type != dnsE2EEventType || !event.MatrixEligible || event.Source == nil || event.Source.NodeName != dnsE2ESource ||
		event.Target == nil || event.Target.DNS == nil || event.Cell == nil || event.Operation == nil || !event.Operation.Final || event.Outcome == nil {
		t.Fatalf("invalid DNS Task event: %+v", event)
	}
	var payload task.DNSResultPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Query != query || payload.QueryType != queryType || payload.Resolver != resolver || payload.Transport != task.DNSTransportUDP ||
		payload.Rcode != rcode || !slices.Equal(payload.Answers, answers) || payload.AnswersTruncated || payload.ElapsedNS <= 0 || payload.StartedAt.IsZero() {
		t.Fatalf("DNS result payload = %+v, want query=%s type=%s resolver=%s rcode=%s answers=%q", payload, query, queryType, resolver, rcode, answers)
	}
	if event.Outcome.Status != outcome || event.Outcome.RTTMS == nil || *event.Outcome.RTTMS <= 0 ||
		*event.Outcome.RTTMS != float64(payload.ElapsedNS)/1e6 {
		t.Fatalf("DNS outcome = %+v, elapsed_ns = %d, want %s", event.Outcome, payload.ElapsedNS, outcome)
	}
	if event.Target.DNS.Resolver != resolver || event.Target.DNS.QueryType != queryType || event.Target.DNS.Transport != task.DNSTransportUDP {
		t.Fatalf("DNS event target metadata = %+v", event.Target.DNS)
	}
	return payload
}

func findDNSE2ECLIStoredTask(t *testing.T, ctx context.Context, environment *testEnvironment, target string) task.Task {
	t.Helper()
	page, err := environment.store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range page.Items {
		if stored.Kind == task.KindDNS && stored.Client != nil && stored.Client.Name == "cli" &&
			len(stored.Spec.Targets) == 1 && stored.Spec.Targets[0].Input == target {
			return stored
		}
	}
	t.Fatalf("persisted CLI DNS Task for %s not found: %+v", target, page.Items)
	return task.Task{}
}
