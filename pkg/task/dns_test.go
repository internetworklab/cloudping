package task

import (
	"fmt"
	"strings"
	"testing"
)

func validDNSTestSpec() Spec {
	return Spec{
		Sources: []SourceSpec{{NodeName: "S1"}},
		Targets: []TargetSpec{{Kind: "dns", Input: "Example.COM."}},
		DNS:     &DNSSpec{Resolvers: []DNSResolverSpec{{Address: "1.1.1.1"}}},
	}
}

func newDNSTestTask(t *testing.T, spec Spec) Task {
	t.Helper()
	created, err := NewTask("dns-task", Owner{OwnerID: "subject:1", Subject: "1"}, KindDNS, spec, nil, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestNewTaskDNSExpandsNormalizedPlan(t *testing.T) {
	spec := validDNSTestSpec()
	spec.Sources = append(spec.Sources, SourceSpec{NodeName: "S2"})
	spec.Targets = append(spec.Targets, TargetSpec{Kind: "dns", Input: "example.com"}, TargetSpec{Kind: "dns", Input: "example.net"})
	spec.DNS.Resolvers = append(spec.DNS.Resolvers, DNSResolverSpec{Address: "1.1.1.1:53"}, DNSResolverSpec{Address: "2001:4860:4860::8888"})
	created := newDNSTestTask(t, spec)
	if created.Spec.DNS.QueryType != DNSQueryTypeA || created.Spec.DNS.Transport != DNSTransportUDP {
		t.Fatalf("DNS defaults = %+v", created.Spec.DNS)
	}
	if created.Spec.DNS.Resolvers[0].Address != "1.1.1.1:53" || created.Spec.DNS.Resolvers[2].Address != "[2001:4860:4860::8888]:53" {
		t.Fatalf("normalized spec resolvers = %+v", created.Spec.DNS.Resolvers)
	}
	if len(created.Plan.Targets) != 4 || len(created.Plan.Cells) != 8 {
		t.Fatalf("expanded plan targets=%d cells=%d", len(created.Plan.Targets), len(created.Plan.Cells))
	}
	seen := make(map[string]bool)
	for _, target := range created.Plan.Targets {
		if target.Kind != "dns" || target.DNS == nil || target.DNS.QueryType != "a" || target.DNS.Transport != "udp" {
			t.Fatalf("DNS target metadata = %+v", target)
		}
		if seen[target.CanonicalTargetKey] {
			t.Fatalf("duplicate canonical target %q", target.CanonicalTargetKey)
		}
		seen[target.CanonicalTargetKey] = true
	}
	if created.Plan.Targets[0].Input != "example.com" || created.Plan.Effective.PacketTimeoutMS != 3000 {
		t.Fatalf("normalized query/effective = %+v %+v", created.Plan.Targets[0], created.Plan.Effective)
	}
}

func TestNewTaskDNSNormalizesSecureResolvers(t *testing.T) {
	tests := []struct {
		transport string
		address   string
		want      string
	}{
		{DNSTransportTLS, "tls://1.1.1.1", "tls://1.1.1.1:853"},
		{DNSTransportHTTP2, "https://[2001:4860:4860::8888]/dns-query", "https://[2001:4860:4860::8888]:443/dns-query"},
		{DNSTransportHTTP3, "https://1.1.1.1:8443/dns-query", "https://1.1.1.1:8443/dns-query"},
	}
	for _, tt := range tests {
		t.Run(tt.transport, func(t *testing.T) {
			spec := validDNSTestSpec()
			spec.DNS.Transport = tt.transport
			spec.DNS.Resolvers = []DNSResolverSpec{{Address: tt.address, ServerName: "DNS.Google."}}
			created := newDNSTestTask(t, spec)
			resolver := created.Spec.DNS.Resolvers[0]
			if resolver.Address != tt.want || resolver.ServerName != "dns.google" {
				t.Fatalf("resolver = %+v, want %q", resolver, tt.want)
			}
		})
	}
}

func TestNewTaskDNSQueryTypesAndPTR(t *testing.T) {
	for _, queryType := range []string{DNSQueryTypeA, DNSQueryTypeAAAA, DNSQueryTypeCNAME, DNSQueryTypeMX, DNSQueryTypeNS, DNSQueryTypePTR, DNSQueryTypeTXT} {
		spec := validDNSTestSpec()
		spec.DNS.QueryType = queryType
		if queryType == DNSQueryTypePTR {
			spec.Targets[0].Input = "2001:db8::1"
		}
		created := newDNSTestTask(t, spec)
		if created.Plan.Targets[0].DNS.QueryType != queryType {
			t.Fatalf("query type %q was not preserved", queryType)
		}
	}
	spec := validDNSTestSpec()
	spec.DNS.QueryType = DNSQueryTypePTR
	spec.Targets[0].Input = "4.3.2.1.in-addr.arpa."
	created := newDNSTestTask(t, spec)
	if created.Plan.Targets[0].Input != "1.2.3.4" {
		t.Fatalf("reverse PTR input = %q", created.Plan.Targets[0].Input)
	}
}

func TestNewTaskDNSRejectsInvalidSpec(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Spec)
		want   string
	}{
		{"missing DNS", func(s *Spec) { s.DNS = nil }, "spec.dns"},
		{"missing resolvers", func(s *Spec) { s.DNS.Resolvers = nil }, "resolvers"},
		{"bad query", func(s *Spec) { s.DNS.QueryType = "any" }, "query_type"},
		{"bad transport", func(s *Spec) { s.DNS.Transport = "quic" }, "transport"},
		{"L4", func(s *Spec) { s.L4PacketType = "icmp" }, "not valid"},
		{"IP preference", func(s *Spec) { s.PreferV4 = true }, "not valid"},
		{"timeout low", func(s *Spec) { s.PacketTimeoutMS = 9 }, "10000"},
		{"timeout high", func(s *Spec) { s.PacketTimeoutMS = 10001 }, "10000"},
		{"continuous", func(s *Spec) { s.Count = -1 }, "spec.count"},
		{"wrong target kind", func(s *Spec) { s.Targets[0].Kind = "host" }, "kind dns"},
		{"hostname resolver", func(s *Spec) { s.DNS.Resolvers[0].Address = "dns.google" }, "resolver"},
		{"UDP server name", func(s *Spec) { s.DNS.Resolvers[0].ServerName = "dns.google" }, "server_name"},
		{"DoH hostname", func(s *Spec) {
			s.DNS.Transport = DNSTransportHTTP2
			s.DNS.Resolvers[0].Address = "https://dns.google/dns-query"
		}, "IP address literal"},
		{"PTR plain hostname", func(s *Spec) { s.DNS.QueryType = DNSQueryTypePTR }, "reverse hostname"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := validDNSTestSpec()
			tt.mutate(&spec)
			_, err := NewTask("bad-dns", Owner{OwnerID: "subject:1", Subject: "1"}, KindDNS, spec, nil, testNow)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestNewTaskDNSExpandedCellLimitAndDedup(t *testing.T) {
	makeSpec := func(resolverCount int) Spec {
		spec := validDNSTestSpec()
		spec.Sources = append(spec.Sources, SourceSpec{NodeName: "S2"})
		spec.Targets = append(spec.Targets, TargetSpec{Kind: "dns", Input: "example.net"})
		spec.DNS.Resolvers = nil
		for i := 1; i <= resolverCount; i++ {
			spec.DNS.Resolvers = append(spec.DNS.Resolvers, DNSResolverSpec{Address: fmt.Sprintf("192.0.2.%d", i)})
		}
		return spec
	}
	created := newDNSTestTask(t, makeSpec(64))
	if len(created.Plan.Cells) != MaxTaskCells {
		t.Fatalf("boundary cells = %d", len(created.Plan.Cells))
	}
	if _, err := NewTask("too-many-dns", Owner{OwnerID: "subject:1", Subject: "1"}, KindDNS, makeSpec(65), nil, testNow); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expanded fanout error = %v", err)
	}
	spec := validDNSTestSpec()
	spec.DNS.Resolvers = nil
	for i := 0; i < 200; i++ {
		spec.DNS.Resolvers = append(spec.DNS.Resolvers, DNSResolverSpec{Address: "1.1.1.1:53"})
	}
	created = newDNSTestTask(t, spec)
	if len(created.Plan.Targets) != 1 || len(created.Plan.Cells) != 1 {
		t.Fatalf("deduplicated plan = %+v", created.Plan)
	}
}
