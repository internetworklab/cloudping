package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func TestDNSTaskRealAgentAcceptance(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	primary := startDNSE2EResolver(t, false)
	secondary := startDNSE2EResolver(t, true)
	environment, runner := newDNSE2EEnvironment(t, ctx)

	t.Run("HTTP multi-round multi-resolver replay and keyframe", func(t *testing.T) {
		assertDNSE2ECapability(t, ctx, environment)
		created := createDNSE2ETask(t, ctx, environment, dnsE2ESpec("a.test", task.DNSQueryTypeA, []string{primary.address, secondary.address}, 2, 1, 250), "dns-e2e-http")
		if created.Kind != task.KindDNS || created.Spec.DNS == nil || len(created.Spec.DNS.Resolvers) != 2 ||
			created.Spec.DNS.Resolvers[0].Address != primary.address || created.Spec.DNS.Resolvers[1].Address != secondary.address ||
			created.Spec.DNS.QueryType != task.DNSQueryTypeA || created.Spec.DNS.Transport != task.DNSTransportUDP ||
			len(created.Spec.Targets) != 1 || created.Spec.Targets[0].Kind != string(task.KindDNS) || len(created.Plan.Targets) != 2 ||
			len(created.Plan.Cells) != 2 || created.Plan.Effective.Count != 2 || created.Plan.Effective.IntervalMS != 1 || created.Plan.Effective.PacketTimeoutMS != 250 {
			t.Fatalf("expanded DNS Task = %+v", created)
		}
		for index, target := range created.Plan.Targets {
			wantResolver := []string{primary.address, secondary.address}[index]
			if target.Kind != string(task.KindDNS) || target.Input != "a.test" || target.DNS == nil || target.DNS.Resolver != wantResolver ||
				target.DNS.QueryType != task.DNSQueryTypeA || target.DNS.Transport != task.DNSTransportUDP {
				t.Fatalf("expanded DNS target %d = %+v", index, target)
			}
		}
		stored := waitDNSE2ETask(t, ctx, environment, created.TaskID, func(current task.Task) bool { return current.Status.Terminal() })
		if stored.Status != task.StatusCompleted || stored.StatusReason != nil {
			t.Fatalf("multi-resolver DNS Task = %+v", stored)
		}
		persisted := readDNSE2EEvents(t, ctx, environment, stored)
		probes := dnsE2EProbeEvents(persisted)
		if len(probes) != 4 {
			t.Fatalf("multi-round DNS probes = %d, want 4: %+v", len(probes), probes)
		}
		byCell := make(map[string][]task.TaskEvent)
		for _, event := range probes {
			if event.Cell == nil {
				t.Fatalf("DNS probe has no cell: %+v", event)
			}
			byCell[event.Cell.CellKey] = append(byCell[event.Cell.CellKey], event)
		}
		operationIDs := make(map[string]struct{}, len(probes))
		for _, cell := range created.Plan.Cells {
			events := byCell[cell.CellKey]
			if len(events) != 2 {
				t.Fatalf("DNS cell %s has %d results: %+v", cell.CellKey, len(events), events)
			}
			target := created.Plan.Targets[0]
			for _, candidate := range created.Plan.Targets {
				if candidate.TargetID == cell.TargetID {
					target = candidate
				}
			}
			for index, event := range events {
				if event.Cell.SampleSeq != int64(index+1) {
					t.Fatalf("DNS sample sequence = %+v", events)
				}
				outcome, rcode := "ok", "NOERROR"
				answers := []string{"192.0.2.10", "192.0.2.11"}
				if target.DNS.Resolver == secondary.address {
					outcome, rcode, answers = "nxdomain", "NXDOMAIN", []string{}
				}
				assertDNSE2EResult(t, event, "a.test", task.DNSQueryTypeA, target.DNS.Resolver, rcode, outcome, answers)
				if outcome == "nxdomain" && event.Error != nil {
					t.Fatalf("NXDOMAIN unexpectedly has an execution error: %+v", event.Error)
				}
				operationIDs[event.Operation.OperationID] = struct{}{}
			}
		}
		requests := runner.requestsFor("a.test")
		if len(requests) != 4 {
			t.Fatalf("DNS backhaul requests = %d, want 4: %+v", len(requests), requests)
		}
		for _, request := range requests {
			if request.protocol != string(pinger.L7ProtoDNS) || !slices.Equal(request.from, []string{dnsE2ESource}) || request.intervalMS != 1 ||
				request.packetTimeout != 250 || request.parameter.TimeoutMs == nil || *request.parameter.TimeoutMs != 250 ||
				request.parameter.QueryType != dnsprobe.DNSQueryTypeA || request.parameter.Transport == nil || *request.parameter.Transport != dnsprobe.TransportUDP {
				t.Fatalf("DNS backhaul request = %+v", request)
			}
			if _, ok := operationIDs[request.parameter.CorrelationID]; !ok {
				t.Fatalf("DNS correlation ID %q is absent from persisted operations %v", request.parameter.CorrelationID, operationIDs)
			}
		}
		if got := primary.count(dnsE2EQueryKey{name: "a.test.", queryType: dns.TypeA}); got != 2 {
			t.Fatalf("primary local resolver A queries = %d, want 2", got)
		}
		if got := secondary.count(dnsE2EQueryKey{name: "a.test.", queryType: dns.TypeA}); got != 2 {
			t.Fatalf("secondary local resolver A queries = %d, want 2", got)
		}
		assertDNSE2ENDJSONReplay(t, ctx, environment, stored, persisted, 2)
		assertDNSE2EWebRTCReplay(t, environment, stored, persisted, 2)
		assertDNSE2EKeyframe(t, ctx, environment, stored)
	})

	t.Run("CLI TXT WebRTC and PTR NDJSON", func(t *testing.T) {
		client := newTaskCLIClient(t, environment, nil)
		tests := []struct {
			name      string
			transport taskclient.Transport
			target    string
			queryType string
			answer    string
			queryKey  dnsE2EQueryKey
		}{
			{name: "TXT over WebRTC", transport: taskclient.TransportWebRTC, target: "txt.test", queryType: task.DNSQueryTypeTXT,
				answer: "\"alpha\" \"beta\"", queryKey: dnsE2EQueryKey{name: "txt.test.", queryType: dns.TypeTXT}},
			{name: "PTR over NDJSON", transport: taskclient.TransportNDJSON, target: "198.51.100.7", queryType: task.DNSQueryTypePTR,
				answer: "ptr.test.", queryKey: dnsE2EQueryKey{name: "7.100.51.198.in-addr.arpa.", queryType: dns.TypePTR}},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				command := &pkgcli.TaskDNSCmd{
					Source: []string{dnsE2ESource}, Transport: test.transport, Interval: time.Millisecond, Timeout: 250 * time.Millisecond,
					Count: 1, QueryType: test.queryType, DNSTransport: task.DNSTransportUDP, Resolver: []string{primary.address}, Targets: []string{test.target},
				}
				var output bytes.Buffer
				if err := command.RunWithClient(ctx, client, &output); err != nil {
					t.Fatal(err)
				}
				for _, expected := range []string{
					dnsE2ESource + ": query=" + test.target, "type=" + test.queryType, "resolver=" + primary.address,
					"transport=udp status=ok rcode=NOERROR", "answer=" + test.answer,
				} {
					if !strings.Contains(output.String(), expected) {
						t.Errorf("DNS CLI output missing %q:\n%s", expected, output.String())
					}
				}
				stored := findDNSE2ECLIStoredTask(t, ctx, environment, test.target)
				stored = waitDNSE2ETask(t, ctx, environment, stored.TaskID, func(current task.Task) bool { return current.Status.Terminal() })
				if stored.Status != task.StatusCompleted {
					t.Fatalf("CLI DNS Task = %+v", stored)
				}
				probes := dnsE2EProbeEvents(readDNSE2EEvents(t, ctx, environment, stored))
				if len(probes) != 1 {
					t.Fatalf("CLI DNS probes = %+v", probes)
				}
				assertDNSE2EResult(t, probes[0], test.target, test.queryType, primary.address, "NOERROR", "ok", []string{test.answer})
				if got := primary.count(test.queryKey); got != 1 {
					t.Fatalf("local resolver query count for %s = %d, want 1", test.target, got)
				}
			})
		}
	})

	t.Run("MCP with real JWT", func(t *testing.T) {
		ipRegistry := ipinfobackhaul.NewRegistry()
		t.Cleanup(ipRegistry.Shutdown)
		mcpHandler, err := mcpserver.NewHandler(mcpserver.Config{Tasks: environment.hub, IPInfo: ipRegistry, Version: "dns-e2e"})
		if err != nil {
			t.Fatal(err)
		}
		secretProvider := pkgauth.NewStaticSecretProvider([]byte("dns-e2e-local-static-test-key"))
		validator := pkgauth.NewStaticKeyJWTValidator(secretProvider, pkgauth.NewNullBlackListProvider(), false)
		issuer := pkgauth.NewStaticKeyJWTIssuer(secretProvider, "mcp-full-acceptance")
		mux := http.NewServeMux()
		mux.Handle("/api/mcp", pkghandler.WithJWTAuth(mcpHandler, validator, nil))
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		assertMCPAcceptanceUnauthorized(t, ctx, server.URL+"/api/mcp", "")
		session, _, err := connectMCPAcceptance(ctx, server.URL+"/api/mcp", issueMCPAcceptanceToken(t, issuer, "owner"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		tools, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		foundDNS := false
		for _, tool := range tools.Tools {
			if tool.Name == "dns" {
				foundDNS = true
			}
		}
		if !foundDNS {
			t.Fatalf("MCP DNS tool is not discoverable: %+v", tools.Tools)
		}
		response := callMCPAcceptanceTool(t, ctx, session, "dns", mcpserver.DNSArgs{
			Targets: []string{"mcp.test"}, From: []string{dnsE2ESource}, Resolvers: []task.DNSResolverSpec{{Address: primary.address}},
			QueryType: task.DNSQueryTypeA, Transport: task.DNSTransportUDP, Count: 1, IntervalMS: 1, PacketTimeoutMS: 250,
		})
		result := decodeMCPAcceptanceMeasurement(t, response)
		if result.Task.Kind != task.KindDNS || result.Task.Status != task.StatusCompleted || !result.Terminal || result.HasMore ||
			result.Task.Owner.OwnerID != "subject:owner" || result.Task.Client == nil || result.Task.Client.Name != "mcp" ||
			result.NextStreamSeq != result.Task.LastEventSeq+1 || int64(len(result.Events)) != result.Task.LastEventSeq {
			t.Fatalf("MCP DNS result = %+v", result)
		}
		probes := dnsE2EProbeEvents(result.Events)
		if len(probes) != 1 {
			t.Fatalf("MCP DNS probes = %+v", probes)
		}
		assertDNSE2EResult(t, probes[0], "mcp.test", task.DNSQueryTypeA, primary.address, "NOERROR", "ok", []string{"192.0.2.10", "192.0.2.11"})
		stored := waitDNSE2ETask(t, ctx, environment, result.Task.TaskID, func(current task.Task) bool { return current.Status.Terminal() })
		persisted := readDNSE2EEvents(t, ctx, environment, stored)
		for index := range persisted {
			if persisted[index].EventID != result.Events[index].EventID || persisted[index].StreamSeq != result.Events[index].StreamSeq {
				t.Fatalf("persisted/MCP DNS event mismatch = %+v / %+v", persisted[index], result.Events[index])
			}
		}
		if got := primary.count(dnsE2EQueryKey{name: "mcp.test.", queryType: dns.TypeA}); got != 1 {
			t.Fatalf("MCP local resolver queries = %d, want 1", got)
		}
	})

	t.Run("timeout completes and explicit cancellation reaches agent", func(t *testing.T) {
		createdTimeout := createDNSE2ETask(t, ctx, environment, dnsE2ESpec("timeout.test", task.DNSQueryTypeA, []string{primary.address}, 1, 1, 30), "dns-e2e-timeout")
		storedTimeout := waitDNSE2ETask(t, ctx, environment, createdTimeout.TaskID, func(current task.Task) bool { return current.Status.Terminal() })
		if storedTimeout.Status != task.StatusCompleted || storedTimeout.StatusReason != nil {
			t.Fatalf("timeout DNS Task failed instead of completing: %+v", storedTimeout)
		}
		timeoutProbes := dnsE2EProbeEvents(readDNSE2EEvents(t, ctx, environment, storedTimeout))
		if len(timeoutProbes) != 1 {
			t.Fatalf("timeout DNS probes = %+v", timeoutProbes)
		}
		assertDNSE2EResult(t, timeoutProbes[0], "timeout.test", task.DNSQueryTypeA, primary.address, "", "timeout", []string{})
		if timeoutProbes[0].Error == nil || timeoutProbes[0].Error.Code != "dns_reply_timeout" {
			t.Fatalf("timeout DNS error = %+v", timeoutProbes[0].Error)
		}
		if got := primary.count(dnsE2EQueryKey{name: "timeout.test.", queryType: dns.TypeA}); got != 1 {
			t.Fatalf("timeout local DNS queries = %d, want 1", got)
		}

		createdCancel := createDNSE2ETask(t, ctx, environment, dnsE2ESpec("cancel.test", task.DNSQueryTypeA, []string{primary.address}, 1000, 1000, 10000), "dns-e2e-cancel")
		cancelKey := dnsE2EQueryKey{name: "cancel.test.", queryType: dns.TypeA}
		if err := waitDNSE2EQuery(ctx, primary, cancelKey); err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, environment.server.URL+"/api/v1/tasks/"+createdCancel.TaskID+"/cancel", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Test-Subject", "owner")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("cancel DNS Task = %d", response.StatusCode)
		}
		var acknowledged task.Task
		if err := json.NewDecoder(response.Body).Decode(&acknowledged); err != nil {
			t.Fatal(err)
		}
		if acknowledged.Status != task.StatusCancelling && acknowledged.Status != task.StatusCancelled {
			t.Fatalf("DNS cancellation acknowledgement = %+v", acknowledged)
		}
		select {
		case <-runner.cancelled:
		case <-ctx.Done():
			t.Fatal("explicit DNS Task cancellation did not propagate through WebRTC to PingHandler")
		}
		storedCancel := waitDNSE2ETask(t, ctx, environment, createdCancel.TaskID, func(current task.Task) bool { return current.Status == task.StatusCancelled })
		if storedCancel.FinishedAt == nil {
			t.Fatalf("cancelled DNS Task = %+v", storedCancel)
		}
		if probes := dnsE2EProbeEvents(readDNSE2EEvents(t, ctx, environment, storedCancel)); len(probes) != 0 {
			t.Fatalf("cancelled in-flight DNS query produced a result: %+v", probes)
		}
		if got := len(runner.requestsFor("cancel.test")); got != 1 {
			t.Fatalf("cancelled DNS backhaul requests = %d, want 1", got)
		}
		if got := primary.count(cancelKey); got != 1 {
			t.Fatalf("cancelled local DNS queries = %d, want 1", got)
		}
	})
}
