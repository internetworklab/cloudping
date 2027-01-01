package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/enrichment"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/ipinfoprovider"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	mcpAcceptanceProviderName  = "mcp-acceptance-dynamic"
	mcpAcceptanceLongTaskCount = 513
)

type mcpAcceptanceMeasurement struct {
	Task               task.Task        `json:"task"`
	Events             []task.TaskEvent `json:"events"`
	NextStreamSeq      int64            `json:"next_stream_seq"`
	Terminal           bool             `json:"terminal"`
	HasMore            bool             `json:"has_more"`
	NextAfterStreamSeq *int64           `json:"next_after_stream_seq,omitempty"`
}

type mcpAcceptanceBearerTransport struct {
	token string
	mu    sync.Mutex
	codes []int
}

func (transport *mcpAcceptanceBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	if transport.token != "" {
		request.Header.Set("Authorization", "Bearer "+transport.token)
	}
	response, err := http.DefaultTransport.RoundTrip(request)
	if response != nil {
		transport.mu.Lock()
		transport.codes = append(transport.codes, response.StatusCode)
		transport.mu.Unlock()
	}
	return response, err
}

func (transport *mcpAcceptanceBearerTransport) statusCodes() []int {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return append([]int(nil), transport.codes...)
}

func connectMCPAcceptance(ctx context.Context, endpoint, token string) (*mcp.ClientSession, *mcpAcceptanceBearerTransport, error) {
	bearer := &mcpAcceptanceBearerTransport{token: token}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-full-acceptance", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: bearer},
	}, &mcp.ClientSessionOptions{ProtocolVersion: mcpserver.ProtocolVersion})
	return session, bearer, err
}

func assertMCPAcceptanceUnauthorized(t *testing.T, ctx context.Context, endpoint, token string) {
	t.Helper()
	session, bearer, err := connectMCPAcceptance(ctx, endpoint, token)
	if err == nil {
		_ = session.Close()
		t.Fatal("MCP connection without a valid JWT succeeded")
	}
	codes := bearer.statusCodes()
	if len(codes) == 0 {
		t.Fatalf("MCP invalid JWT connection returned no HTTP status: %v", err)
	}
	for _, code := range codes {
		if code != http.StatusUnauthorized {
			t.Fatalf("MCP invalid JWT HTTP statuses = %v, want only 401; error = %v", codes, err)
		}
	}
}

func issueMCPAcceptanceToken(t *testing.T, issuer *pkgauth.StaticKeyJWTIssuer, subject string) string {
	t.Helper()
	claims, err := pkgauth.NewMapClaims(&pkgauth.CustomClaimType{RegisteredClaims: jwt.RegisteredClaims{
		Issuer: "mcp-full-acceptance", Subject: subject, ID: subject + "-session",
		IssuedAt: jwt.NewNumericDate(time.Now().UTC()), ExpiresAt: jwt.NewNumericDate(time.Now().UTC().Add(10 * time.Minute)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := issuer.IssueToken(context.Background(), claims)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

type mcpAcceptanceIPInfoAdapter struct{ calls atomic.Int32 }

func (*mcpAcceptanceIPInfoAdapter) GetName() string { return mcpAcceptanceProviderName }

func (adapter *mcpAcceptanceIPInfoAdapter) GetIPInfo(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	adapter.calls.Add(1)
	suffix := strings.TrimPrefix(ip, "192.0.2.")
	city, country, countryCode := "Vienna", "Austria", "AT"
	return &ipinfo.BasicIPInfo{
		ASN: "AS645" + suffix, ISP: "Acceptance Net " + suffix, RDNS: []string{"provider-" + suffix + ".example"},
		Location: "Vienna, Austria", City: &city, Country: &country, ISO3166Alpha2: &countryCode,
	}, nil
}

func mcpAcceptanceProbeEvent(seq, ttl int, peer string, lastHop bool) pinger.PingEvent {
	now := time.Now().UTC()
	agentASN, agentISP, agentLocation := "AS-agent", "agent-supplied", "agent-supplied"
	entry := raw.ICMPTrackerEntry{Seq: seq, TTL: ttl, SentAt: now}
	if peer != "" {
		entry.RTTNanoSecs = []int64{int64(seq) * int64(time.Millisecond)}
		entry.ReceivedAt = []time.Time{now}
		entry.Raw = []raw.ICMPReceiveReply{{
			Peer: peer, PeerRDNS: []string{"agent-supplied.invalid"}, PeerASN: &agentASN, PeerISP: &agentISP, PeerLocation: &agentLocation,
			TTL: 54, Size: 64, LastHop: lastHop, ReceivedAt: now,
		}}
	}
	return pinger.PingEvent{Data: entry}
}

func assertMCPAcceptanceComplete(t *testing.T, result any) {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var encoded map[string]any
	if err := json.Unmarshal(data, &encoded); err != nil {
		t.Fatal(err)
	}
	if encoded["resultType"] != "complete" {
		t.Fatalf("MCP resultType = %v, want complete; result = %s", encoded["resultType"], data)
	}
}

func callMCPAcceptanceTool(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, arguments any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, result)
	return result
}

func decodeMCPAcceptanceMeasurement(t *testing.T, response *mcp.CallToolResult) mcpAcceptanceMeasurement {
	t.Helper()
	if response == nil || response.IsError {
		t.Fatalf("MCP measurement response = %+v", response)
	}
	data, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result mcpAcceptanceMeasurement
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode MCP measurement: %v; json = %s", err, data)
	}
	return result
}

type mcpAcceptanceIPQueryResult struct {
	IP      string `json:"ip"`
	Results []struct {
		Provider string              `json:"provider"`
		IP       string              `json:"ip"`
		Result   *ipinfo.BasicIPInfo `json:"result,omitempty"`
		Error    string              `json:"error,omitempty"`
	} `json:"results"`
}

func decodeMCPAcceptanceIPQuery(t *testing.T, response *mcp.CallToolResult) mcpAcceptanceIPQueryResult {
	t.Helper()
	if response == nil || response.IsError {
		t.Fatalf("MCP ip-query response = %+v", response)
	}
	data, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result mcpAcceptanceIPQueryResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func readMCPAcceptanceResource(t *testing.T, ctx context.Context, session *mcp.ClientSession, uri string, destination any) {
	t.Helper()
	resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, resource)
	if resource.CacheScope != "private" || resource.TTLMs != 0 || len(resource.Contents) != 1 {
		t.Fatalf("MCP resource metadata = %+v", resource)
	}
	contents := resource.Contents[0]
	if contents.URI != uri || contents.MIMEType != "application/json" {
		t.Fatalf("MCP resource contents = %+v", contents)
	}
	if err := json.Unmarshal([]byte(contents.Text), destination); err != nil {
		t.Fatalf("decode MCP resource %q: %v", uri, err)
	}
}

func assertMCPAcceptanceEnrichment(t *testing.T, events []task.TaskEvent, eventType string, wantProbes int) {
	t.Helper()
	probes := 0
	for _, event := range events {
		if event.Category != task.CategoryProbe {
			continue
		}
		probes++
		if event.Type != eventType {
			t.Errorf("probe event type = %q, want %q", event.Type, eventType)
		}
		if strings.Contains(string(event.Payload), "agent-supplied") {
			t.Errorf("agent-supplied enrichment escaped into event: %s", event.Payload)
		}
		var payload task.ProbePayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		for _, reply := range payload.Replies {
			suffix := strings.TrimPrefix(reply.Peer, "192.0.2.")
			if reply.RDNS != "provider-"+suffix+".example" || reply.ASN != "AS645"+suffix || reply.City != "Vienna" || reply.CountryCode != "AT" {
				t.Errorf("persisted enriched reply = %+v", reply)
			}
		}
	}
	if probes != wantProbes {
		t.Fatalf("probe event count = %d, want %d", probes, wantProbes)
	}
}

func createMCPAcceptanceLongTask(t *testing.T, ctx context.Context, endpoint, token string) task.Task {
	t.Helper()
	body, err := json.Marshal(taskapi.CreateTaskRequest{
		Kind: task.KindPing,
		Spec: task.Spec{
			Sources: []task.SourceSpec{{NodeName: "agent-mcp-acceptance"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.30"}},
			L4PacketType: "icmp", Count: mcpAcceptanceLongTaskCount, IntervalMS: 1, PacketTimeoutMS: 100,
		},
		Client: &task.Client{Name: "mcp-full-acceptance-long"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/api/v1/tasks", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "mcp-full-acceptance-long")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("create long Task HTTP status = %d, problem = %v", response.StatusCode, problem)
	}
	var created task.Task
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	return created
}

func waitMCPAcceptanceTerminal(t *testing.T, ctx context.Context, environment *testEnvironment, taskID string) task.Task {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		stored, err := environment.store.GetTask(waitCtx, taskID, "subject:owner")
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status.Terminal() {
			return stored
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("Task %s did not reach terminal state: %+v; %v", taskID, stored, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

type mcpAcceptanceCallOutcome struct {
	result *mcp.CallToolResult
	err    error
}

func TestMCPFullAcceptance(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	config := backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}
	ipConfig := ipinfobackhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}

	ipAdapter := &mcpAcceptanceIPInfoAdapter{}
	providerService := &ipinfoprovider.Service{Adapter: ipAdapter}
	provider, providerOffer, err := ipinfobackhaul.NewProvider(ctx, ipConfig, providerService)
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	ipPeer, providerAnswer, err := ipinfobackhaul.NewHub(ipConfig).Answer(ctx, *providerOffer)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.AcceptAnswer(*providerAnswer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, provider, ipPeer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, ipPeer, provider.AddCandidate) }()
	if err := provider.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ipPeer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	ipRegistry := ipinfobackhaul.NewRegistry()
	defer ipRegistry.Shutdown()
	if err := ipRegistry.Register("mcp-acceptance-provider", "mcp-acceptance-provider", mcpAcceptanceProviderName); err != nil {
		t.Fatal(err)
	}
	if err := ipRegistry.Attach("mcp-acceptance-provider", ipPeer); err != nil {
		t.Fatal(err)
	}
	providerAdapter, err := ipRegistry.GetAdapter(mcpAcceptanceProviderName)
	if err != nil {
		t.Fatal(err)
	}

	agentHub := backhaul.NewHub(config)
	agentHub.SetEventEnricher((&enrichment.Enricher{Provider: providerAdapter, Timeout: 2 * time.Second}).Enrich)
	var pingRequests, tracerouteRequests, cancellationRequests, longRequests atomic.Int32
	cancellationStarted := make(chan struct{})
	cancellationObserved := make(chan struct{})
	runner := backhaulRunnerFunc(func(probeCtx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		invalid := make(chan pinger.PingEvent)
		if request == nil || request.TotalPkts == nil || len(request.From) != 1 || request.From[0] != "agent-mcp-acceptance" || len(request.Targets) != 1 || request.TTL == nil {
			t.Errorf("MCP acceptance agent request = %+v", request)
			close(invalid)
			return invalid
		}
		if request.Targets[0] == "192.0.2.99" {
			if request.TTL.String() != "64" || *request.TotalPkts != 5 {
				t.Errorf("MCP cancellation agent request = %+v", request)
			}
			cancellationRequests.Add(1)
			close(cancellationStarted)
			output := make(chan pinger.PingEvent)
			go func() {
				<-probeCtx.Done()
				close(cancellationObserved)
				close(output)
			}()
			return output
		}
		if request.Targets[0] == "192.0.2.30" {
			if request.TTL.String() != "64" || *request.TotalPkts != mcpAcceptanceLongTaskCount {
				t.Errorf("MCP long Task agent request = %+v", request)
			}
			longRequests.Add(1)
			output := make(chan pinger.PingEvent)
			go func() {
				defer close(output)
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for sequence := 1; sequence <= mcpAcceptanceLongTaskCount; sequence++ {
					select {
					case <-probeCtx.Done():
						return
					case <-ticker.C:
					}
					select {
					case output <- mcpAcceptanceProbeEvent(sequence, 64, "", false):
					case <-probeCtx.Done():
						return
					}
				}
			}()
			return output
		}
		output := make(chan pinger.PingEvent, 2)
		switch {
		case request.Targets[0] == "192.0.2.10" && request.TTL.String() == "64" && *request.TotalPkts == 2:
			pingRequests.Add(1)
			output <- mcpAcceptanceProbeEvent(1, 64, "192.0.2.10", true)
			output <- mcpAcceptanceProbeEvent(2, 64, "192.0.2.10", true)
		case request.Targets[0] == "192.0.2.20" && request.TTL.String() == "auto(1)" && *request.TotalPkts == 2:
			tracerouteRequests.Add(1)
			output <- mcpAcceptanceProbeEvent(1, 1, "192.0.2.11", false)
			output <- mcpAcceptanceProbeEvent(2, 2, "192.0.2.12", true)
		default:
			t.Errorf("unexpected MCP acceptance agent request = %+v", request)
		}
		close(output)
		return output
	})
	agent, agentOffer, err := backhaul.NewAgent(ctx, config, "agent-mcp-acceptance", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	agentPeer, agentAnswer, err := agentHub.Answer(ctx, *agentOffer)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.AcceptAnswer(*agentAnswer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, agent, agentPeer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, agentPeer, agent.AddCandidate) }()
	if err := agentPeer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registry.OpenConnection("agent-mcp-acceptance")
	if err := registry.Register("agent-mcp-acceptance", nodereg.RegisterPayload{NodeName: "agent-mcp-acceptance"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes("agent-mcp-acceptance", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: "agent-mcp-acceptance", nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul("agent-mcp-acceptance", agentPeer); err != nil {
		t.Fatal(err)
	}
	defer registry.CloseConnection("agent-mcp-acceptance")
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry})

	mcpHandler, err := mcpserver.NewHandler(mcpserver.Config{Tasks: environment.hub, IPInfo: ipRegistry, Version: "full-acceptance"})
	if err != nil {
		t.Fatal(err)
	}
	secretProvider := pkgauth.NewStaticSecretProvider([]byte("mcp-full-acceptance-static-test-key"))
	validator := pkgauth.NewStaticKeyJWTValidator(secretProvider, pkgauth.NewNullBlackListProvider(), false)
	issuer := pkgauth.NewStaticKeyJWTIssuer(secretProvider, "mcp-full-acceptance")
	mux := http.NewServeMux()
	mux.Handle("/api/mcp", pkghandler.WithJWTAuth(mcpHandler, validator, nil))
	mux.Handle("/api/v1/", pkghandler.WithJWTAuth(http.StripPrefix("/api", environment.hub), validator, nil))
	server := httptest.NewServer(mux)
	defer server.Close()
	ownerToken := issueMCPAcceptanceToken(t, issuer, "owner")
	assertMCPAcceptanceUnauthorized(t, ctx, server.URL+"/api/mcp", "")
	wrongIssuer := pkgauth.NewStaticKeyJWTIssuer(pkgauth.NewStaticSecretProvider([]byte("mcp-full-acceptance-wrong-test-key")), "mcp-full-acceptance")
	assertMCPAcceptanceUnauthorized(t, ctx, server.URL+"/api/mcp", issueMCPAcceptanceToken(t, wrongIssuer, "owner"))
	session, _, err := connectMCPAcceptance(ctx, server.URL+"/api/mcp", ownerToken)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if initialized := session.InitializeResult(); initialized == nil || initialized.ProtocolVersion != mcpserver.ProtocolVersion {
		t.Fatalf("MCP negotiated protocol = %+v", initialized)
	} else if initialized.ServerInfo == nil || initialized.ServerInfo.Name != "cloudping-hub" {
		t.Fatalf("MCP server identity = %+v", initialized.ServerInfo)
	}
	discover, err := session.Discover(ctx, &mcp.DiscoverParams{})
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, discover)
	if !slices.Equal(discover.SupportedVersions, []string{mcpserver.ProtocolVersion}) || discover.CacheScope != "private" || discover.TTLMs != 0 {
		t.Fatalf("MCP server/discover = %+v", discover)
	}
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, tools)
	toolNames := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	slices.Sort(toolNames)
	if !slices.Equal(toolNames, []string{"dns", "ip-query", "ping", "task-cancel", "task-get", "traceroute"}) {
		t.Fatalf("MCP tools = %v", toolNames)
	}
	resources, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, resources)
	resourceURIs := make([]string, 0, len(resources.Resources))
	for _, resource := range resources.Resources {
		resourceURIs = append(resourceURIs, resource.URI)
	}
	slices.Sort(resourceURIs)
	if !slices.Equal(resourceURIs, []string{mcpserver.IPInfoProvidersURI, mcpserver.SourcesURI}) {
		t.Fatalf("MCP resources = %v", resourceURIs)
	}
	templates, err := session.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPAcceptanceComplete(t, templates)
	if len(templates.ResourceTemplates) != 1 || templates.ResourceTemplates[0].URITemplate != mcpserver.TaskPageURITemplate {
		t.Fatalf("MCP resource templates = %+v", templates.ResourceTemplates)
	}
	var sources source.Page
	readMCPAcceptanceResource(t, ctx, session, mcpserver.SourcesURI, &sources)
	if len(sources.Items) != 1 || sources.Items[0].NodeName != "agent-mcp-acceptance" || !slices.Contains(sources.Items[0].Capabilities, "ping") {
		t.Fatalf("MCP Source resource = %+v", sources.Items)
	}
	var providers struct {
		Items []string `json:"items"`
	}
	readMCPAcceptanceResource(t, ctx, session, mcpserver.IPInfoProvidersURI, &providers)
	if !slices.Equal(providers.Items, []string{mcpAcceptanceProviderName}) {
		t.Fatalf("MCP IPInfo providers = %v", providers.Items)
	}
	ipResponse := callMCPAcceptanceTool(t, ctx, session, "ip-query", mcpserver.IPQueryArgs{IP: "192.0.2.10", IPInfoProviders: []string{mcpAcceptanceProviderName}})
	ipResult := decodeMCPAcceptanceIPQuery(t, ipResponse)
	if ipResult.IP != "192.0.2.10" || len(ipResult.Results) != 1 || ipResult.Results[0].Provider != mcpAcceptanceProviderName ||
		ipResult.Results[0].Error != "" || ipResult.Results[0].Result == nil || ipResult.Results[0].Result.ASN != "AS64510" ||
		len(ipResult.Results[0].Result.RDNS) != 1 || ipResult.Results[0].Result.RDNS[0] != "provider-10.example" {
		t.Fatalf("MCP ip-query result = %+v", ipResult)
	}

	pingResponse := callMCPAcceptanceTool(t, ctx, session, "ping", mcpserver.PingArgs{
		Destinations: []string{"192.0.2.10"}, From: []string{"agent-mcp-acceptance"}, Count: 2, IntervalMS: 1, PacketTimeoutMS: 100,
	})
	ping := decodeMCPAcceptanceMeasurement(t, pingResponse)
	if ping.Task.Kind != task.KindPing || ping.Task.Status != task.StatusCompleted || !ping.Terminal ||
		ping.Task.Owner.OwnerID != "subject:owner" || ping.Task.Client == nil || ping.Task.Client.Name != "mcp" ||
		ping.NextStreamSeq != ping.Task.LastEventSeq+1 || int64(len(ping.Events)) != ping.Task.LastEventSeq {
		t.Fatalf("MCP acceptance Ping result = %+v", ping)
	}
	assertMCPAcceptanceEnrichment(t, ping.Events, "probe.icmp.result.v1", 2)
	stored, err := environment.store.GetTask(ctx, ping.Task.TaskID, "subject:owner")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != task.StatusCompleted || stored.LastEventSeq != ping.Task.LastEventSeq {
		t.Fatalf("persisted MCP Ping Task = %+v", stored)
	}
	persisted, err := environment.store.ReadEvents(ctx, task.EventQuery{TaskID: stored.TaskID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.Items) != len(ping.Events) {
		t.Fatalf("persisted events = %d, MCP returned = %d", len(persisted.Items), len(ping.Events))
	}
	for index := range ping.Events {
		if persisted.Items[index].EventID != ping.Events[index].EventID || persisted.Items[index].StreamSeq != int64(index+1) {
			t.Fatalf("persisted/MCP event mismatch = %+v / %+v", persisted.Items[index], ping.Events[index])
		}
	}
	assertMCPAcceptanceEnrichment(t, persisted.Items, "probe.icmp.result.v1", 2)

	gotPing := decodeMCPAcceptanceMeasurement(t, callMCPAcceptanceTool(t, ctx, session, "task-get", mcpserver.TaskArgs{TaskID: ping.Task.TaskID}))
	if gotPing.Task.TaskID != ping.Task.TaskID || gotPing.Task.Status != task.StatusCompleted || len(gotPing.Events) != len(ping.Events) {
		t.Fatalf("MCP task-get Ping = %+v", gotPing)
	}
	var taskResource mcpAcceptanceMeasurement
	readMCPAcceptanceResource(t, ctx, session, mcpserver.TaskResourceURIPrefix+ping.Task.TaskID, &taskResource)
	if taskResource.Task.TaskID != ping.Task.TaskID || len(taskResource.Events) != len(ping.Events) || taskResource.Events[0].EventID != ping.Events[0].EventID {
		t.Fatalf("MCP Task resource = %+v", taskResource)
	}

	traceResponse := callMCPAcceptanceTool(t, ctx, session, "traceroute", mcpserver.TracerouteArgs{
		IP: "192.0.2.20", From: []string{"agent-mcp-acceptance"}, Count: 1, FirstTTL: 1, MaxHops: 2, IntervalMS: 1, PacketTimeoutMS: 100,
	})
	trace := decodeMCPAcceptanceMeasurement(t, traceResponse)
	if trace.Task.Kind != task.KindTraceroute || trace.Task.Status != task.StatusCompleted || !trace.Terminal || trace.Task.Plan.Effective.MaxHops != 2 ||
		trace.NextStreamSeq != trace.Task.LastEventSeq+1 || int64(len(trace.Events)) != trace.Task.LastEventSeq {
		t.Fatalf("MCP traceroute result = %+v", trace)
	}
	assertMCPAcceptanceEnrichment(t, trace.Events, "probe.traceroute.hop.v1", 2)
	traceStored, err := environment.store.GetTask(ctx, trace.Task.TaskID, "subject:owner")
	if err != nil || traceStored.Status != task.StatusCompleted || traceStored.LastEventSeq != trace.Task.LastEventSeq {
		t.Fatalf("persisted MCP traceroute = %+v, %v", traceStored, err)
	}

	otherToken := issueMCPAcceptanceToken(t, issuer, "other")
	other, _, err := connectMCPAcceptance(ctx, server.URL+"/api/mcp", otherToken)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if foreign := callMCPAcceptanceTool(t, ctx, other, "task-get", mcpserver.TaskArgs{TaskID: ping.Task.TaskID}); !foreign.IsError {
		t.Fatalf("cross-owner task-get succeeded: %+v", foreign)
	}
	if foreign := callMCPAcceptanceTool(t, ctx, other, "task-cancel", mcpserver.TaskArgs{TaskID: ping.Task.TaskID}); !foreign.IsError {
		t.Fatalf("cross-owner task-cancel succeeded: %+v", foreign)
	}
	if _, err := other.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.TaskResourceURIPrefix + ping.Task.TaskID}); err == nil {
		t.Fatal("cross-owner Task resource read succeeded")
	}
	if _, err := environment.store.GetTask(ctx, ping.Task.TaskID, "subject:other"); err == nil {
		t.Fatal("cross-owner persisted Task read succeeded")
	}
	unchanged, err := environment.store.GetTask(ctx, ping.Task.TaskID, "subject:owner")
	if err != nil || unchanged.Status != task.StatusCompleted {
		t.Fatalf("cross-owner cancel changed Task = %+v, %v", unchanged, err)
	}

	pendingPing := make(chan mcpAcceptanceCallOutcome, 1)
	go func() {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: mcpserver.PingArgs{
			Destinations: []string{"192.0.2.99"}, From: []string{"agent-mcp-acceptance"}, Count: 5, IntervalMS: 1000, PacketTimeoutMS: 1000,
		}})
		pendingPing <- mcpAcceptanceCallOutcome{result: result, err: err}
	}()
	select {
	case <-cancellationStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking MCP Ping did not reach the probe agent")
	}
	ownerTasks, err := environment.store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner"})
	if err != nil {
		t.Fatal(err)
	}
	var cancellingTask task.Task
	for _, candidate := range ownerTasks.Items {
		if len(candidate.Spec.Targets) == 1 && candidate.Spec.Targets[0].Input == "192.0.2.99" {
			cancellingTask = candidate
		}
	}
	if cancellingTask.TaskID == "" {
		t.Fatalf("could not find running MCP cancellation Task: %+v", ownerTasks.Items)
	}
	cancelResponse := callMCPAcceptanceTool(t, ctx, session, "task-cancel", mcpserver.TaskArgs{TaskID: cancellingTask.TaskID})
	cancelAcknowledged := decodeMCPAcceptanceMeasurement(t, cancelResponse)
	if cancelAcknowledged.Task.TaskID != cancellingTask.TaskID ||
		(cancelAcknowledged.Task.Status != task.StatusCancelling && cancelAcknowledged.Task.Status != task.StatusCancelled) {
		t.Fatalf("MCP task-cancel acknowledgement = %+v", cancelAcknowledged)
	}
	select {
	case <-cancellationObserved:
	case <-time.After(5 * time.Second):
		t.Fatal("task-cancel did not propagate through the probe DataChannel")
	}
	var pendingOutcome mcpAcceptanceCallOutcome
	select {
	case pendingOutcome = <-pendingPing:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled MCP Ping did not finish")
	}
	if pendingOutcome.err != nil {
		t.Fatal(pendingOutcome.err)
	}
	assertMCPAcceptanceComplete(t, pendingOutcome.result)
	cancelledPing := decodeMCPAcceptanceMeasurement(t, pendingOutcome.result)
	if cancelledPing.Task.TaskID != cancellingTask.TaskID || cancelledPing.Task.Status != task.StatusCancelled || !cancelledPing.Terminal {
		t.Fatalf("cancelled MCP Ping result = %+v", cancelledPing)
	}
	cancelledStored := waitMCPAcceptanceTerminal(t, ctx, environment, cancellingTask.TaskID)
	if cancelledStored.Status != task.StatusCancelled {
		t.Fatalf("persisted cancelled Task = %+v", cancelledStored)
	}
	cancelledGet := decodeMCPAcceptanceMeasurement(t, callMCPAcceptanceTool(t, ctx, session, "task-get", mcpserver.TaskArgs{TaskID: cancellingTask.TaskID}))
	if cancelledGet.Task.Status != task.StatusCancelled || !cancelledGet.Terminal {
		t.Fatalf("task-get after cancellation = %+v", cancelledGet)
	}

	longCreated := createMCPAcceptanceLongTask(t, ctx, server.URL, ownerToken)
	longStored := waitMCPAcceptanceTerminal(t, ctx, environment, longCreated.TaskID)
	if longStored.Status != task.StatusCompleted || longStored.LastEventSeq != mcpAcceptanceLongTaskCount+2 {
		t.Fatalf("persisted long Task = status %s, watermark %d, want completed/%d", longStored.Status, longStored.LastEventSeq, mcpAcceptanceLongTaskCount+2)
	}
	firstPage := decodeMCPAcceptanceMeasurement(t, callMCPAcceptanceTool(t, ctx, session, "task-get", mcpserver.TaskArgs{
		TaskID: longCreated.TaskID, Limit: 512,
	}))
	if len(firstPage.Events) != 512 || !firstPage.HasMore || firstPage.NextAfterStreamSeq == nil || *firstPage.NextAfterStreamSeq != 512 ||
		!firstPage.Terminal || firstPage.Task.LastEventSeq != longStored.LastEventSeq {
		t.Fatalf("first long MCP page = events %d, more %v, cursor %v, Task %+v", len(firstPage.Events), firstPage.HasMore, firstPage.NextAfterStreamSeq, firstPage.Task)
	}
	secondPage := decodeMCPAcceptanceMeasurement(t, callMCPAcceptanceTool(t, ctx, session, "task-get", mcpserver.TaskArgs{
		TaskID: longCreated.TaskID, AfterStreamSeq: *firstPage.NextAfterStreamSeq, Limit: 512,
	}))
	wantRemaining := int(longStored.LastEventSeq - 512)
	if len(secondPage.Events) != wantRemaining || secondPage.HasMore || secondPage.NextAfterStreamSeq != nil ||
		secondPage.Events[0].StreamSeq != 513 || secondPage.Events[len(secondPage.Events)-1].StreamSeq != longStored.LastEventSeq {
		t.Fatalf("second long MCP page = events %d, more %v, cursor %v", len(secondPage.Events), secondPage.HasMore, secondPage.NextAfterStreamSeq)
	}
	var resourceSecondPage mcpAcceptanceMeasurement
	resourceURI := fmt.Sprintf("%s%s?after_stream_seq=%d&limit=512", mcpserver.TaskResourceURIPrefix, longCreated.TaskID, *firstPage.NextAfterStreamSeq)
	readMCPAcceptanceResource(t, ctx, session, resourceURI, &resourceSecondPage)
	if len(resourceSecondPage.Events) != len(secondPage.Events) || resourceSecondPage.Events[0].EventID != secondPage.Events[0].EventID {
		t.Fatalf("long Task resource page = %+v", resourceSecondPage)
	}
	allLongEvents := append(append([]task.TaskEvent(nil), firstPage.Events...), secondPage.Events...)
	for index, event := range allLongEvents {
		if event.StreamSeq != int64(index+1) || event.EventID != task.EventID(longCreated.TaskID, int64(index+1)) {
			t.Fatalf("long MCP event identity at %d = %+v", index, event)
		}
	}
	assertMCPAcceptanceEnrichment(t, allLongEvents, "probe.icmp.result.v1", mcpAcceptanceLongTaskCount)

	if pingRequests.Load() != 1 || tracerouteRequests.Load() != 1 || cancellationRequests.Load() != 1 || longRequests.Load() != 1 {
		t.Fatalf("agent DataChannel requests: ping=%d traceroute=%d cancellation=%d long=%d", pingRequests.Load(), tracerouteRequests.Load(), cancellationRequests.Load(), longRequests.Load())
	}
	if got := ipAdapter.calls.Load(); got != 5 {
		t.Fatalf("dynamic IPInfo provider calls = %d, want 5", got)
	}
}
