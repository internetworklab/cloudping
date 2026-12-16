package taskclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/utils"
	quicGo "github.com/quic-go/quic-go"
)

type SignalingTransport string

const (
	SignalingTransportQUIC SignalingTransport = "quic"
	SignalingTransportWSS  SignalingTransport = "wss"
)

type rtcSignaling interface {
	write(any) error
	read(any) error
	Close() error
	transport() SignalingTransport
}

type quicRTCSignaling struct {
	connection *quicGo.Conn
	stream     *quicGo.Stream
	decoder    *json.Decoder
	writeMu    sync.Mutex
}

func (s *quicRTCSignaling) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return json.NewEncoder(s.stream).Encode(value)
}

func (s *quicRTCSignaling) read(destination any) error {
	return s.decoder.Decode(destination)
}

func (s *quicRTCSignaling) Close() error {
	_ = s.stream.Close()
	return s.connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "Task signaling complete")
}

func (s *quicRTCSignaling) transport() SignalingTransport { return SignalingTransportQUIC }

type webSocketRTCSignaling struct {
	connection *websocket.Conn
	writeMu    sync.Mutex
}

func (s *webSocketRTCSignaling) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.connection.WriteJSON(value)
}

func (s *webSocketRTCSignaling) read(destination any) error {
	return s.connection.ReadJSON(destination)
}

func (s *webSocketRTCSignaling) Close() error { return s.connection.Close() }

func (s *webSocketRTCSignaling) transport() SignalingTransport { return SignalingTransportWSS }

func (c *Client) dialRTCSignaling(ctx context.Context) (rtcSignaling, error) {
	switch c.SignalingTransport {
	case "", SignalingTransportQUIC:
		return c.dialQUICRTCSignaling(ctx)
	case SignalingTransportWSS:
		return c.dialWebSocketRTCSignaling(ctx)
	default:
		return nil, fmt.Errorf("unsupported Task signaling transport %q", c.SignalingTransport)
	}
}

func (c *Client) controlTLSConfig(serverName string) (*tls.Config, error) {
	roots, err := utils.LoadSystemCAPool()
	if err != nil {
		return nil, err
	}
	return &tls.Config{RootCAs: roots, ServerName: serverName, InsecureSkipVerify: c.InsecureSkipVerify}, nil
}

func (c *Client) dialQUICRTCSignaling(ctx context.Context) (rtcSignaling, error) {
	address := c.QUICServerAddress
	serverName := ""
	if c.baseURL != nil {
		serverName = c.baseURL.Hostname()
		if address == "" {
			address = net.JoinHostPort(c.baseURL.Hostname(), "18448")
		}
	}
	if address == "" {
		return nil, fmt.Errorf("QUIC signaling address is required")
	}
	tlsConfig, err := c.controlTLSConfig(serverName)
	if err != nil {
		return nil, err
	}
	tlsConfig.NextProtos = []string{"h3"}
	dial := c.QUICDial
	if dial == nil {
		dial = func(ctx context.Context, address string, tlsConfig *tls.Config) (*quicGo.Conn, error) {
			return quicGo.DialAddr(ctx, address, tlsConfig, nil)
		}
	}
	connection, err := dial(ctx, address, tlsConfig)
	if err != nil {
		return nil, fmt.Errorf("dial Task QUIC signaling: %w", err)
	}
	stream, err := connection.OpenStreamSync(ctx)
	if err != nil {
		_ = connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "open Task signaling stream failed")
		return nil, fmt.Errorf("open Task QUIC signaling stream: %w", err)
	}
	return &quicRTCSignaling{connection: connection, stream: stream, decoder: json.NewDecoder(stream)}, nil
}

func (c *Client) webSocketSignalingURL() (string, error) {
	if override := strings.TrimSpace(c.WebSocketSignalingURL); override != "" {
		parsed, err := url.Parse(override)
		if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" {
			return "", fmt.Errorf("WebSocket signaling URL must be an absolute ws:// or wss:// URL")
		}
		return parsed.String(), nil
	}
	if c.baseURL == nil {
		return "", fmt.Errorf("hub URL is required to derive WSS signaling")
	}
	parsed := *c.baseURL
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", fmt.Errorf("hub URL must use http or https to derive WSS signaling")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/ws"
	return parsed.String(), nil
}

func (c *Client) dialWebSocketRTCSignaling(ctx context.Context) (rtcSignaling, error) {
	endpoint, err := c.webSocketSignalingURL()
	if err != nil {
		return nil, err
	}
	parsed, _ := url.Parse(endpoint)
	tlsConfig, err := c.controlTLSConfig(parsed.Hostname())
	if err != nil {
		return nil, err
	}
	tlsConfig.NextProtos = []string{"http/1.1"}
	dialer := &websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 45 * time.Second, TLSClientConfig: tlsConfig}
	headers := make(http.Header)
	if c.token != "" {
		headers.Set("Authorization", "Bearer "+c.token)
	}
	connection, response, err := dialer.DialContext(ctx, endpoint, headers)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("dial Task WSS signaling: %w", err)
	}
	return &webSocketRTCSignaling{connection: connection}, nil
}
