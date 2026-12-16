package taskclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"sync"

	"github.com/internetworklab/cloudping/pkg/utils"
	quicGo "github.com/quic-go/quic-go"
)

type rtcSignaling struct {
	connection *quicGo.Conn
	stream     *quicGo.Stream
	decoder    *json.Decoder
	writeMu    sync.Mutex
}

func (c *Client) dialRTCSignaling(ctx context.Context) (*rtcSignaling, error) {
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
	roots, err := utils.LoadSystemCAPool()
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{RootCAs: roots, ServerName: serverName, InsecureSkipVerify: c.InsecureSkipVerify, NextProtos: []string{"h3"}}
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
	return &rtcSignaling{connection: connection, stream: stream, decoder: json.NewDecoder(stream)}, nil
}

func (s *rtcSignaling) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return json.NewEncoder(s.stream).Encode(value)
}

func (s *rtcSignaling) read(destination any) error {
	return s.decoder.Decode(destination)
}

func (s *rtcSignaling) Close() error {
	_ = s.stream.Close()
	return s.connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "Task signaling complete")
}
