package nodereg

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/backhaul"
)

// ControlServer is shared by WSS and QUIC. Only control messages pass through
// it; probe business data is confined to the negotiated backhaul DataChannel.
type ControlServer struct {
	Registry          *ConnRegistry
	Backhaul          *backhaul.Hub
	ShouldValidateJWT bool
	JWTValidator      pkgauth.JWTValidator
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
				return nil, fmt.Errorf("agent registration token is required")
			}
			var err error
			claims, _, err = server.JWTValidator.ParseToken(ctx, *payload.Register.Token)
			if err != nil {
				return nil, fmt.Errorf("validate agent registration: %w", err)
			}
		}
		if err := server.Registry.Register(key, *payload.Register, claims); err != nil {
			return nil, err
		}
	}
	if payload.AttributesAnnouncement != nil {
		if err := server.Registry.SetAttributes(key, payload.AttributesAnnouncement); err != nil {
			return nil, err
		}
	}
	if payload.BackhaulOffer != nil {
		return server.answerOffer(ctx, key, *payload.BackhaulOffer)
	}
	if payload.BackhaulAnswer != nil {
		return nil, fmt.Errorf("agents must not send backhaul answers")
	}
	if payload.Echo != nil && payload.Echo.Direction == EchoDirectionC2S {
		if err := server.Registry.UpdateHeartbeat(key); err != nil {
			return nil, err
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
