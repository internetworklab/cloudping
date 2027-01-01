package dnsprobe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
	quicHTTP3 "github.com/quic-go/quic-go/http3"
)

type Transport string

const (
	TransportUDP   Transport = "udp"
	TransportTCP   Transport = "tcp"
	TransportTLS   Transport = "tls"    // DNS over TLS, defined by RFC7858
	TransportHTTP2 Transport = "http/2" // RFC8484, HTTP/2, POST method, application/dns-message wire format
	TransportHTTP3 Transport = "http/3" // RFC8484, HTTP/3, POST method, application/dns-message wire format
)

type DNSQueryType string

const (
	DNSQueryTypeA     DNSQueryType = "a"
	DNSQueryTypeAAAA  DNSQueryType = "aaaa"
	DNSQueryTypeCNAME DNSQueryType = "cname"
	DNSQueryTypeMX    DNSQueryType = "mx"
	DNSQueryTypeNS    DNSQueryType = "ns"
	DNSQueryTypePTR   DNSQueryType = "ptr"
	DNSQueryTypeTXT   DNSQueryType = "txt"
)

const defaultDNSProbeTransport = TransportUDP

type LookupParameter struct {
	CorrelationID string `json:"corrId,omitempty"`

	// For UDP, or TCP transport, valid addrPort are ip addresses or <ip>:<port>, [<ipv6>]:<port>
	// e.g. 1.1.1.1, 1.1.1.1:53, 2606:4700:4700::1111, [2606:4700:4700::1111]:53
	// For DoT, valid addrPort including valid addrPort for UDP, TCP transport plus a `tls://` prefix,
	// e.g. tls://1.1.1.1, 1.1.1.1, 1.1.1.1:53, 2606:4700:4700::1111, [2606:4700:4700::1111]:53
	// For DoH, valid addrPort should be an HTTPS URL, but the host part must be ip or ipv6 address literal
	// e.g. https://8.8.8.8/dns-query, or https://[2001:4860:4860::8888]/dns-query, ipv6 address literal must be wrapped within a bracket pair.
	AddrPort      string       `json:"addrport"`
	Target        string       `json:"target"`
	TimeoutMs     *int64       `json:"timeoutMs,omitempty"`
	Transport     *Transport   `json:"transport,omitempty"`
	QueryType     DNSQueryType `json:"queryType"`
	DoTServerName string       `json:"dotServerName"`
}

type QueryResult struct {
	CorrelationID    string        `json:"corrId,omitempty"`
	Server           string        `json:"server"`
	Target           string        `json:"target,omitempty"`
	QueryType        DNSQueryType  `json:"query_type,omitempty"`
	Rcode            string        `json:"rcode"`
	Answers          []interface{} `json:"answers,omitempty"`
	AnswerStrings    []string      `json:"answer_strings,omitempty"`
	Error            error         `json:"error,omitempty"`
	ErrString        string        `json:"err_string,omitempty"`
	IOTimeout        bool          `json:"io_timeout,omitempty"`
	NoSuchHost       bool          `json:"no_such_host,omitempty"`
	Elapsed          time.Duration `json:"elapsed,omitempty"`
	StartedAt        time.Time     `json:"started_at"`
	TimeoutSpecified time.Duration `json:"timeout_specified"`
	TransportUsed    Transport     `json:"transport_used"`
}

// PreStringify makes a result suitable for transmitting over the wire.
func (qr *QueryResult) PreStringify() (*QueryResult, error) {
	clone := new(QueryResult)
	*clone = *qr
	if clone.Error != nil {
		clone.ErrString = clone.Error.Error()
		clone.Error = nil
	}
	if clone.Answers != nil {
		answerStrings := make([]string, 0, len(clone.Answers))
		for _, ans := range clone.Answers {
			ansStr, err := wrappedAnsToString(ans, clone.QueryType)
			if err != nil {
				return nil, fmt.Errorf("failed to convert answer to string: %v", err)
			}
			answerStrings = append(answerStrings, ansStr)
		}
		clone.AnswerStrings = answerStrings
		clone.Answers = nil
	}
	if clone.AnswerStrings == nil {
		clone.AnswerStrings = make([]string, 0)
	}
	return clone, nil
}

func analyzeError(err error, queryResult *QueryResult) bool {
	queryResult.Error = err
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		queryResult.IOTimeout = true
		return true
	} else if _, ok := err.(*net.DNSError); ok {
		queryResult.NoSuchHost = true
		return true
	} else {
		return false
	}
}

func stripTLSURLPrefix(s string) string {
	if after, ok := strings.CutPrefix(s, "tls://"); ok {
		return after
	}
	return s
}

func appendDNSPort(s string, transport Transport) string {
	port := "53"
	if transport == TransportTLS {
		// As per RFC7858, section 3.1.
		port = "853"
	}
	_, _, err := net.SplitHostPort(s)
	if err != nil {
		return net.JoinHostPort(s, port)
	}
	return s
}

const minTimeoutMs = 10
const maxTimeoutMs = 10 * 1000
const defaultDNSProbeTimeoutMs = 3000

func getDoHRequest(ctx context.Context, urlStr string, m *dns.Msg, serverName string) (*http.Request, error) {
	mime := "application/dns-message"
	if err := m.Pack(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", urlStr, m)
	if err != nil {
		return nil, err
	}
	if serverName != "" {
		// The same option controls both the HTTP authority and TLS verification.
		req.Host = serverName
	}
	req.Header.Set("Accept", mime)
	req.Header.Set("Content-Type", mime)
	return req, nil
}

func newDNSQuery(target string, queryType DNSQueryType) (*dns.Msg, error) {
	queryName := target
	var dnsType uint16
	switch queryType {
	case DNSQueryTypeA:
		dnsType = dns.TypeA
	case DNSQueryTypeAAAA:
		dnsType = dns.TypeAAAA
	case DNSQueryTypeCNAME:
		dnsType = dns.TypeCNAME
	case DNSQueryTypeMX:
		dnsType = dns.TypeMX
	case DNSQueryTypeNS:
		dnsType = dns.TypeNS
	case DNSQueryTypePTR:
		dnsType = dns.TypePTR
		if dnsutil.IsReverse(queryName) == 0 {
			ipaddr, err := netip.ParseAddr(queryName)
			if err != nil {
				return nil, fmt.Errorf("invalid ip: %w", err)
			}
			queryName = dnsutil.ReverseAddr(ipaddr)
		}
	case DNSQueryTypeTXT:
		dnsType = dns.TypeTXT
	default:
		return nil, fmt.Errorf("invalid query type: %s", queryType)
	}
	m := dns.NewMsg(queryName, dnsType)
	if m == nil {
		return nil, fmt.Errorf("invalid query type: %s", queryType)
	}
	m.ID = dns.ID()
	m.RecursionDesired = true
	return m, nil
}

func validateDNSResponse(query, response *dns.Msg) error {
	if response == nil {
		return fmt.Errorf("empty DNS response")
	}
	if !response.Response {
		return fmt.Errorf("DNS response bit is not set")
	}
	if response.ID != query.ID {
		return fmt.Errorf("DNS response ID mismatch: got %d, want %d", response.ID, query.ID)
	}
	return nil
}

func (queryResult *QueryResult) setResponse(response *dns.Msg) error {
	queryResult.Rcode = dnsutil.RcodeToString(uint16(response.Rcode))
	queryResult.NoSuchHost = response.Rcode == dns.RcodeNameError
	queryResult.Answers = make([]interface{}, 0, len(response.Answer))
	queryResult.AnswerStrings = make([]string, 0, len(response.Answer))
	for _, rr := range response.Answer {
		if rr == nil || rr.Data() == nil {
			return fmt.Errorf("DNS answer has no RDATA")
		}
		data := rr.Data()
		queryResult.Answers = append(queryResult.Answers, data)
		queryResult.AnswerStrings = append(queryResult.AnswerStrings, data.String())
	}
	return nil
}

func exchangeDNS(ctx context.Context, query *dns.Msg, transport Transport, addrPort string, timeout time.Duration, tlsConfig *tls.Config) (*dns.Msg, error) {
	originalAddrPort := addrPort
	addrPort = appendDNSPort(stripTLSURLPrefix(addrPort), transport)
	addrportObj, err := netip.ParseAddrPort(addrPort)
	if err != nil {
		return nil, fmt.Errorf("failed to parse addrport %s as netip.AddrPort: %v", originalAddrPort, err)
	}
	dialer := &net.Dialer{Timeout: timeout}
	dnsTransport := &dns.Transport{
		Dialer:       dialer,
		ReadTimeout:  timeout,
		WriteTimeout: timeout,
	}
	network := string(transport)
	switch transport {
	case TransportUDP, TransportTCP:
	case TransportTLS:
		network = "tcp"
	default:
		return nil, fmt.Errorf("transport is not specified or invalid transport: %s", transport)
	}
	var conn net.Conn
	if transport == TransportTLS {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsConfig}
		conn, err = tlsDialer.DialContext(ctx, network, addrportObj.String())
	} else {
		conn, err = dialer.DialContext(ctx, network, addrportObj.String())
	}
	if err != nil {
		return nil, err
	}
	stopCancellation := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer conn.Close()
	defer stopCancellation()
	client := &dns.Client{Transport: dnsTransport}
	response, _, err := client.ExchangeWithConn(ctx, query, conn)
	if err != nil && ctx.Err() != nil {
		return response, ctx.Err()
	}
	return response, err
}

func exchangeDoH(ctx context.Context, query *dns.Msg, transport Transport, urlStr, serverName string, tlsConfig *tls.Config) (*dns.Msg, error) {
	req, err := getDoHRequest(ctx, urlStr, query, serverName)
	if err != nil {
		return nil, fmt.Errorf("failed to create DoH request: %w", err)
	}
	var resp *http.Response
	switch transport {
	case TransportHTTP2:
		dohTLSConfig := tlsConfig.Clone()
		dohTLSConfig.NextProtos = []string{"h2"}
		protocols := &http.Protocols{}
		protocols.SetHTTP1(false)
		protocols.SetHTTP2(true)
		protocols.SetUnencryptedHTTP2(false)
		tr := &http.Transport{
			TLSClientConfig:   dohTLSConfig,
			ForceAttemptHTTP2: true,
			Protocols:         protocols,
		}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr}
		resp, err = client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("failed to send DoH request via http client: %w", err)
		}
	case TransportHTTP3:
		tr := &quicHTTP3.Transport{TLSClientConfig: tlsConfig}
		defer tr.Close()
		resp, err = tr.RoundTrip(req)
		if err != nil {
			return nil, fmt.Errorf("failed to send DoH request via quic client: %w", err)
		}
	default:
		return nil, fmt.Errorf("transport is not specified or invalid transport: %s", transport)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("DoH request failed with status code: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(dns.MaxMsgSize)+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read DoH response: %w", err)
	}
	if len(body) > dns.MaxMsgSize {
		return nil, fmt.Errorf("DoH response exceeds maximum DNS message size of %d bytes", dns.MaxMsgSize)
	}
	response := &dns.Msg{Data: body}
	if err := response.Unpack(); err != nil {
		return nil, fmt.Errorf("failed to unpack DoH response: %w", err)
	}
	if err := validateDNSResponse(query, response); err != nil {
		return nil, fmt.Errorf("invalid DoH response: %w", err)
	}
	return response, nil
}

// LookupDNS executes one DNS wire query and normalizes every transport response.
func LookupDNS(ctx context.Context, parameter LookupParameter, certPool *x509.CertPool) (*QueryResult, error) {
	transport := defaultDNSProbeTransport
	if parameter.Transport != nil {
		transport = *parameter.Transport
	}
	timeoutMs := int64(defaultDNSProbeTimeoutMs)
	if parameter.TimeoutMs != nil {
		timeoutMs = *parameter.TimeoutMs
	}
	if timeoutMs < minTimeoutMs {
		return nil, fmt.Errorf("timeout is too short: at least %dms is required, got %dms", minTimeoutMs, timeoutMs)
	}
	if timeoutMs > maxTimeoutMs {
		return nil, fmt.Errorf("timeout is too long: at most %dms is allowed, got %dms", maxTimeoutMs, timeoutMs)
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	queryResult := &QueryResult{
		CorrelationID:    parameter.CorrelationID,
		Server:           parameter.AddrPort,
		Target:           parameter.Target,
		QueryType:        parameter.QueryType,
		Answers:          make([]interface{}, 0),
		AnswerStrings:    make([]string, 0),
		TimeoutSpecified: timeout,
		TransportUsed:    transport,
		StartedAt:        time.Now(),
	}
	defer func() {
		queryResult.Elapsed = time.Since(queryResult.StartedAt)
	}()
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	query, err := newDNSQuery(parameter.Target, parameter.QueryType)
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: parameter.DoTServerName,
		RootCAs:    certPool,
	}
	var response *dns.Msg
	if transport == TransportHTTP2 || transport == TransportHTTP3 {
		response, err = exchangeDoH(queryCtx, query, transport, parameter.AddrPort, parameter.DoTServerName, tlsConfig)
	} else {
		response, err = exchangeDNS(queryCtx, query, transport, parameter.AddrPort, timeout, tlsConfig)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, context.Canceled
		}
		if analyzeError(err, queryResult) {
			return queryResult, nil
		}
		return nil, fmt.Errorf("DNS query using %s failed: %w", transport, err)
	}
	if err := validateDNSResponse(query, response); err != nil {
		return nil, fmt.Errorf("invalid DNS response: %w", err)
	}
	if err := queryResult.setResponse(response); err != nil {
		return nil, err
	}
	return queryResult, nil
}

func wrappedAnsToString(ans interface{}, qtype DNSQueryType) (string, error) {
	if data, ok := ans.(dns.RDATA); ok {
		return data.String(), nil
	}
	switch qtype {
	case DNSQueryTypeA, DNSQueryTypeAAAA:
		ip, ok := ans.(net.IP)
		if !ok {
			return "", fmt.Errorf("answer is not a net.IP: %v", ans)
		}
		return ip.String(), nil
	case DNSQueryTypeCNAME:
		cname, ok := ans.(string)
		if !ok {
			return "", fmt.Errorf("answer is not a string: %v", ans)
		}
		return cname, nil
	case DNSQueryTypeMX:
		mx, ok := ans.(*net.MX)
		if !ok {
			return "", fmt.Errorf("answer is not a *net.MX: %v", ans)
		}
		return fmt.Sprintf("%s (pref=%d)", mx.Host, mx.Pref), nil
	case DNSQueryTypeNS:
		ns, ok := ans.(*net.NS)
		if !ok {
			return "", fmt.Errorf("answer is not a *net.NS: %v", ans)
		}
		return ns.Host, nil
	case DNSQueryTypePTR, DNSQueryTypeTXT:
		text, ok := ans.(string)
		if !ok {
			return "", fmt.Errorf("answer is not a string: %v", ans)
		}
		return text, nil
	default:
		return "", fmt.Errorf("unknown query type: %s", qtype)
	}
}
