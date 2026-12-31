package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"

	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/webtransport-go"
)

type publicServerGroup struct {
	httpServers         []*http.Server
	webTransportServers []*webtransport.Server
	listeners           []net.Listener
	packetConns         []net.PacketConn
	errors              chan<- error
	done                chan struct{}
	closeOnce           sync.Once
	wg                  sync.WaitGroup

	httpAddress  string
	httpsAddress string
	http3Address string
}

func publicTLSConfig(private *tls.Config) (*tls.Config, error) {
	if private == nil || (len(private.Certificates) == 0 && private.GetCertificate == nil) {
		return nil, fmt.Errorf("public HTTPS and HTTP/3 require --server-cert and --server-cert-key")
	}
	public := private.Clone()
	public.ClientAuth = tls.NoClientCert
	public.ClientCAs = nil
	public.InsecureSkipVerify = false
	public.NextProtos = []string{"h3", "h2", "http/1.1"}
	return public, nil
}

func startPublicServers(
	httpAddress, httpsAddress, http3Address string,
	handler http.Handler,
	tlsConfig *tls.Config,
	serveErrors chan<- error,
	webTransportServers ...*webtransport.Server,
) (*publicServerGroup, error) {
	group := &publicServerGroup{errors: serveErrors, done: make(chan struct{})}
	cleanupOnError := func(err error) (*publicServerGroup, error) {
		group.closeSockets()
		return nil, err
	}
	if (httpsAddress != "" || http3Address != "") && tlsConfig == nil {
		return nil, fmt.Errorf("public HTTPS and HTTP/3 require a TLS configuration")
	}

	if httpAddress != "" {
		listener, err := net.Listen("tcp", httpAddress)
		if err != nil {
			return cleanupOnError(fmt.Errorf("listen for public HTTP on %s: %w", httpAddress, err))
		}
		group.listeners = append(group.listeners, listener)
		group.httpAddress = listener.Addr().String()
		server := &http.Server{Handler: handler}
		group.httpServers = append(group.httpServers, server)
		group.serve("public HTTP", func() error { return server.Serve(listener) })
		log.Printf("Listening on %s for public HTTP", listener.Addr())
	}

	if httpsAddress != "" {
		listener, err := net.Listen("tcp", httpsAddress)
		if err != nil {
			return cleanupOnError(fmt.Errorf("listen for public HTTPS on %s: %w", httpsAddress, err))
		}
		httpsTLS := tlsConfig.Clone()
		httpsTLS.ClientAuth = tls.NoClientCert
		httpsTLS.ClientCAs = nil
		httpsTLS.NextProtos = []string{"h2", "http/1.1"}
		tlsListener := tls.NewListener(listener, httpsTLS)
		group.listeners = append(group.listeners, tlsListener)
		group.httpsAddress = listener.Addr().String()
		server := &http.Server{Handler: handler, TLSConfig: httpsTLS}
		group.httpServers = append(group.httpServers, server)
		group.serve("public HTTPS", func() error { return server.Serve(tlsListener) })
		log.Printf("Listening on %s for public HTTPS", listener.Addr())
	}

	if http3Address != "" {
		packetConn, err := net.ListenPacket("udp", http3Address)
		if err != nil {
			return cleanupOnError(fmt.Errorf("listen for public HTTP/3 on %s: %w", http3Address, err))
		}
		h3TLS := tlsConfig.Clone()
		h3TLS.ClientAuth = tls.NoClientCert
		h3TLS.ClientCAs = nil
		h3TLS.NextProtos = []string{"h3"}
		var server *webtransport.Server
		if len(webTransportServers) > 0 && webTransportServers[0] != nil {
			server = webTransportServers[0]
			if server.H3 == nil {
				server.H3 = &http3.Server{}
			}
		} else {
			server = &webtransport.Server{H3: &http3.Server{}}
		}
		server.H3.Handler = handler
		server.H3.TLSConfig = h3TLS
		webtransport.ConfigureHTTP3Server(server.H3)
		group.webTransportServers = append(group.webTransportServers, server)
		group.packetConns = append(group.packetConns, packetConn)
		group.http3Address = packetConn.LocalAddr().String()
		group.serve("public HTTP/3", func() error { return server.Serve(packetConn) })
		log.Printf("Listening on %s for public HTTP/3 over UDP", packetConn.LocalAddr())
	}
	return group, nil
}

func (group *publicServerGroup) serve(name string, serve func() error) {
	group.wg.Add(1)
	go func() {
		defer group.wg.Done()
		if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			select {
			case group.errors <- fmt.Errorf("serve %s: %w", name, err):
			case <-group.done:
			}
		}
	}()
}

func (group *publicServerGroup) closeSockets() {
	for _, listener := range group.listeners {
		_ = listener.Close()
	}
	for _, packetConn := range group.packetConns {
		_ = packetConn.Close()
	}
}

func (group *publicServerGroup) Close(ctx context.Context) error {
	if group == nil {
		return nil
	}
	group.closeOnce.Do(func() { close(group.done) })
	var result error
	for _, server := range group.httpServers {
		if err := server.Shutdown(ctx); err != nil {
			result = errors.Join(result, err)
		}
	}
	for _, server := range group.webTransportServers {
		closed := make(chan error, 1)
		go func() { closed <- server.Close() }()
		select {
		case err := <-closed:
			result = errors.Join(result, err)
		case <-ctx.Done():
			result = errors.Join(result, ctx.Err())
		}
	}
	group.closeSockets()
	waited := make(chan struct{})
	go func() {
		group.wg.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-ctx.Done():
		result = errors.Join(result, ctx.Err())
	}
	return result
}
