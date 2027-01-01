package taskapi

import (
	"testing"

	"github.com/internetworklab/cloudping/pkg/task"
)

func TestHTTPCreateDNSUsesExpandedNormalizedPlan(t *testing.T) {
	server, _ := testHTTPHub(t)
	body := `{"kind":"dns","spec":{"sources":[{"node_name":"S1"}],"targets":[{"kind":"dns","input":"Example.COM."}],"dns":{"resolvers":[{"address":"1.1.1.1"},{"address":"2001:4860:4860::8888"}]},"count":2,"interval_ms":10,"pkt_timeout_ms":100}}`
	response, created := doCreateHTTP(t, server, "owner", "dns-create", body)
	if response.StatusCode != 201 {
		t.Fatalf("DNS create status = %d", response.StatusCode)
	}
	if created.Kind != task.KindDNS || created.Spec.DNS == nil || created.Spec.DNS.QueryType != "a" || created.Spec.DNS.Transport != "udp" {
		t.Fatalf("DNS create = %+v", created)
	}
	if len(created.Plan.Targets) != 2 || len(created.Plan.Cells) != 2 || created.Plan.Effective.Count != 2 {
		t.Fatalf("DNS plan = %+v", created.Plan)
	}
	for _, target := range created.Plan.Targets {
		if target.DNS == nil || target.Input != "example.com" || target.DNS.Resolver == "" {
			t.Fatalf("DNS target = %+v", target)
		}
	}
}
