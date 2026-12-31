package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

func TestPublicServersServeHTTPHTTPSAndHTTP3OnSharedHandler(t *testing.T) {
	certificateServer := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certificateServer.TLS.Certificates[0]
	certificateServer.Close()
	privateTLS := &tls.Config{Certificates: []tls.Certificate{certificate}, ClientAuth: tls.RequireAndVerifyClientCert}
	publicTLS, err := publicTLSConfig(privateTLS)
	if err != nil {
		t.Fatal(err)
	}
	if publicTLS.ClientAuth != tls.NoClientCert || publicTLS.ClientCAs != nil || privateTLS.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("public/private TLS isolation failed: public auth=%v private auth=%v", publicTLS.ClientAuth, privateTLS.ClientAuth)
	}

	portProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sharedPort := portProbe.Addr().(*net.TCPAddr).Port
	if err := portProbe.Close(); err != nil {
		t.Fatal(err)
	}
	sharedAddress := fmt.Sprintf("127.0.0.1:%d", sharedPort)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublicAPIPath(r.URL.Path) {
			http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, "api:%s", r.URL.Path)
			})).ServeHTTP(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, "web:%s", r.URL.Path)
	})
	serveErrors := make(chan error, 3)
	servers, err := startPublicServers("127.0.0.1:0", sharedAddress, sharedAddress, handler, publicTLS, serveErrors)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := servers.Close(ctx); err != nil {
			t.Errorf("close public servers: %v", err)
		}
	})
	_, httpsPortText, err := net.SplitHostPort(servers.httpsAddress)
	if err != nil {
		t.Fatal(err)
	}
	http3Port := servers.packetConns[0].LocalAddr().(*net.UDPAddr).Port
	if httpsPortText != fmt.Sprint(sharedPort) || http3Port != sharedPort {
		t.Fatalf("HTTPS/H3 ports = %s/%d, want shared %d", httpsPortText, http3Port, sharedPort)
	}

	httpsTransport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: true}
	t.Cleanup(httpsTransport.CloseIdleConnections)
	h3Transport := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(func() { _ = h3Transport.Close() })
	tests := []struct {
		name      string
		baseURL   string
		client    *http.Client
		wantProto int
		wantTLS   bool
	}{
		{name: "HTTP", baseURL: "http://" + servers.httpAddress, client: &http.Client{}, wantProto: 1},
		{name: "HTTPS", baseURL: "https://" + servers.httpsAddress, client: &http.Client{Transport: httpsTransport}, wantProto: 2, wantTLS: true},
		{name: "HTTP3", baseURL: "https://" + servers.http3Address, client: &http.Client{Transport: h3Transport}, wantProto: 3, wantTLS: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, route := range []struct {
				path string
				body string
			}{
				{path: "/api/version", body: "api:/version"},
				{path: "/login", body: "web:/login"},
			} {
				response, body := doHubTestRequest(t, test.client, test.baseURL, http.MethodGet, route.path, "")
				if response.StatusCode != http.StatusOK || body != route.body {
					t.Fatalf("GET %s = %d %q, want %q", route.path, response.StatusCode, body, route.body)
				}
				if response.ProtoMajor != test.wantProto || (response.TLS != nil) != test.wantTLS {
					t.Fatalf("GET %s protocol = %s TLS=%v", route.path, response.Proto, response.TLS != nil)
				}
			}
		})
	}
	select {
	case err := <-serveErrors:
		t.Fatalf("public server failed while handling requests: %v", err)
	default:
	}
}

func TestPublicServersRequireCertificateOnlyForTLSListeners(t *testing.T) {
	serveErrors := make(chan error, 1)
	servers, err := startPublicServers("127.0.0.1:0", "", "", http.NotFoundHandler(), nil, serveErrors)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := servers.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := startPublicServers("", "127.0.0.1:0", "", http.NotFoundHandler(), nil, serveErrors); err == nil {
		t.Fatal("HTTPS listener accepted a nil TLS configuration")
	}
}
