package handler

import (
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
)

type WebsocketHandler struct {
	upgrader *websocket.Upgrader
	control  *pkgnodereg.ControlServer
	timeout  time.Duration
}

func NewWebsocketHandler(upgrader *websocket.Upgrader, control *pkgnodereg.ControlServer, timeout time.Duration) *WebsocketHandler {
	return &WebsocketHandler{upgrader: upgrader, control: control, timeout: timeout}
}

func (handler *WebsocketHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	connection, err := handler.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Failed to upgrade agent WebSocket: %v", err)
		return
	}
	remoteKey := uuid.NewString()
	handler.control.Registry.OpenConnection(remoteKey)
	defer func() {
		_ = connection.Close()
		handler.control.Registry.CloseConnection(remoteKey)
	}()
	for {
		if handler.timeout > 0 {
			_ = connection.SetReadDeadline(time.Now().Add(handler.timeout))
		}
		messageType, raw, err := connection.ReadMessage()
		if err != nil {
			return
		}
		if messageType != websocket.TextMessage {
			continue
		}
		response, err := handler.control.Handle(r.Context(), remoteKey, raw)
		if err != nil {
			log.Printf("Agent WebSocket control failed: %v", err)
			return
		}
		if response != nil {
			if err := connection.WriteJSON(response); err != nil {
				return
			}
		}
	}
}
