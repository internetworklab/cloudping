package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIPInfoRegisterLoadsClientICEConfiguration(t *testing.T) {
	t.Setenv("CLOUDPING_TEST_IPINFO_REGISTER_TOKEN", "provider-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rtc/ice-servers" || r.Header.Get("Authorization") != "Bearer provider-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ice_servers":[{"urls":["stun:stun.example.com:3478"]},{"urls":["turn:turn.example.com:3478?transport=udp"],"username":"test-user","credential":"test-password","credentialType":"password"}]}`))
	}))
	defer server.Close()
	cmd := &IPInfoRegisterCmd{HubURL: server.URL, JWTTokenFromEnvVar: "CLOUDPING_TEST_IPINFO_REGISTER_TOKEN", SignalingTimeout: 5 * time.Second}
	config, err := cmd.rtcConfiguration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Configuration.ICEServers) != 2 || config.Configuration.ICEServers[0].URLs[0] != "stun:stun.example.com:3478" || config.Configuration.ICEServers[1].URLs[0] != "turn:turn.example.com:3478?transport=udp" {
		t.Fatalf("provider client ICE = %+v", config.Configuration.ICEServers)
	}
	if config.Configuration.ICEServers[1].Username != "test-user" || config.Configuration.ICEServers[1].Credential != "test-password" || config.SignalingTimeout != 5*time.Second {
		t.Fatalf("provider ICE conversion = %+v", config.Configuration.ICEServers)
	}
}
