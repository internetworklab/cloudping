package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIPInfoQueryUsesHubAuthenticationAndMultipleIPs(t *testing.T) {
	t.Setenv("CLOUDPING_TEST_IPINFO_TOKEN", "query-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ip-query/query" {
			t.Errorf("query path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer query-token" {
			t.Errorf("missing query authorization")
		}
		if got := r.URL.Query().Get("provider"); got != "auto" {
			t.Errorf("provider = %q", got)
		}
		if got := r.URL.Query()["ip"]; !reflect.DeepEqual(got, []string{"192.0.2.1", "2001:db8::1"}) {
			t.Errorf("IPs = %+v", got)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte("{\"from\":\"auto\",\"ip\":\"192.0.2.1\",\"result\":{\"ISP\":\"one\"}}\n{\"from\":\"auto\",\"ip\":\"2001:db8::1\",\"result\":{\"ISP\":\"two\"}}\n"))
	}))
	defer server.Close()
	for _, hubURL := range []string{server.URL, server.URL + "/api/"} {
		cmd := &IPInfoQueryCmd{HubURL: hubURL, TokenFromEnv: "CLOUDPING_TEST_IPINFO_TOKEN", Timeout: time.Second, IPs: []string{"192.0.2.1", "2001:db8::1"}}
		var output bytes.Buffer
		if err := cmd.RunWithClient(context.Background(), server.Client(), &output); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(output.String()), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], `"ISP":"one"`) || !strings.Contains(lines[1], `"ISP":"two"`) {
			t.Fatalf("query output for %q = %q", hubURL, output.String())
		}
	}
}

func TestIPInfoQueryValidatesInputAndHTTPStatus(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream unavailable"}`))
	}))
	defer server.Close()
	invalid := &IPInfoQueryCmd{HubURL: server.URL, IPs: []string{"not-an-ip"}}
	if err := invalid.RunWithClient(context.Background(), server.Client(), &bytes.Buffer{}); err == nil || calls.Load() != 0 {
		t.Fatalf("invalid IP reached hub: %v, calls=%d", err, calls.Load())
	}
	cmd := &IPInfoQueryCmd{HubURL: server.URL, Timeout: time.Second, IPs: []string{"192.0.2.1"}}
	if err := cmd.RunWithClient(context.Background(), server.Client(), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("HTTP failure = %v", err)
	}
}
