package handler

import (
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/quic-go/webtransport-go"
)

// WebTransportHandler carries the same control messages as WebSocket and QUIC.
// Task events themselves never use this connection; they stay on DataChannel.
type WebTransportHandler struct {
	Server  *webtransport.Server
	Control *pkgnodereg.ControlServer
	Timeout time.Duration
}

func (handler *WebTransportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if handler.Server == nil || handler.Control == nil {
		http.Error(w, "WebTransport signaling is unavailable", http.StatusServiceUnavailable)
		return
	}
	session, err := handler.Server.Upgrade(w, r)
	if err != nil {
		log.Printf("Failed to upgrade WebTransport signaling: %v", err)
		return
	}
	defer session.CloseWithError(0, "Task signaling complete")
	stream, err := session.AcceptStream(session.Context())
	if err != nil {
		return
	}
	defer stream.Close()
	remoteKey := uuid.NewString()
	defer handler.Control.CloseConnection(remoteKey)
	if err := serveControlJSONStream(session.Context(), handler.Control, remoteKey, stream, handler.Timeout); err != nil {
		log.Printf("WebTransport control failed: %v", err)
	}
}
