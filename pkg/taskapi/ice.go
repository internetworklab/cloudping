package taskapi

import (
	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/pion/webrtc/v4"
)

func ToPionICEServers(servers []hubconfig.ICEServer) []webrtc.ICEServer {
	converted := make([]webrtc.ICEServer, 0, len(servers))
	for _, server := range servers {
		converted = append(converted, webrtc.ICEServer{
			URLs: append([]string(nil), server.URLs...), Username: server.Username, Credential: server.Credential,
			CredentialType: webrtc.ICECredentialTypePassword,
		})
	}
	return converted
}
