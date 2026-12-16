package handler

import (
	"log"
	"net/http"
	"sync"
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
	var writeMu sync.Mutex
	handler.control.OpenConnection(remoteKey, func(payload *pkgnodereg.MessagePayload) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return connection.WriteJSON(payload)
	})
	defer func() {
		_ = connection.Close()
		handler.control.CloseConnection(remoteKey)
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
			if err := handler.control.Send(remoteKey, response); err != nil {
				return
			}
		}
	}
}
