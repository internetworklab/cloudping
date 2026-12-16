package nodereg

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
)

const (
	RoleAgent          = "agent"
	RoleIPInfoProvider = "ipinfo_provider"
)

// ControlServer is shared by WSS and QUIC. Only control messages pass through
// it; probe and IPInfo business data use their negotiated DataChannels.
type ControlServer struct {
	Registry          *ConnRegistry
	Backhaul          *backhaul.Hub
	IPInfoRegistry    *ipinfobackhaul.Registry
	IPInfoBackhaul    *ipinfobackhaul.Hub
	ShouldValidateJWT bool
	JWTValidator      pkgauth.JWTValidator
}

func (server *ControlServer) OpenConnection(key string) {
	if server.Registry != nil {
		server.Registry.OpenConnection(key)
	}
}

func (server *ControlServer) CloseConnection(key string) {
	if server.Registry != nil {
		server.Registry.CloseConnection(key)
	}
	if server.IPInfoRegistry != nil {
		server.IPInfoRegistry.CloseConnection(key)
	}
}

func (server *ControlServer) Handle(ctx context.Context, key string, raw []byte) (*MessagePayload, error) {
	if server == nil || server.Registry == nil {
		return nil, fmt.Errorf("connection registry is not configured")
	}
	var payload MessagePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode control message: %w", err)
	}
	if payload.Register != nil {
		var claims *jwt.RegisteredClaims
		if server.ShouldValidateJWT {
			if payload.Register.Token == nil || *payload.Register.Token == "" || server.JWTValidator == nil {
				return nil, fmt.Errorf("registration token is required")
			}
			var err error
			claims, _, err = server.JWTValidator.ParseToken(ctx, *payload.Register.Token)
			if err != nil {
				return nil, fmt.Errorf("validate registration: %w", err)
			}
		}
		switch payload.Register.Role {
		case "", RoleAgent:
			if err := server.Registry.Register(key, *payload.Register, claims); err != nil {
				return nil, err
			}
		case RoleIPInfoProvider:
			if server.IPInfoRegistry == nil {
				return nil, fmt.Errorf("IPInfo provider registration is unavailable")
			}
			// OpenConnection creates an agent placeholder before the role is
			// known. A provider must not remain visible in the agent registry.
			server.Registry.CloseConnection(key)
			providerName := payload.Register.ProviderName
			if providerName == "" {
				providerName = "auto"
			}
			if err := server.IPInfoRegistry.Register(key, payload.Register.NodeName, providerName); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported registration role")
		}
	}
	if payload.AttributesAnnouncement != nil {
		if server.IPInfoRegistry != nil && server.IPInfoRegistry.Registered(key) {
			return nil, fmt.Errorf("IPInfo providers cannot announce agent attributes")
		}
		if err := server.Registry.SetAttributes(key, payload.AttributesAnnouncement); err != nil {
			return nil, err
		}
	}
	if payload.BackhaulOffer != nil {
		return server.answerOffer(ctx, key, *payload.BackhaulOffer)
	}
	if payload.IPInfoOffer != nil {
		return server.answerIPInfoOffer(ctx, key, *payload.IPInfoOffer)
	}
	if payload.BackhaulAnswer != nil || payload.IPInfoAnswer != nil {
		return nil, fmt.Errorf("clients must not send data channel answers")
	}
	if payload.Echo != nil && payload.Echo.Direction == EchoDirectionC2S {
		if server.IPInfoRegistry == nil || !server.IPInfoRegistry.Registered(key) {
			if err := server.Registry.UpdateHeartbeat(key); err != nil {
				return nil, err
			}
		}
		return &MessagePayload{Echo: &EchoPayload{
			Direction: EchoDirectionS2C, CorrelationID: payload.Echo.CorrelationID,
			ServerTimestamp: uint64(time.Now().UnixMilli()), Timestamp: payload.Echo.Timestamp, SeqID: payload.Echo.SeqID,
		}}, nil
	}
	return nil, nil
}

func (server *ControlServer) answerOffer(ctx context.Context, key string, offer backhaul.Signal) (*MessagePayload, error) {
	reject := func(code string) (*MessagePayload, error) {
		return &MessagePayload{BackhaulError: &backhaul.SignalError{
			ProtocolVersion: backhaul.ProtocolVersion, SessionID: offer.SessionID, Code: code, Message: "the hub rejected the backhaul offer",
		}}, nil
	}
	var registered bool
	_, found := server.Registry.datastore.Get(key, func(value interface{}) error {
		entry := value.(*ConnRegistryData)
		registered = entry.NodeName != nil && entry.Attributes[AttributeKeyBackhaulProtocol] == backhaul.ProtocolVersion
		return nil
	})
	if !found || !registered {
		return reject("agent_not_ready")
	}
	if server.Backhaul == nil {
		return reject("backhaul_unavailable")
	}
	peer, answer, err := server.Backhaul.Answer(ctx, offer)
	if err != nil {
		return reject("invalid_offer")
	}
	if err := server.Registry.AttachBackhaul(key, peer); err != nil {
		peer.Close()
		return reject("agent_not_ready")
	}
	return &MessagePayload{BackhaulAnswer: answer}, nil
}

func (server *ControlServer) answerIPInfoOffer(ctx context.Context, key string, offer ipinfobackhaul.Signal) (*MessagePayload, error) {
	reject := func(code string) (*MessagePayload, error) {
		return &MessagePayload{IPInfoError: &ipinfobackhaul.SignalError{
			ProtocolVersion: ipinfobackhaul.ProtocolVersion, SessionID: offer.SessionID, Code: code, Message: "the hub rejected the IPInfo offer",
		}}, nil
	}
	if server.IPInfoRegistry == nil || !server.IPInfoRegistry.Registered(key) {
		return reject("provider_not_ready")
	}
	if server.IPInfoBackhaul == nil {
		return reject("ipinfo_unavailable")
	}
	peer, answer, err := server.IPInfoBackhaul.Answer(ctx, offer)
	if err != nil {
		return reject("invalid_offer")
	}
	if err := server.IPInfoRegistry.Attach(key, peer); err != nil {
		peer.Close()
		return reject("provider_not_ready")
	}
	return &MessagePayload{IPInfoAnswer: answer}, nil
}
