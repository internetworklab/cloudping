package backhaul

import (
	"fmt"

	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	"github.com/internetworklab/cloudping/pkg/httpprobe"
	"github.com/internetworklab/cloudping/pkg/pinger"
)

// ProbeRequest is the versioned wire form of pinger.SimplePingRequest. In
// particular, TTL is a parsed expression rather than a serialized Go interface.
type ProbeRequest struct {
	From               []string                   `json:"from"`
	Targets            []string                   `json:"targets,omitempty"`
	IntervalMS         int                        `json:"interval_ms"`
	PacketTimeoutMS    int                        `json:"packet_timeout_ms"`
	PreferV4           *bool                      `json:"prefer_v4,omitempty"`
	PreferV6           *bool                      `json:"prefer_v6,omitempty"`
	TotalPackets       *int                       `json:"total_packets,omitempty"`
	Resolver           *string                    `json:"resolver,omitempty"`
	TTL                string                     `json:"ttl"`
	RandomPayloadSize  *int                       `json:"random_payload_size,omitempty"`
	ResolveTimeoutMS   *int                       `json:"resolve_timeout_ms,omitempty"`
	IPInfoProviderName *string                    `json:"ip_info_provider_name,omitempty"`
	L4PacketType       *pinger.L4PacketTypeOption `json:"l4_packet_type,omitempty"`
	L7PacketType       *pinger.L7PacketTypeOption `json:"l7_packet_type,omitempty"`
	DNSTargets         []dnsprobe.LookupParameter `json:"dns_targets,omitempty"`
	HTTPTargets        []httpprobe.HTTPProbe      `json:"http_targets,omitempty"`
	UDPDestinationPort *int                       `json:"udp_destination_port,omitempty"`
}

func NewProbeRequest(request pinger.SimplePingRequest) ProbeRequest {
	ttl := "64"
	if request.TTL != nil {
		ttl = request.TTL.String()
	}
	return ProbeRequest{
		From: append([]string(nil), request.From...), Targets: append([]string(nil), request.Targets...),
		IntervalMS: request.IntvMilliseconds, PacketTimeoutMS: request.PktTimeoutMilliseconds,
		PreferV4: request.PreferV4, PreferV6: request.PreferV6, TotalPackets: request.TotalPkts,
		Resolver: request.Resolver, TTL: ttl, RandomPayloadSize: request.RandomPayloadSize,
		ResolveTimeoutMS: request.ResolveTimeoutMilliseconds, IPInfoProviderName: request.IPInfoProviderName,
		L4PacketType: request.L4PacketType, L7PacketType: request.L7PacketType,
		DNSTargets:  append([]dnsprobe.LookupParameter(nil), request.DNSTargets...),
		HTTPTargets: append([]httpprobe.HTTPProbe(nil), request.HTTPTargets...), UDPDestinationPort: request.UDPDstPort,
	}
}

func (request ProbeRequest) SimplePingRequest() (*pinger.SimplePingRequest, error) {
	if len(request.From) != 1 || request.From[0] == "" {
		return nil, fmt.Errorf("probe request must name exactly one source")
	}
	if request.IntervalMS < 0 || request.PacketTimeoutMS < 0 {
		return nil, fmt.Errorf("probe timing cannot be negative")
	}
	if request.TotalPackets != nil && *request.TotalPackets < 1 {
		return nil, fmt.Errorf("probe count must be positive")
	}
	ttl, err := pinger.ParseTTL(request.TTL)
	if err != nil {
		return nil, fmt.Errorf("parse probe TTL: %w", err)
	}
	return &pinger.SimplePingRequest{
		From: append([]string(nil), request.From...), Targets: append([]string(nil), request.Targets...),
		IntvMilliseconds: request.IntervalMS, PktTimeoutMilliseconds: request.PacketTimeoutMS,
		PreferV4: request.PreferV4, PreferV6: request.PreferV6, TotalPkts: request.TotalPackets,
		Resolver: request.Resolver, TTL: ttl, RandomPayloadSize: request.RandomPayloadSize,
		ResolveTimeoutMilliseconds: request.ResolveTimeoutMS, IPInfoProviderName: request.IPInfoProviderName,
		L4PacketType: request.L4PacketType, L7PacketType: request.L7PacketType,
		DNSTargets:  append([]dnsprobe.LookupParameter(nil), request.DNSTargets...),
		HTTPTargets: append([]httpprobe.HTTPProbe(nil), request.HTTPTargets...), UDPDstPort: request.UDPDestinationPort,
	}, nil
}
