package taskclient

import (
	"context"
	"fmt"
	"net/http"

	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/pion/webrtc/v4"
)

// ICEServers returns the authenticated, origin-filtered client-side ICE
// configuration. Credentials are used in memory and are never logged.
func (client *Client) ICEServers(ctx context.Context) ([]webrtc.ICEServer, error) {
	var response struct {
		Servers []hubconfig.PublicICEServer `json:"ice_servers"`
	}
	if _, err := client.doJSON(ctx, http.MethodGet, "/v1/rtc/ice-servers", nil, &response, nil); err != nil {
		return nil, fmt.Errorf("get client ICE servers: %w", err)
	}
	servers := make([]webrtc.ICEServer, 0, len(response.Servers))
	for _, server := range response.Servers {
		if server.CredentialType != "" && server.CredentialType != hubconfig.CredentialTypePassword {
			return nil, fmt.Errorf("hub returned unsupported ICE credential type %q", server.CredentialType)
		}
		servers = append(servers, webrtc.ICEServer{
			URLs: append([]string(nil), server.URLs...), Username: server.Username,
			Credential: server.Credential, CredentialType: webrtc.ICECredentialTypePassword,
		})
	}
	return servers, nil
}
