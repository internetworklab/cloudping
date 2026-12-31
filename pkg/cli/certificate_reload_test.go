package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	quicGo "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

type testServingCertificate struct {
	certPEM, keyPEM []byte
	cert            *x509.Certificate
}

func makeTestServingCertificate(t *testing.T, serial int64) testServingCertificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(cryptorand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testServingCertificate{
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		cert:    certificate,
	}
}

type testCertificateFiles struct {
	certFile, keyFile string
	version           int
}

func newTestCertificateFiles(t *testing.T, pair testServingCertificate) *testCertificateFiles {
	t.Helper()
	dir := t.TempDir()
	files := &testCertificateFiles{certFile: filepath.Join(dir, "tls.crt"), keyFile: filepath.Join(dir, "tls.key")}
	files.publish(t, pair.certPEM, pair.keyPEM)
	return files
}

func (files *testCertificateFiles) publish(t *testing.T, certPEM, keyPEM []byte) {
	t.Helper()
	files.version++
	if err := os.WriteFile(files.certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	modTime := time.Unix(1_700_000_000+int64(files.version)*60, 0)
	for _, path := range []string{files.certFile, files.keyFile} {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
}

func currentCertificateSerial(t *testing.T, reloader *certificateReloader) int64 {
	t.Helper()
	certificate, err := reloader.getCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.SerialNumber.Int64()
}

func startTestCertificateReloader(t *testing.T, reloader *certificateReloader) {
	t.Helper()
	reloader.interval = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); reloader.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("certificate reloader did not stop")
		}
	})
}

func TestCertificateReloaderPublishesAndRetainsLastGoodPair(t *testing.T) {
	first := makeTestServingCertificate(t, 1)
	second := makeTestServingCertificate(t, 2)
	files := newTestCertificateFiles(t, first)
	reloader, err := newCertificateReloader(files.certFile, files.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := currentCertificateSerial(t, reloader); got != 1 {
		t.Fatalf("initial serial = %d", got)
	}
	if changed, err := reloader.reload(); err != nil || changed {
		t.Fatalf("unchanged reload = %v, %v", changed, err)
	}
	files.publish(t, second.certPEM, second.keyPEM)
	if changed, err := reloader.reload(); err != nil || !changed {
		t.Fatalf("second reload = %v, %v", changed, err)
	}
	if got := currentCertificateSerial(t, reloader); got != 2 {
		t.Fatalf("reloaded serial = %d", got)
	}
	files.publish(t, []byte("invalid certificate"), second.keyPEM)
	if changed, err := reloader.reload(); err == nil || changed {
		t.Fatalf("invalid reload = %v, %v", changed, err)
	}
	if got := currentCertificateSerial(t, reloader); got != 2 {
		t.Fatalf("invalid replacement changed serial to %d", got)
	}
}

func TestCertificateReloaderQUICHandshakeKeepsExistingConnection(t *testing.T) {
	first := makeTestServingCertificate(t, 21)
	second := makeTestServingCertificate(t, 22)
	files := newTestCertificateFiles(t, first)
	reloader, err := newCertificateReloader(files.certFile, files.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	startTestCertificateReloader(t, reloader)
	listener, err := quicGo.ListenAddr("127.0.0.1:0", &tls.Config{GetCertificate: reloader.getCertificate, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept(context.Background())
			if err != nil {
				return
			}
			<-conn.Context().Done()
		}
	}()
	pool := x509.NewCertPool()
	pool.AddCert(first.cert)
	pool.AddCert(second.cert)
	dial := func() (*quicGo.Conn, int64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := quicGo.DialAddr(ctx, listener.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "localhost", NextProtos: []string{"h3"}}, nil)
		if err != nil {
			return nil, 0, err
		}
		peers := conn.ConnectionState().TLS.PeerCertificates
		if len(peers) == 0 {
			conn.CloseWithError(0, "")
			return nil, 0, errors.New("no peer certificate")
		}
		return conn, peers[0].SerialNumber.Int64(), nil
	}
	oldConn, serial, err := dial()
	if err != nil || serial != 21 {
		t.Fatalf("initial serial = %d, err = %v", serial, err)
	}
	defer oldConn.CloseWithError(0, "")
	files.publish(t, second.certPEM, second.keyPEM)
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, serial, err := dial()
		if err == nil && serial == 22 {
			conn.CloseWithError(0, "")
			break
		}
		if conn != nil {
			conn.CloseWithError(0, "")
		}
		if time.Now().After(deadline) {
			t.Fatalf("new serial = %d, err = %v", serial, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-oldConn.Context().Done():
		t.Fatalf("certificate reload closed existing QUIC connection: %v", oldConn.Context().Err())
	default:
	}
}

func TestPublicHTTP3CertificateHotReload(t *testing.T) {
	first := makeTestServingCertificate(t, 31)
	second := makeTestServingCertificate(t, 32)
	files := newTestCertificateFiles(t, first)
	reloader, err := newCertificateReloader(files.certFile, files.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	startTestCertificateReloader(t, reloader)
	publicTLS, err := publicTLSConfig(&tls.Config{GetCertificate: reloader.getCertificate})
	if err != nil {
		t.Fatal(err)
	}
	serveErrors := make(chan error, 1)
	servers, err := startPublicServers("", "", "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }), publicTLS, serveErrors)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := servers.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	pool := x509.NewCertPool()
	pool.AddCert(first.cert)
	pool.AddCert(second.cert)
	serialFromRequest := func() (int64, error) {
		transport := &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}}
		defer transport.Close()
		response, err := transport.RoundTrip(mustHTTP3Request(t, "https://"+servers.http3Address+"/api/version"))
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		if response.TLS == nil || len(response.TLS.PeerCertificates) == 0 {
			return 0, errors.New("no peer certificate")
		}
		return response.TLS.PeerCertificates[0].SerialNumber.Int64(), nil
	}
	if serial, err := serialFromRequest(); err != nil || serial != 31 {
		t.Fatalf("initial H3 serial = %d, err = %v", serial, err)
	}
	files.publish(t, second.certPEM, second.keyPEM)
	deadline := time.Now().Add(5 * time.Second)
	for {
		serial, err := serialFromRequest()
		if err == nil && serial == 32 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reloaded H3 serial = %d, err = %v", serial, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func mustHTTP3Request(t *testing.T, url string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return request
}
