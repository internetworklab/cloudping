// Package hubrtc contains the hub-side WebRTC network configuration shared by
// task subscriptions, agent backhaul, and IPInfo provider sessions.
package hubrtc

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// NewUDPMux listens on one UDP socket for every hub WebRTC session and advertises
// the configured public addresses as host candidates. The external hostPort must
// use the same port as listenAddress. Closing the returned mux closes the socket.
func NewUDPMux(listenAddress string, publicIPs []string) (webrtc.SettingEngine, *ice.UniversalUDPMuxDefault, error) {
	var settings webrtc.SettingEngine
	if strings.TrimSpace(listenAddress) == "" {
		return settings, nil, fmt.Errorf("WebRTC UDP mux listen address is required")
	}
	addresses, err := normalizePublicIPs(publicIPs)
	if err != nil {
		return settings, nil, err
	}
	listen, err := net.ResolveUDPAddr("udp", listenAddress)
	if err != nil {
		return settings, nil, fmt.Errorf("resolve WebRTC UDP mux listen address: %w", err)
	}
	if listen.Port == 0 {
		return settings, nil, fmt.Errorf("WebRTC UDP mux listen port must be fixed and non-zero")
	}
	connection, err := net.ListenUDP("udp", listen)
	if err != nil {
		return settings, nil, fmt.Errorf("listen for WebRTC UDP mux traffic: %w", err)
	}
	mux := ice.NewUniversalUDPMuxDefault(ice.UniversalUDPMuxParams{UDPConn: connection})
	settings.SetICEUDPMux(mux)
	settings.SetNAT1To1IPs(addresses, webrtc.ICECandidateTypeHost)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	if err := settings.SetAnsweringDTLSRole(webrtc.DTLSRoleServer); err != nil {
		_ = mux.Close()
		return webrtc.SettingEngine{}, nil, fmt.Errorf("configure hub DTLS server role: %w", err)
	}
	return settings, mux, nil
}

func normalizePublicIPs(input []string) ([]string, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("at least one WebRTC public IP is required")
	}
	output := make([]string, 0, len(input))
	seen := make(map[netip.Addr]struct{}, len(input))
	for _, raw := range input {
		address, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || address.Zone() != "" || address.IsUnspecified() || address.IsMulticast() {
			return nil, fmt.Errorf("invalid WebRTC public IP %q", raw)
		}
		address = address.Unmap()
		if _, exists := seen[address]; exists {
			continue
		}
		seen[address] = struct{}{}
		output = append(output, address.String())
	}
	return output, nil
}
