package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const maxBatchDNSResolvers = 4

// TaskDNSCmd keeps DNS wire transport separate from the Task event transport.
type TaskDNSCmd struct {
	Source       []string             `name:"source" help:"Source node name with DNS capability; repeat for multiple vantage points"`
	Transport    taskclient.Transport `name:"transport" enum:"auto,webrtc,ndjson" default:"auto" help:"Event transport: WebRTC first with NDJSON fallback, or a forced transport"`
	Interval     time.Duration        `name:"interval" short:"i" default:"1s" help:"Interval between DNS query rounds"`
	Timeout      time.Duration        `name:"timeout" short:"W" default:"3s" help:"Per-query timeout (10ms to 10s)"`
	Count        int                  `name:"count" short:"c" default:"1" help:"Number of queries per source, name and resolver (1 to 1000)"`
	QueryType    string               `name:"query-type" enum:"a,aaaa,cname,mx,ns,ptr,txt" default:"a" help:"DNS query type"`
	DNSTransport string               `name:"dns-transport" enum:"udp,tcp,tls,http/2,http/3" default:"udp" help:"DNS wire transport"`
	Resolver     []string             `name:"resolver" required:"" help:"DNS resolver address; repeat for multiple resolvers"`
	ServerName   []string             `name:"server-name" help:"Per-resolver TLS server name as resolver=name; repeat"`
	Targets      []string             `arg:"" name:"target" required:"" help:"Query names, or IP/reverse names with --query-type=ptr"`
}

func (cmd *TaskDNSCmd) probeFlags() probeFlags {
	return probeFlags{
		Source: append([]string(nil), cmd.Source...), Transport: cmd.Transport,
		Interval: cmd.Interval, Timeout: cmd.Timeout,
	}
}

func (cmd *TaskDNSCmd) applyProbeFlags(probe probeFlags) {
	cmd.Source = append([]string(nil), probe.Source...)
	cmd.Transport = probe.Transport
	cmd.Interval = probe.Interval
	cmd.Timeout = probe.Timeout
}

func (cmd *TaskDNSCmd) eventTransport() taskclient.Transport {
	probe := cmd.probeFlags()
	return probe.transport()
}

func (cmd *TaskDNSCmd) clampResolvers(maximum int) {
	if maximum < 1 || len(cmd.Resolver) <= maximum {
		return
	}
	kept := make(map[string]struct{}, maximum)
	for _, resolver := range cmd.Resolver[:maximum] {
		kept[strings.TrimSpace(resolver)] = struct{}{}
	}
	cmd.Resolver = append([]string(nil), cmd.Resolver[:maximum]...)
	serverNames := make([]string, 0, len(cmd.ServerName))
	for _, assignment := range cmd.ServerName {
		resolver, _, ok := strings.Cut(assignment, "=")
		if !ok {
			serverNames = append(serverNames, assignment)
			continue
		}
		if _, retain := kept[strings.TrimSpace(resolver)]; retain {
			serverNames = append(serverNames, assignment)
		}
	}
	cmd.ServerName = serverNames
}

func selectDNSSources(ctx context.Context, client TaskAPIClient, requested []string) ([]task.SourceSpec, error) {
	items, err := client.Sources(ctx)
	if err != nil {
		return nil, err
	}
	capable := make(map[string]struct{})
	for _, item := range items {
		if hasSourceCapability(item, "dns") {
			capable[item.NodeName] = struct{}{}
		}
	}
	if len(capable) == 0 {
		return nil, fmt.Errorf("no sources with dns capability are available")
	}
	if len(requested) == 0 {
		if len(capable) > 1 {
			return nil, fmt.Errorf("multiple sources with dns capability are available; select one or more with --source (see globalping cli sources ls)")
		}
		for name := range capable {
			return []task.SourceSpec{{NodeName: name}}, nil
		}
	}
	seen := make(map[string]struct{}, len(requested))
	result := make([]task.SourceSpec, 0, len(requested))
	for _, value := range requested {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("source cannot be empty")
		}
		if _, ok := capable[value]; !ok {
			return nil, fmt.Errorf("source %q is unavailable or lacks dns capability", value)
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, task.SourceSpec{NodeName: value})
	}
	return result, nil
}

func validDNSQueryType(value string) bool {
	switch value {
	case task.DNSQueryTypeA, task.DNSQueryTypeAAAA, task.DNSQueryTypeCNAME, task.DNSQueryTypeMX, task.DNSQueryTypeNS, task.DNSQueryTypePTR, task.DNSQueryTypeTXT:
		return true
	default:
		return false
	}
}

func validDNSTransport(value string) bool {
	switch value {
	case task.DNSTransportUDP, task.DNSTransportTCP, task.DNSTransportTLS, task.DNSTransportHTTP2, task.DNSTransportHTTP3:
		return true
	default:
		return false
	}
}

func dnsServerNameAssignments(values []string) (map[string]string, error) {
	assignments := make(map[string]string, len(values))
	for _, value := range values {
		resolver, serverName, ok := strings.Cut(value, "=")
		resolver = strings.TrimSpace(resolver)
		serverName = strings.TrimSpace(serverName)
		if !ok || resolver == "" || serverName == "" {
			return nil, fmt.Errorf("server-name must use resolver=name")
		}
		if _, duplicate := assignments[resolver]; duplicate {
			return nil, fmt.Errorf("duplicate server-name for resolver %q", resolver)
		}
		assignments[resolver] = serverName
	}
	return assignments, nil
}

func (cmd *TaskDNSCmd) spec(ctx context.Context, client TaskAPIClient) (task.Spec, error) {
	if cmd.Count < 1 || cmd.Count > 1000 {
		return task.Spec{}, fmt.Errorf("count must be between 1 and 1000; DNS does not support continuous tasks")
	}
	if len(cmd.Targets) == 0 {
		return task.Spec{}, fmt.Errorf("at least one query name is required")
	}
	targets := make([]task.TargetSpec, 0, len(cmd.Targets))
	for _, input := range cmd.Targets {
		input = strings.TrimSpace(input)
		if input == "" {
			return task.Spec{}, fmt.Errorf("query name cannot be empty")
		}
		targets = append(targets, task.TargetSpec{Kind: string(task.KindDNS), Input: input})
	}
	queryType := strings.ToLower(strings.TrimSpace(cmd.QueryType))
	if queryType == "" {
		queryType = task.DNSQueryTypeA
	}
	if !validDNSQueryType(queryType) {
		return task.Spec{}, fmt.Errorf("query-type must be a, aaaa, cname, mx, ns, ptr or txt")
	}
	dnsTransport := strings.ToLower(strings.TrimSpace(cmd.DNSTransport))
	if dnsTransport == "" {
		dnsTransport = task.DNSTransportUDP
	}
	if !validDNSTransport(dnsTransport) {
		return task.Spec{}, fmt.Errorf("dns-transport must be udp, tcp, tls, http/2 or http/3")
	}
	if len(cmd.Resolver) == 0 {
		return task.Spec{}, fmt.Errorf("at least one resolver is required")
	}
	assignments, err := dnsServerNameAssignments(cmd.ServerName)
	if err != nil {
		return task.Spec{}, err
	}
	if len(assignments) > 0 && dnsTransport != task.DNSTransportTLS && dnsTransport != task.DNSTransportHTTP2 && dnsTransport != task.DNSTransportHTTP3 {
		return task.Spec{}, fmt.Errorf("server-name requires dns-transport tls, http/2 or http/3")
	}
	resolvers := make([]task.DNSResolverSpec, 0, len(cmd.Resolver))
	usedAssignments := make(map[string]struct{}, len(assignments))
	for _, address := range cmd.Resolver {
		address = strings.TrimSpace(address)
		if address == "" {
			return task.Spec{}, fmt.Errorf("resolver cannot be empty")
		}
		serverName := assignments[address]
		if serverName != "" {
			usedAssignments[address] = struct{}{}
		}
		resolvers = append(resolvers, task.DNSResolverSpec{Address: address, ServerName: serverName})
	}
	for resolver := range assignments {
		if _, ok := usedAssignments[resolver]; !ok {
			return task.Spec{}, fmt.Errorf("server-name references unknown resolver %q", resolver)
		}
	}
	intervalValue := cmd.Interval
	if intervalValue == 0 {
		intervalValue = time.Second
	}
	interval, err := milliseconds("interval", intervalValue)
	if err != nil {
		return task.Spec{}, err
	}
	timeoutValue := cmd.Timeout
	if timeoutValue == 0 {
		timeoutValue = 3 * time.Second
	}
	timeout, err := milliseconds("timeout", timeoutValue)
	if err != nil {
		return task.Spec{}, err
	}
	if timeout < task.MinDNSPacketTimeoutMS || timeout > task.MaxDNSPacketTimeoutMS {
		return task.Spec{}, fmt.Errorf("timeout must be between 10ms and 10s for DNS")
	}
	sources, err := selectDNSSources(ctx, client, cmd.Source)
	if err != nil {
		return task.Spec{}, err
	}
	return task.Spec{
		Sources: sources, Targets: targets, Count: cmd.Count, IntervalMS: interval, PacketTimeoutMS: timeout,
		DNS: &task.DNSSpec{Resolvers: resolvers, QueryType: queryType, Transport: dnsTransport},
	}, nil
}

func (cmd *TaskDNSCmd) Run(root *TaskCLICmd, sharedCtx *pkgutils.GlobalSharedContext, kongCtx *kong.Context) error {
	out := commandOutput(kongCtx)
	ui := &cliUI{out: out}
	ui.banner(sharedCtx.BuildVersion)
	return runWithSignals(func(ctx context.Context) error {
		client, err := root.newClientWithContext(ctx, out)
		if err != nil {
			return err
		}
		return root.withDynamicSourceProgress(ctx, cmd.probeFlags(), func(probe probeFlags) error {
			updated := *cmd
			updated.applyProbeFlags(probe)
			return updated.runWithClientUI(ctx, client, out, ui)
		}, ui)
	})
}

func (cmd *TaskDNSCmd) RunWithClient(ctx context.Context, client TaskAPIClient, out io.Writer) error {
	return cmd.runWithClientUI(ctx, client, out, nil)
}

func (cmd *TaskDNSCmd) runWithClientUI(ctx context.Context, client TaskAPIClient, out io.Writer, ui *cliUI) error {
	spec, err := cmd.spec(ctx, client)
	if err != nil {
		return err
	}
	return runMeasurementWithUI(ctx, client, task.KindDNS, spec, cmd.eventTransport(), func(created task.Task) measurementRenderer {
		return newDNSRenderer(out, created)
	}, ui)
}
