package hubconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

const (
	ICEConfigSchemaVersion = "1.0"
	CredentialTypePassword = "password"
	MaxICEServersPerSide   = 64
	MaxURLsPerServer       = 16
	MaxOriginsPerServer    = 64
	MaxICEURLBytes         = 2048
	MaxICECredentialBytes  = 4096
)

// ICEServer extends the browser RTCIceServer shape with optional client-side
// origin visibility. Origins are never included in Public().
type ICEServer struct {
	URLs           []string `json:"urls" bson:"urls"`
	Username       string   `json:"username,omitempty" bson:"username,omitempty"`
	Credential     string   `json:"credential,omitempty" bson:"credential,omitempty"`
	CredentialType string   `json:"credentialType,omitempty" bson:"credential_type,omitempty"`
	Priority       int      `json:"priority,omitempty" bson:"priority,omitempty"`
	Origins        []string `json:"origins,omitempty" bson:"origins,omitempty"`
}

func (s *ICEServer) UnmarshalJSON(data []byte) error {
	var raw struct {
		URLs           json.RawMessage `json:"urls"`
		Username       string          `json:"username"`
		Credential     string          `json:"credential"`
		CredentialType string          `json:"credentialType"`
		Priority       int             `json:"priority"`
		Origins        []string        `json:"origins"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	if len(raw.URLs) == 0 {
		return fmt.Errorf("urls is required")
	}
	var urls []string
	if err := json.Unmarshal(raw.URLs, &urls); err != nil {
		var single string
		if stringErr := json.Unmarshal(raw.URLs, &single); stringErr != nil {
			return fmt.Errorf("urls must be a string or string array")
		}
		urls = []string{single}
	}
	*s = ICEServer{URLs: urls, Username: raw.Username, Credential: raw.Credential, CredentialType: raw.CredentialType, Priority: raw.Priority, Origins: raw.Origins}
	return nil
}

// PublicICEServer is directly consumable by RTCPeerConnection. Internal origin
// rules and server-side configuration cannot leak through this DTO.
type PublicICEServer struct {
	URLs           []string `json:"urls"`
	Username       string   `json:"username,omitempty"`
	Credential     string   `json:"credential,omitempty"`
	CredentialType string   `json:"credentialType"`
}

func (s ICEServer) Public() PublicICEServer {
	return PublicICEServer{URLs: append([]string(nil), s.URLs...), Username: s.Username, Credential: s.Credential, CredentialType: CredentialTypePassword}
}

type ICEConfig struct {
	Server []ICEServer `json:"server" bson:"server"`
	Client []ICEServer `json:"client" bson:"client"`
}

type Origin struct {
	Scheme string
	Host   string
	Port   uint16
}

func (o Origin) String() string {
	return o.CanonicalString()
}

// CanonicalString emits an explicit port and brackets IPv6 hosts.
func (o Origin) CanonicalString() string {
	host := o.Host
	if strings.Contains(host, ":") {
		return o.Scheme + "://[" + host + "]:" + strconv.Itoa(int(o.Port))
	}
	return o.Scheme + "://" + host + ":" + strconv.Itoa(int(o.Port))
}

func ParseOrigin(raw string) (Origin, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || raw == "null" || strings.ContainsAny(raw, " \t\r\n,") {
		return Origin{}, fmt.Errorf("origin must be one serialized http(s) origin")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.HasSuffix(u.Host, ":") {
		return Origin{}, fmt.Errorf("origin must contain only scheme, host and optional port")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return Origin{}, fmt.Errorf("origin scheme must be http or https")
	}
	port := uint16(80)
	if scheme == "https" {
		port = 443
	}
	if value := u.Port(); value != "" {
		parsed, err := strconv.ParseUint(value, 10, 16)
		if err != nil || parsed == 0 {
			return Origin{}, fmt.Errorf("origin port must be between 1 and 65535")
		}
		port = uint16(parsed)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return Origin{}, fmt.Errorf("origin host is required")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return Origin{}, fmt.Errorf("origin IP zones are not supported")
		}
		host = addr.Unmap().String()
	} else {
		host, err = idna.Lookup.ToASCII(host)
		if err != nil || len(host) > 253 {
			return Origin{}, fmt.Errorf("origin host is not a valid DNS name or IP address")
		}
	}
	return Origin{Scheme: scheme, Host: host, Port: port}, nil
}

func NormalizeICEConfig(input ICEConfig) (ICEConfig, error) {
	if len(input.Server) > MaxICEServersPerSide || len(input.Client) > MaxICEServersPerSide {
		return ICEConfig{}, fmt.Errorf("each ICE server side supports at most %d entries", MaxICEServersPerSide)
	}
	output := ICEConfig{Server: make([]ICEServer, 0, len(input.Server)), Client: make([]ICEServer, 0, len(input.Client))}
	sides := []struct {
		name    string
		servers []ICEServer
	}{{"server", input.Server}, {"client", input.Client}}
	for _, side := range sides {
		for i, server := range side.servers {
			normalized, err := normalizeICEServer(server)
			if err != nil {
				return ICEConfig{}, fmt.Errorf("%s ICE server %d: %w", side.name, i, err)
			}
			if side.name == "server" && len(normalized.Origins) != 0 {
				return ICEConfig{}, fmt.Errorf("server ICE server %d: origins are only valid for client-side entries", i)
			}
			if side.name == "server" {
				output.Server = append(output.Server, normalized)
			} else {
				output.Client = append(output.Client, normalized)
			}
		}
	}
	sort.SliceStable(output.Server, func(i, j int) bool { return output.Server[i].Priority < output.Server[j].Priority })
	sort.SliceStable(output.Client, func(i, j int) bool { return output.Client[i].Priority < output.Client[j].Priority })
	return output, nil
}

func normalizeICEURL(raw string) (normalized string, turn bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > MaxICEURLBytes {
		return "", false, fmt.Errorf("ICE URL is empty or too large")
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 0 {
		return "", false, fmt.Errorf("ICE URL scheme is required")
	}
	scheme := strings.ToLower(trimmed[:colon])
	switch scheme {
	case "turn", "turns":
		turn = true
	case "stun", "stuns":
	default:
		return "", false, fmt.Errorf("ICE URL scheme must be stun, stuns, turn or turns")
	}
	authority := trimmed[colon+1:]
	u, parseErr := url.Parse("ice://" + authority)
	if parseErr != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.Fragment != "" || strings.Contains(authority, "/") {
		return "", false, fmt.Errorf("ICE URL must be a valid STUN/TURN URL without userinfo, path or fragment")
	}
	return scheme + ":" + authority, turn, nil
}

func normalizeICEServer(input ICEServer) (ICEServer, error) {
	if len(input.URLs) == 0 || len(input.URLs) > MaxURLsPerServer || len(input.Origins) > MaxOriginsPerServer {
		return ICEServer{}, fmt.Errorf("urls must contain 1 to %d entries and origins at most %d", MaxURLsPerServer, MaxOriginsPerServer)
	}
	if len(input.Username) > MaxICECredentialBytes || len(input.Credential) > MaxICECredentialBytes {
		return ICEServer{}, fmt.Errorf("username and credential exceed size limits")
	}
	credentialType := input.CredentialType
	if credentialType == "" {
		credentialType = CredentialTypePassword
	}
	if credentialType != CredentialTypePassword {
		return ICEServer{}, fmt.Errorf("only credentialType password is supported")
	}
	priority := input.Priority
	if priority == 0 {
		priority = 100
	}
	if priority < 1 || priority > 65535 {
		return ICEServer{}, fmt.Errorf("priority must be between 1 and 65535")
	}
	output := ICEServer{Username: input.Username, Credential: input.Credential, CredentialType: credentialType, Priority: priority, URLs: make([]string, 0, len(input.URLs)), Origins: make([]string, 0, len(input.Origins))}
	seenURLs := make(map[string]struct{}, len(input.URLs))
	hasTurn := false
	for _, rawURL := range input.URLs {
		normalizedURL, turn, err := normalizeICEURL(rawURL)
		if err != nil {
			return ICEServer{}, err
		}
		hasTurn = hasTurn || turn
		if _, ok := seenURLs[normalizedURL]; ok {
			continue
		}
		seenURLs[normalizedURL] = struct{}{}
		output.URLs = append(output.URLs, normalizedURL)
	}
	if hasTurn && (output.Username == "" || output.Credential == "") {
		return ICEServer{}, fmt.Errorf("TURN URLs require both username and credential")
	}
	seenOrigins := make(map[string]struct{}, len(input.Origins))
	for _, rawOrigin := range input.Origins {
		origin, err := ParseOrigin(rawOrigin)
		if err != nil {
			return ICEServer{}, fmt.Errorf("invalid origin: %w", err)
		}
		canonical := origin.CanonicalString()
		if _, ok := seenOrigins[canonical]; ok {
			continue
		}
		seenOrigins[canonical] = struct{}{}
		output.Origins = append(output.Origins, canonical)
	}
	return output, nil
}

// FilterClientICEServers applies origin visibility. A nil origin (missing or
// null Origin header) receives global entries only.
func FilterClientICEServers(servers []ICEServer, origin *Origin) ([]ICEServer, error) {
	filtered := make([]ICEServer, 0)
	for _, server := range servers {
		if len(server.Origins) == 0 {
			filtered = append(filtered, cloneICEServer(server))
			continue
		}
		if origin == nil {
			continue
		}
		for _, rawOrigin := range server.Origins {
			allowed, err := ParseOrigin(rawOrigin)
			if err != nil {
				return nil, fmt.Errorf("stored ICE origin is invalid: %w", err)
			}
			if allowed == *origin {
				filtered = append(filtered, cloneICEServer(server))
				break
			}
		}
	}
	return filtered, nil
}

func cloneICEServer(server ICEServer) ICEServer {
	server.URLs = append([]string(nil), server.URLs...)
	server.Origins = append([]string(nil), server.Origins...)
	return server
}

func DecodeICEConfig(data []byte) (ICEConfig, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config ICEConfig
	if err := decoder.Decode(&config); err != nil {
		return ICEConfig{}, fmt.Errorf("decode ICE config: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ICEConfig{}, fmt.Errorf("ICE config must contain exactly one JSON value")
	}
	return NormalizeICEConfig(config)
}
