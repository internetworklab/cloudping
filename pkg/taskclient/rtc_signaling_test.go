package taskclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
)

func TestWebSocketSignalingUsesHTTP1OverTLS(t *testing.T) {
	protocols := make(chan string, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			protocols <- r.TLS.NegotiatedProtocol
		}
		connection, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}))
	defer server.Close()
	client, err := New(server.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SignalingTransport = SignalingTransportWSS
	client.InsecureSkipVerify = true
	signaling, err := client.dialRTCSignaling(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = signaling.Close()
	if protocol := <-protocols; protocol != "http/1.1" {
		t.Fatalf("WSS negotiated ALPN = %q, want http/1.1", protocol)
	}
}

func TestWebSocketSignalingURLDerivation(t *testing.T) {
	for _, hubURL := range []string{"https://hub.example", "https://hub.example/", "https://hub.example/api", "https://hub.example/api/"} {
		client, err := New(hubURL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		endpoint, err := client.webSocketSignalingURL()
		if err != nil {
			t.Fatal(err)
		}
		if endpoint != "wss://hub.example/api/ws" {
			t.Fatalf("derived WSS endpoint for %q = %q", hubURL, endpoint)
		}
	}
	client, err := New("https://hub.example/api", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.WebSocketSignalingURL = "https://hub.example/not-websocket"
	if _, err := client.webSocketSignalingURL(); err == nil {
		t.Fatal("HTTPS override was accepted as WebSocket signaling")
	}
}
