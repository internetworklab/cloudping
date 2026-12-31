package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	quicGo "github.com/quic-go/quic-go"
)

type QUICHandler struct {
	Control  *pkgnodereg.ControlServer
	Timeout  time.Duration
	Listener *quicGo.Listener
}

func (handler *QUICHandler) Serve() {
	log.Printf("Serving QUIC agent control listener on %s", handler.Listener.Addr())
	for {
		connection, err := handler.Listener.Accept(context.Background())
		if err != nil {
			return
		}
		go handler.Handle(connection, uuid.NewString())
	}
}

func (handler *QUICHandler) Handle(connection *quicGo.Conn, remoteKey string) {
	defer func() {
		_ = connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "hub closed control connection")
		handler.Control.CloseConnection(remoteKey)
	}()
	streamErrors := make(chan error, 1)
	for {
		stream, err := connection.AcceptStream(connection.Context())
		if err != nil {
			return
		}
		go func() {
			defer stream.Close()
			if err := handler.serveStream(connection, remoteKey, stream); err != nil {
				select {
				case streamErrors <- err:
				default:
				}
				_ = connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "control stream failed")
			}
		}()
		select {
		case err := <-streamErrors:
			log.Printf("Agent QUIC control failed: %v", err)
			return
		default:
		}
	}
}

func (handler *QUICHandler) serveStream(connection *quicGo.Conn, remoteKey string, stream *quicGo.Stream) error {
	return serveControlJSONStream(connection.Context(), handler.Control, remoteKey, stream, handler.Timeout)
}

type controlJSONStream interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
}

func serveControlJSONStream(ctx context.Context, control *pkgnodereg.ControlServer, remoteKey string, stream controlJSONStream, timeout time.Duration) error {
	decoder := json.NewDecoder(stream)
	encoder := json.NewEncoder(stream)
	var writeMu sync.Mutex
	control.OpenConnection(remoteKey, func(payload *pkgnodereg.MessagePayload) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return encoder.Encode(payload)
	})
	for {
		if timeout > 0 {
			_ = stream.SetReadDeadline(time.Now().Add(timeout))
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return fmt.Errorf("read agent control message: %w", err)
		}
		response, err := control.Handle(ctx, remoteKey, raw)
		if err != nil {
			return err
		}
		if response != nil {
			if err := control.Send(remoteKey, response); err != nil {
				return fmt.Errorf("write agent control response: %w", err)
			}
		}
	}
}
