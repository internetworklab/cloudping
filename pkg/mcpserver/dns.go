package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxDNSCount = 5

// DNSArgs describes a bounded DNS measurement. The Task service performs the
// authoritative resolver and query normalization after Source selection.
type DNSArgs struct {
	Targets         []string               `json:"targets" jsonschema:"One to four query names. PTR also accepts IP addresses or reverse names."`
	From            []string               `json:"from,omitempty" jsonschema:"Source node names with the dns capability. Required when multiple DNS sources are visible; at most four."`
	Resolvers       []task.DNSResolverSpec `json:"resolvers" jsonschema:"One to four resolvers. UDP/TCP/DoT use IP, IP:port, or [IPv6]:port; DoH uses an HTTPS IP-literal URL. server_name is optional for DoT and DoH."`
	QueryType       string                 `json:"query_type,omitempty" jsonschema:"DNS query type: a, aaaa, cname, mx, ns, ptr, or txt. Defaults to a."`
	Transport       string                 `json:"transport,omitempty" jsonschema:"DNS transport: udp, tcp, tls, http/2, or http/3. Defaults to udp. Select http/2 or http/3 only for an explicit secure DNS request."`
	Count           int                    `json:"count,omitempty" jsonschema:"Queries per target and resolver, from 1 to 5. Defaults to 1."`
	IntervalMS      int                    `json:"interval_ms,omitempty" jsonschema:"Query interval in milliseconds, from 1 to 1000. Defaults to 1000."`
	PacketTimeoutMS int                    `json:"pkt_timeout_ms,omitempty" jsonschema:"Per-query timeout in milliseconds, from 10 to 10000. Defaults to 1000."`
}

func (s *server) dns(ctx context.Context, _ *mcp.CallToolRequest, args DNSArgs) (*mcp.CallToolResult, MeasurementResult, error) {
	spec, err := s.dnsSpec(ctx, args)
	if err != nil {
		return nil, MeasurementResult{}, err
	}
	result, err := s.runMeasurement(ctx, task.KindDNS, spec)
	return nil, result, err
}

func (s *server) dnsSpec(ctx context.Context, args DNSArgs) (task.Spec, error) {
	if len(args.Targets) == 0 || len(args.Targets) > maxTargets {
		return task.Spec{}, fmt.Errorf("targets must contain 1 to %d names", maxTargets)
	}
	if len(args.Resolvers) == 0 || len(args.Resolvers) > maxTargets {
		return task.Spec{}, fmt.Errorf("resolvers must contain 1 to %d entries", maxTargets)
	}
	if len(args.From) > maxSources {
		return task.Spec{}, fmt.Errorf("at most %d sources are allowed", maxSources)
	}
	count, err := boundedCount(args.Count, maxDNSCount)
	if err != nil {
		return task.Spec{}, err
	}
	intervalMS, err := boundedMilliseconds(args.IntervalMS, maxIntervalMS, "interval_ms")
	if err != nil {
		return task.Spec{}, err
	}
	packetTimeoutMS := args.PacketTimeoutMS
	if packetTimeoutMS == 0 {
		packetTimeoutMS = 1000
	}
	if packetTimeoutMS < task.MinDNSPacketTimeoutMS || packetTimeoutMS > task.MaxDNSPacketTimeoutMS {
		return task.Spec{}, fmt.Errorf("pkt_timeout_ms must be between %d and %d", task.MinDNSPacketTimeoutMS, task.MaxDNSPacketTimeoutMS)
	}

	queryType := strings.ToLower(strings.TrimSpace(args.QueryType))
	if queryType == "" {
		queryType = task.DNSQueryTypeA
	}
	switch queryType {
	case task.DNSQueryTypeA, task.DNSQueryTypeAAAA, task.DNSQueryTypeCNAME, task.DNSQueryTypeMX, task.DNSQueryTypeNS, task.DNSQueryTypePTR, task.DNSQueryTypeTXT:
	default:
		return task.Spec{}, fmt.Errorf("query_type must be a, aaaa, cname, mx, ns, ptr, or txt")
	}
	transport := strings.ToLower(strings.TrimSpace(args.Transport))
	if transport == "" {
		transport = task.DNSTransportUDP
	}
	switch transport {
	case task.DNSTransportUDP, task.DNSTransportTCP, task.DNSTransportTLS, task.DNSTransportHTTP2, task.DNSTransportHTTP3:
	default:
		return task.Spec{}, fmt.Errorf("transport must be udp, tcp, tls, http/2, or http/3")
	}

	sources, err := s.selectSources(ctx, args.From, string(task.KindDNS))
	if err != nil {
		return task.Spec{}, err
	}
	targets := make([]task.TargetSpec, 0, len(args.Targets))
	seenTargets := make(map[string]struct{}, len(args.Targets))
	for _, input := range args.Targets {
		input = strings.TrimSpace(input)
		if input == "" {
			return task.Spec{}, fmt.Errorf("targets cannot be empty")
		}
		if _, ok := seenTargets[input]; ok {
			continue
		}
		seenTargets[input] = struct{}{}
		targets = append(targets, task.TargetSpec{Kind: string(task.KindDNS), Input: input})
	}
	resolvers := make([]task.DNSResolverSpec, 0, len(args.Resolvers))
	seenResolvers := make(map[task.DNSResolverSpec]struct{}, len(args.Resolvers))
	for _, resolver := range args.Resolvers {
		resolver.Address = strings.TrimSpace(resolver.Address)
		resolver.ServerName = strings.TrimSpace(resolver.ServerName)
		if resolver.Address == "" {
			return task.Spec{}, fmt.Errorf("resolver address cannot be empty")
		}
		if _, ok := seenResolvers[resolver]; ok {
			continue
		}
		seenResolvers[resolver] = struct{}{}
		resolvers = append(resolvers, resolver)
	}
	if len(sources)*len(targets)*len(resolvers) > task.MaxTaskCells {
		return task.Spec{}, fmt.Errorf("Task plan exceeds %d cells after DNS target and resolver expansion", task.MaxTaskCells)
	}
	return task.Spec{
		Sources: sources, Targets: targets,
		DNS:   &task.DNSSpec{Resolvers: resolvers, QueryType: queryType, Transport: transport},
		Count: count, IntervalMS: intervalMS, PacketTimeoutMS: packetTimeoutMS,
	}, nil
}
