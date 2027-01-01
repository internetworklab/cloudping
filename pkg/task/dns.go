package task

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"

	"codeberg.org/miekg/dns/dnsutil"
)

const (
	DNSQueryTypeA         = "a"
	DNSQueryTypeAAAA      = "aaaa"
	DNSQueryTypeCNAME     = "cname"
	DNSQueryTypeMX        = "mx"
	DNSQueryTypeNS        = "ns"
	DNSQueryTypePTR       = "ptr"
	DNSQueryTypeTXT       = "txt"
	DNSTransportUDP       = "udp"
	DNSTransportTCP       = "tcp"
	DNSTransportTLS       = "tls"
	DNSTransportHTTP2     = "http/2"
	DNSTransportHTTP3     = "http/3"
	MinDNSPacketTimeoutMS = 10
	MaxDNSPacketTimeoutMS = 10000
)

// DNSResolverSpec identifies the server used for DNS queries.
type DNSResolverSpec struct {
	Address    string `json:"address" bson:"address"`
	ServerName string `json:"server_name,omitempty" bson:"server_name,omitempty"`
}

// DNSSpec is the DNS-specific portion of a Task specification.
type DNSSpec struct {
	Resolvers []DNSResolverSpec `json:"resolvers" bson:"resolvers"`
	QueryType string            `json:"query_type,omitempty" bson:"query_type,omitempty"`
	Transport string            `json:"transport,omitempty" bson:"transport,omitempty"`
}

// DNSTarget is the normalized, expanded DNS identity of a planned target.
type DNSTarget struct {
	Resolver   string `json:"resolver" bson:"resolver"`
	QueryType  string `json:"query_type" bson:"query_type"`
	Transport  string `json:"transport" bson:"transport"`
	ServerName string `json:"server_name,omitempty" bson:"server_name,omitempty"`
}

func normalizeDNSSpec(spec Spec) (Spec, error) {
	if spec.L4PacketType != "" || spec.PreferV4 || spec.PreferV6 {
		return Spec{}, invalid("spec", "l4_packet_type, prefer_v4 and prefer_v6 are not valid for DNS tasks")
	}
	if spec.DNS == nil {
		return Spec{}, invalid("spec.dns", "is required for DNS tasks")
	}
	dnsSpec := *spec.DNS
	dnsSpec.Resolvers = append([]DNSResolverSpec(nil), spec.DNS.Resolvers...)
	if len(dnsSpec.Resolvers) == 0 {
		return Spec{}, invalid("spec.dns.resolvers", "at least one resolver is required")
	}
	dnsSpec.QueryType = strings.ToLower(strings.TrimSpace(dnsSpec.QueryType))
	if dnsSpec.QueryType == "" {
		dnsSpec.QueryType = DNSQueryTypeA
	}
	if !oneOf(dnsSpec.QueryType, DNSQueryTypeA, DNSQueryTypeAAAA, DNSQueryTypeCNAME, DNSQueryTypeMX, DNSQueryTypeNS, DNSQueryTypePTR, DNSQueryTypeTXT) {
		return Spec{}, invalid("spec.dns.query_type", "must be a, aaaa, cname, mx, ns, ptr or txt")
	}
	dnsSpec.Transport = strings.ToLower(strings.TrimSpace(dnsSpec.Transport))
	if dnsSpec.Transport == "" {
		dnsSpec.Transport = DNSTransportUDP
	}
	if !oneOf(dnsSpec.Transport, DNSTransportUDP, DNSTransportTCP, DNSTransportTLS, DNSTransportHTTP2, DNSTransportHTTP3) {
		return Spec{}, invalid("spec.dns.transport", "must be udp, tcp, tls, http/2 or http/3")
	}
	for i, resolver := range dnsSpec.Resolvers {
		address, serverName, err := normalizeDNSResolver(resolver, dnsSpec.Transport)
		if err != nil {
			return Spec{}, invalid(fmt.Sprintf("spec.dns.resolvers[%d]", i), err.Error())
		}
		dnsSpec.Resolvers[i].Address = address
		dnsSpec.Resolvers[i].ServerName = serverName
	}
	spec.DNS = &dnsSpec
	return spec, nil
}

func normalizeDNSQuery(input TargetSpec, queryType string) (string, error) {
	if !strings.EqualFold(strings.TrimSpace(input.Kind), string(KindDNS)) {
		return "", fmt.Errorf("DNS targets must have kind dns")
	}
	value := strings.TrimSpace(input.Input)
	if value == "" || len(value) > 2048 {
		return "", fmt.Errorf("target input must contain 1 to 2048 characters")
	}
	if queryType == DNSQueryTypePTR {
		if addr, err := netip.ParseAddr(value); err == nil {
			return addr.Unmap().String(), nil
		}
	}
	name := strings.ToLower(strings.TrimSuffix(value, "."))
	if queryType == DNSQueryTypePTR {
		arpa := name + "."
		if !validHostname(name) || dnsutil.IsReverse(arpa) == 0 {
			return "", fmt.Errorf("DNS PTR target must be an IP address or reverse hostname")
		}
		addr := dnsutil.AddrReverse(arpa)
		if !addr.IsValid() {
			return "", fmt.Errorf("DNS PTR target must be an IP address or reverse hostname")
		}
		return addr.Unmap().String(), nil
	}
	if !validHostname(name) {
		return "", fmt.Errorf("DNS target must be a valid hostname")
	}
	return name, nil
}

func normalizeDNSResolver(resolver DNSResolverSpec, transport string) (address, serverName string, err error) {
	serverName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(resolver.ServerName), "."))
	if serverName != "" {
		if !oneOf(transport, DNSTransportTLS, DNSTransportHTTP2, DNSTransportHTTP3) {
			return "", "", fmt.Errorf("server_name is only valid for tls, http/2 and http/3")
		}
		if !validHostname(serverName) {
			return "", "", fmt.Errorf("server_name must be a valid hostname")
		}
	}
	input := strings.TrimSpace(resolver.Address)
	if input == "" || len(input) > 2048 {
		return "", "", fmt.Errorf("resolver address must contain 1 to 2048 characters")
	}
	if transport == DNSTransportHTTP2 || transport == DNSTransportHTTP3 {
		u, parseErr := url.Parse(input)
		if parseErr != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" {
			return "", "", fmt.Errorf("DoH resolver must be an absolute HTTPS IP-literal URL without userinfo or fragment")
		}
		addr, parseErr := netip.ParseAddr(u.Hostname())
		if parseErr != nil {
			return "", "", fmt.Errorf("DoH resolver host must be an IP address literal")
		}
		port := u.Port()
		if port == "" {
			port = "443"
		}
		endpoint, parseErr := netip.ParseAddrPort(net.JoinHostPort(addr.String(), port))
		if parseErr != nil || endpoint.Port() == 0 {
			return "", "", fmt.Errorf("DoH resolver port must be between 1 and 65535")
		}
		u.Scheme = "https"
		u.Host = net.JoinHostPort(addr.Unmap().String(), port)
		return u.String(), serverName, nil
	}
	if strings.HasPrefix(strings.ToLower(input), "tls://") {
		if transport != DNSTransportTLS {
			return "", "", fmt.Errorf("tls:// is only valid for DNS over TLS")
		}
		input = input[len("tls://"):]
	} else if transport == DNSTransportTLS && strings.Contains(input, "://") {
		return "", "", fmt.Errorf("DNS resolver scheme must be tls")
	}
	port := uint16(53)
	if transport == DNSTransportTLS {
		port = 853
	}
	var addr netip.Addr
	if parsed, parseErr := netip.ParseAddr(input); parseErr == nil {
		addr = parsed
	} else if parsed, parsePortErr := netip.ParseAddrPort(input); parsePortErr == nil {
		if parsed.Port() == 0 {
			return "", "", fmt.Errorf("DNS resolver port must be between 1 and 65535")
		}
		addr = parsed.Addr()
		port = parsed.Port()
	} else {
		return "", "", fmt.Errorf("DNS resolver must use IP, IP:port or [IPv6]:port")
	}
	normalized := net.JoinHostPort(addr.Unmap().String(), fmt.Sprintf("%d", port))
	if transport == DNSTransportTLS {
		normalized = "tls://" + normalized
	}
	return normalized, serverName, nil
}

func expandDNSTargets(spec Spec, sourceCount int) ([]Target, error) {
	targets := make([]Target, 0)
	seen := make(map[string]struct{})
	for _, input := range spec.Targets {
		query, err := normalizeDNSQuery(input, spec.DNS.QueryType)
		if err != nil {
			return nil, invalid("spec.targets", err.Error())
		}
		for _, resolver := range spec.DNS.Resolvers {
			canonical := "dns:query:" + url.QueryEscape(query) + "|resolver:" + url.QueryEscape(resolver.Address) +
				"|query_type:" + spec.DNS.QueryType + "|transport:" + url.QueryEscape(spec.DNS.Transport) + "|server_name:" + url.QueryEscape(resolver.ServerName)
			if _, ok := seen[canonical]; ok {
				continue
			}
			if sourceCount*(len(targets)+1) > MaxTaskCells {
				return nil, invalid("spec", fmt.Sprintf("plan exceeds %d cells", MaxTaskCells))
			}
			seen[canonical] = struct{}{}
			targets = append(targets, Target{
				TargetID: fmt.Sprintf("T%06d", len(targets)+1), Kind: string(KindDNS), Input: query, CanonicalTargetKey: canonical,
				DNS: &DNSTarget{Resolver: resolver.Address, QueryType: spec.DNS.QueryType, Transport: spec.DNS.Transport, ServerName: resolver.ServerName},
			})
		}
	}
	if len(targets) == 0 {
		return nil, invalid("spec.targets", "at least one distinct target is required")
	}
	return targets, nil
}
