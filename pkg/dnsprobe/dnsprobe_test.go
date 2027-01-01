package dnsprobe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	quicGo "github.com/quic-go/quic-go"
	quicHTTP3 "github.com/quic-go/quic-go/http3"
)

const testServerName = "resolver.test"

func transportPtr(transport Transport) *Transport { return &transport }

func mustRR(t *testing.T, text string) dns.RR {
	t.Helper()
	rr, err := dns.New(text)
	if err != nil {
		t.Fatalf("parse test RR %q: %v", text, err)
	}
	return rr
}

func testResponse(request *dns.Msg, rcode uint16, answer dns.RR) *dns.Msg {
	response := &dns.Msg{
		MsgHeader: dns.MsgHeader{ID: request.ID, Response: true, RecursionAvailable: true, Rcode: rcode},
		Question:  request.Question,
	}
	if answer != nil {
		response.Answer = []dns.RR{answer.Clone()}
	}
	return response
}

func testDNSHandler(t *testing.T, rcode uint16, answerText string) dns.Handler {
	t.Helper()
	var answer dns.RR
	if answerText != "" {
		answer = mustRR(t, answerText)
	}
	return dns.HandlerFunc(func(_ context.Context, writer dns.ResponseWriter, request *dns.Msg) {
		response := testResponse(request, rcode, answer)
		if err := response.Pack(); err != nil {
			t.Errorf("pack DNS response: %v", err)
			return
		}
		if _, err := io.Copy(writer, response); err != nil {
			t.Errorf("write DNS response: %v", err)
		}
	})
}

func startDNSServer(t *testing.T, network string, tlsConfig *tls.Config, handler dns.Handler) string {
	t.Helper()
	server := &dns.Server{Net: network, Handler: handler, TLSConfig: tlsConfig}
	var addr string
	switch network {
	case "udp":
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		server.PacketConn = conn
		addr = conn.LocalAddr().String()
	case "tcp":
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if tlsConfig != nil {
			listener = tls.NewListener(listener, tlsConfig)
		}
		server.Listener = listener
		addr = listener.Addr().String()
	default:
		t.Fatalf("unsupported test network %q", network)
	}
	started := make(chan struct{})
	server.NotifyStartedFunc = func(context.Context) { close(started) }
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	select {
	case <-started:
	case err := <-errCh:
		t.Fatalf("DNS server exited before startup: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("DNS server did not start")
	}
	t.Cleanup(func() {
		server.Shutdown(context.Background())
		if err := <-errCh; err != nil {
			t.Errorf("DNS server shutdown: %v", err)
		}
	})
	return addr
}

func runLookup(t *testing.T, parameter LookupParameter, certPool *x509.CertPool) *QueryResult {
	t.Helper()
	result, err := LookupDNS(context.Background(), parameter, certPool)
	if err != nil {
		t.Fatalf("LookupDNS: %v", err)
	}
	result, err = result.PreStringify()
	if err != nil {
		t.Fatalf("PreStringify: %v", err)
	}
	return result
}

func assertLookupResult(t *testing.T, result *QueryResult, parameter LookupParameter, rcode string, answers []string) {
	t.Helper()
	if result.Rcode != rcode {
		t.Errorf("Rcode = %q, want %q", result.Rcode, rcode)
	}
	if !reflect.DeepEqual(result.AnswerStrings, answers) {
		t.Errorf("AnswerStrings = %#v, want %#v", result.AnswerStrings, answers)
	}
	if result.Answers != nil {
		t.Errorf("Answers was not cleared: %#v", result.Answers)
	}
	if result.CorrelationID != parameter.CorrelationID || result.Server != parameter.AddrPort || result.Target != parameter.Target {
		t.Errorf("result identity changed: %+v", result)
	}
	if result.TransportUsed != *parameter.Transport || result.QueryType != parameter.QueryType {
		t.Errorf("result query metadata changed: %+v", result)
	}
	if result.TimeoutSpecified != 2*time.Second || result.StartedAt.IsZero() || result.Elapsed <= 0 {
		t.Errorf("result timing was not preserved: %+v", result)
	}
	if result.Error != nil || result.ErrString != "" || result.IOTimeout {
		t.Errorf("unexpected execution error: %+v", result)
	}
	if result.NoSuchHost != (rcode == "NXDOMAIN") {
		t.Errorf("NoSuchHost = %v for %s", result.NoSuchHost, rcode)
	}
}

func TestLookupDNSUDPAndTCP(t *testing.T) {
	timeout := int64(2000)
	tests := []struct {
		name       string
		queryType  DNSQueryType
		rcode      uint16
		answerText string
		rcodeText  string
		answers    []string
	}{
		{name: "NOERROR A", queryType: DNSQueryTypeA, rcode: dns.RcodeSuccess, answerText: "example.test. 60 IN A 192.0.2.10", rcodeText: "NOERROR", answers: []string{"192.0.2.10"}},
		{name: "NOERROR TXT", queryType: DNSQueryTypeTXT, rcode: dns.RcodeSuccess, answerText: "example.test. 60 IN TXT \"alpha\" \"beta\"", rcodeText: "NOERROR", answers: []string{"\"alpha\" \"beta\""}},
		{name: "NXDOMAIN", queryType: DNSQueryTypeA, rcode: dns.RcodeNameError, rcodeText: "NXDOMAIN", answers: []string{}},
	}
	for _, transport := range []Transport{TransportUDP, TransportTCP} {
		for _, test := range tests {
			t.Run(string(transport)+"/"+test.name, func(t *testing.T) {
				addr := startDNSServer(t, string(transport), nil, testDNSHandler(t, test.rcode, test.answerText))
				parameter := LookupParameter{
					CorrelationID: "corr-" + string(transport), AddrPort: addr, Target: "example.test",
					TimeoutMs: &timeout, Transport: transportPtr(transport), QueryType: test.queryType,
				}
				result := runLookup(t, parameter, nil)
				assertLookupResult(t, result, parameter, test.rcodeText, test.answers)
			})
		}
	}
}

func TestAllQueryTypesGenerateAnswerStrings(t *testing.T) {
	tests := []struct {
		queryType DNSQueryType
		dnsType   uint16
		target    string
		rrText    string
	}{
		{DNSQueryTypeA, dns.TypeA, "example.test", "example.test. 60 IN A 192.0.2.10"},
		{DNSQueryTypeAAAA, dns.TypeAAAA, "example.test", "example.test. 60 IN AAAA 2001:db8::10"},
		{DNSQueryTypeCNAME, dns.TypeCNAME, "example.test", "example.test. 60 IN CNAME alias.test."},
		{DNSQueryTypeMX, dns.TypeMX, "example.test", "example.test. 60 IN MX 10 mail.test."},
		{DNSQueryTypeNS, dns.TypeNS, "example.test", "example.test. 60 IN NS ns.test."},
		{DNSQueryTypePTR, dns.TypePTR, "192.0.2.10", "10.2.0.192.in-addr.arpa. 60 IN PTR host.test."},
		{DNSQueryTypeTXT, dns.TypeTXT, "example.test", "example.test. 60 IN TXT \"alpha\" \"beta\""},
	}
	for _, test := range tests {
		t.Run(string(test.queryType), func(t *testing.T) {
			query, err := newDNSQuery(test.target, test.queryType)
			if err != nil {
				t.Fatal(err)
			}
			if got := dns.RRToType(query.Question[0]); got != test.dnsType {
				t.Fatalf("query type = %d, want %d", got, test.dnsType)
			}
			answer := mustRR(t, test.rrText)
			result := &QueryResult{QueryType: test.queryType}
			if err := result.setResponse(testResponse(query, dns.RcodeSuccess, answer)); err != nil {
				t.Fatal(err)
			}
			result, err = result.PreStringify()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{answer.Data().String()}
			if !reflect.DeepEqual(result.AnswerStrings, want) || result.Rcode != "NOERROR" {
				t.Fatalf("unexpected result: %+v, want answers %#v", result, want)
			}
		})
	}
}

func TestPreStringifyLegacyTXT(t *testing.T) {
	result, err := (&QueryResult{QueryType: DNSQueryTypeTXT, Answers: []interface{}{"legacy text"}}).PreStringify()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.AnswerStrings, []string{"legacy text"}) {
		t.Fatalf("AnswerStrings = %#v", result.AnswerStrings)
	}
}

func TestQueryResultRcodeJSON(t *testing.T) {
	encoded, err := json.Marshal(&QueryResult{Rcode: "NXDOMAIN", AnswerStrings: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"rcode":"NXDOMAIN"`) {
		t.Fatalf("JSON = %s", encoded)
	}
}

func TestCancellationIsNotIOTimeout(t *testing.T) {
	result := new(QueryResult)
	if analyzeError(context.Canceled, result) {
		t.Fatal("context.Canceled was classified as a result-bearing DNS error")
	}
	if result.IOTimeout {
		t.Fatal("context.Canceled set IOTimeout")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := LookupDNS(ctx, LookupParameter{
		AddrPort: "127.0.0.1:53", Target: "example.test", QueryType: DNSQueryTypeA, Transport: transportPtr(TransportUDP),
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("LookupDNS error = %v, want context.Canceled", err)
	}
}

func TestLookupDNSCancelInFlightUnblocksExchange(t *testing.T) {
	received := make(chan struct{}, 1)
	addr := startDNSServer(t, "udp", nil, dns.HandlerFunc(func(context.Context, dns.ResponseWriter, *dns.Msg) {
		select {
		case received <- struct{}{}:
		default:
		}
	}))
	timeout := int64(10000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type lookupOutcome struct {
		result *QueryResult
		err    error
	}
	outcomeCh := make(chan lookupOutcome, 1)
	go func() {
		result, err := LookupDNS(ctx, LookupParameter{
			AddrPort: addr, Target: "example.test", QueryType: DNSQueryTypeA,
			Transport: transportPtr(TransportUDP), TimeoutMs: &timeout,
		}, nil)
		outcomeCh <- lookupOutcome{result: result, err: err}
	}()
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("DNS server did not receive the query")
	}
	cancel()
	select {
	case outcome := <-outcomeCh:
		if !errors.Is(outcome.err, context.Canceled) {
			t.Fatalf("LookupDNS error = %v, want context.Canceled", outcome.err)
		}
		if outcome.result != nil {
			t.Fatalf("canceled lookup returned a result: %+v", outcome.result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight DNS exchange remained blocked after cancellation")
	}
}

func TestLookupDNSTimeoutPreservesResult(t *testing.T) {
	addr := startDNSServer(t, "udp", nil, dns.HandlerFunc(func(context.Context, dns.ResponseWriter, *dns.Msg) {}))
	timeout := int64(50)
	result, err := LookupDNS(context.Background(), LookupParameter{
		CorrelationID: "timeout-corr", AddrPort: addr, Target: "example.test", QueryType: DNSQueryTypeA,
		Transport: transportPtr(TransportUDP), TimeoutMs: &timeout,
	}, nil)
	if err != nil {
		t.Fatalf("LookupDNS timeout returned direct error: %v", err)
	}
	if !result.IOTimeout || result.CorrelationID != "timeout-corr" || result.TimeoutSpecified != 50*time.Millisecond {
		t.Fatalf("timeout result = %+v", result)
	}
	result, err = result.PreStringify()
	if err != nil {
		t.Fatal(err)
	}
	if result.ErrString == "" || result.Error != nil {
		t.Fatalf("stringified timeout result = %+v", result)
	}
}

func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "DNS probe test certificate"},
		DNSNames:              []string{testServerName},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(parsed)
	return certificate, pool
}

func testDoHHandler(t *testing.T, protocol int, rcode uint16, answerText string) http.Handler {
	t.Helper()
	var answer dns.RR
	if answerText != "" {
		answer = mustRR(t, answerText)
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.ProtoMajor != protocol || request.Host != testServerName {
			t.Errorf("DoH request = method=%s proto=%s host=%s", request.Method, request.Proto, request.Host)
		}
		if request.Header.Get("Accept") != "application/dns-message" || request.Header.Get("Content-Type") != "application/dns-message" {
			t.Errorf("DoH headers = %+v", request.Header)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read DoH request: %v", err)
			return
		}
		query := &dns.Msg{Data: body}
		if err := query.Unpack(); err != nil {
			t.Errorf("unpack DoH query: %v", err)
			return
		}
		response := testResponse(query, rcode, answer)
		if err := response.Pack(); err != nil {
			t.Errorf("pack DoH response: %v", err)
			return
		}
		writer.Header().Set("Content-Type", "application/dns-message")
		if _, err := writer.Write(response.Data); err != nil {
			t.Errorf("write DoH response: %v", err)
		}
	})
}

func TestLookupDNSDoT(t *testing.T) {
	certificate, pool := testCertificate(t)
	text := "example.test. 60 IN TXT \"dot\""
	addr := startDNSServer(t, "tcp", &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}, testDNSHandler(t, dns.RcodeSuccess, text))
	timeout := int64(2000)
	parameter := LookupParameter{
		CorrelationID: "dot-corr", AddrPort: "tls://" + addr, Target: "example.test", QueryType: DNSQueryTypeTXT,
		Transport: transportPtr(TransportTLS), TimeoutMs: &timeout, DoTServerName: testServerName,
	}
	result := runLookup(t, parameter, pool)
	assertLookupResult(t, result, parameter, "NOERROR", []string{"\"dot\""})
}

func TestLookupDNSDoH2(t *testing.T) {
	certificate, pool := testCertificate(t)
	server := httptest.NewUnstartedServer(testDoHHandler(t, 2, dns.RcodeSuccess, "example.test. 60 IN TXT \"h2\""))
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	timeout := int64(2000)
	parameter := LookupParameter{
		CorrelationID: "h2-corr", AddrPort: server.URL + "/dns-query", Target: "example.test", QueryType: DNSQueryTypeTXT,
		Transport: transportPtr(TransportHTTP2), TimeoutMs: &timeout, DoTServerName: testServerName,
	}
	result := runLookup(t, parameter, pool)
	assertLookupResult(t, result, parameter, "NOERROR", []string{"\"h2\""})
}

func TestLookupDNSDoH2NXDOMAIN(t *testing.T) {
	certificate, pool := testCertificate(t)
	server := httptest.NewUnstartedServer(testDoHHandler(t, 2, dns.RcodeNameError, ""))
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	timeout := int64(2000)
	parameter := LookupParameter{
		CorrelationID: "h2-nxdomain", AddrPort: server.URL + "/dns-query", Target: "missing.test", QueryType: DNSQueryTypeA,
		Transport: transportPtr(TransportHTTP2), TimeoutMs: &timeout, DoTServerName: testServerName,
	}
	result := runLookup(t, parameter, pool)
	assertLookupResult(t, result, parameter, "NXDOMAIN", []string{})
}

func TestLookupDNSDoH2RejectsOversizedResponse(t *testing.T) {
	certificate, pool := testCertificate(t)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.ProtoMajor != 2 {
			t.Errorf("DoH protocol = %s, want HTTP/2", request.Proto)
		}
		if _, err := writer.Write(make([]byte, dns.MaxMsgSize+1)); err != nil {
			t.Errorf("write oversized DoH response: %v", err)
		}
	}))
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	_, err := LookupDNS(context.Background(), LookupParameter{
		AddrPort: server.URL + "/dns-query", Target: "example.test", QueryType: DNSQueryTypeA,
		Transport: transportPtr(TransportHTTP2), DoTServerName: testServerName,
	}, pool)
	if err == nil || !strings.Contains(err.Error(), "DoH response exceeds maximum DNS message size") {
		t.Fatalf("LookupDNS oversized response error = %v", err)
	}
}

func TestLookupDNSDoH2DoesNotFallBackToHTTP1(t *testing.T) {
	certificate, pool := testCertificate(t)
	server := httptest.NewUnstartedServer(testDoHHandler(t, 1, dns.RcodeSuccess, "example.test. 60 IN A 192.0.2.10"))
	server.EnableHTTP2 = false
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	_, err := LookupDNS(context.Background(), LookupParameter{
		AddrPort: server.URL + "/dns-query", Target: "example.test", QueryType: DNSQueryTypeA,
		Transport: transportPtr(TransportHTTP2), DoTServerName: testServerName,
	}, pool)
	if err == nil {
		t.Fatal("HTTP/2 probe unexpectedly fell back to HTTP/1")
	}
}

func TestLookupDNSDoH3(t *testing.T) {
	certificate, pool := testCertificate(t)
	tlsConfig := quicHTTP3.ConfigureTLSConfig(&tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	listener, err := quicGo.ListenAddrEarly("127.0.0.1:0", tlsConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := &quicHTTP3.Server{Handler: testDoHHandler(t, 3, dns.RcodeSuccess, "example.test. 60 IN TXT \"h3\"")}
	errCh := make(chan error, 1)
	go func() { errCh <- server.ServeListener(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				t.Errorf("HTTP/3 server shutdown: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("HTTP/3 server did not stop")
		}
	})
	timeout := int64(2000)
	parameter := LookupParameter{
		CorrelationID: "h3-corr", AddrPort: "https://" + listener.Addr().String() + "/dns-query", Target: "example.test", QueryType: DNSQueryTypeTXT,
		Transport: transportPtr(TransportHTTP3), TimeoutMs: &timeout, DoTServerName: testServerName,
	}
	result := runLookup(t, parameter, pool)
	assertLookupResult(t, result, parameter, "NOERROR", []string{"\"h3\""})
}
