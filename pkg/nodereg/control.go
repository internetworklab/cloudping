package nodereg

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const (
	RoleAgent          = "agent"
	RoleIPInfoProvider = "ipinfo_provider"
)

type ControlSender func(*MessagePayload) error

type TaskSignaling interface {
	AnswerTaskOffer(ctx context.Context, subject string, offer datachannel.SubscriptionOffer) (datachannel.CandidateSource, *datachannel.Signal, error)
	AddTaskCandidate(sessionID string, signal datachannel.CandidateSignal) error
	CloseTaskSession(sessionID string)
}

// ControlServer is shared by WSS and QUIC. Only control messages pass through
// it; probe and IPInfo business data use their negotiated DataChannels.
type ControlServer struct {
	Registry          *ConnRegistry
	Backhaul          *backhaul.Hub
	IPInfoRegistry    *ipinfobackhaul.Registry
	IPInfoBackhaul    *ipinfobackhaul.Hub
	ShouldValidateJWT bool
	JWTValidator      pkgauth.JWTValidator
	TaskSignaling     TaskSignaling

	sendersMu           sync.RWMutex
	senders             map[string]ControlSender
	taskSessions        map[string]string
	taskCandidateStarts map[string]func()
}

func (server *ControlServer) OpenConnection(key string, sender ControlSender) {
	if server.Registry != nil {
		server.Registry.OpenConnection(key)
	}
	server.sendersMu.Lock()
	if server.senders == nil {
		server.senders = make(map[string]ControlSender)
	}
	server.senders[key] = sender
	server.sendersMu.Unlock()
}

func (server *ControlServer) CloseConnection(key string) {
	server.sendersMu.Lock()
	delete(server.senders, key)
	delete(server.taskSessions, key)
	delete(server.taskCandidateStarts, key)
	server.sendersMu.Unlock()
	if server.Registry != nil {
		server.Registry.CloseConnection(key)
	}
	if server.IPInfoRegistry != nil {
		server.IPInfoRegistry.CloseConnection(key)
	}
}

func (server *ControlServer) Send(key string, payload *MessagePayload) error {
	if payload == nil {
		return nil
	}
	server.sendersMu.RLock()
	sender := server.senders[key]
	server.sendersMu.RUnlock()
	if sender == nil {
		return fmt.Errorf("control connection is not available")
	}
	if err := sender(payload); err != nil {
		return err
	}
	if payload.TaskAnswer != nil {
		server.sendersMu.Lock()
		start := server.taskCandidateStarts[key]
		delete(server.taskCandidateStarts, key)
		server.sendersMu.Unlock()
		if start != nil {
			start()
		}
	}
	return nil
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
	if payload.TaskOffer != nil {
		return server.answerTaskOffer(ctx, key, *payload.TaskOffer)
	}
	if payload.TaskCandidate != nil {
		server.sendersMu.RLock()
		sessionID := server.taskSessions[key]
		server.sendersMu.RUnlock()
		if sessionID == "" || server.TaskSignaling == nil {
			return nil, fmt.Errorf("task candidate has no active session")
		}
		if err := server.TaskSignaling.AddTaskCandidate(sessionID, *payload.TaskCandidate); err != nil {
			return nil, err
		}
	}
	if payload.BackhaulOffer != nil {
		return server.answerOffer(ctx, key, *payload.BackhaulOffer)
	}
	if payload.IPInfoOffer != nil {
		return server.answerIPInfoOffer(ctx, key, *payload.IPInfoOffer)
	}
	if payload.BackhaulCandidate != nil {
		peer := server.backhaulPeer(key)
		if peer == nil {
			return nil, fmt.Errorf("backhaul candidate has no active session")
		}
		if err := peer.AddCandidate(*payload.BackhaulCandidate); err != nil {
			return nil, err
		}
	}
	if payload.IPInfoCandidate != nil {
		if server.IPInfoRegistry == nil {
			return nil, fmt.Errorf("IPInfo candidate has no active registry")
		}
		peer := server.IPInfoRegistry.Peer(key)
		if peer == nil {
			return nil, fmt.Errorf("IPInfo candidate has no active session")
		}
		if err := peer.AddCandidate(*payload.IPInfoCandidate); err != nil {
			return nil, err
		}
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

func (server *ControlServer) answerTaskOffer(ctx context.Context, key string, offer datachannel.SubscriptionOffer) (*MessagePayload, error) {
	reject := func(code string) (*MessagePayload, error) {
		return &MessagePayload{TaskError: &datachannel.SignalError{
			ProtocolVersion: "1.0", SessionID: offer.SessionID, Code: code, Message: "the hub rejected the Task RTC offer",
		}}, nil
	}
	if server.TaskSignaling == nil {
		return reject("task_rtc_unavailable")
	}
	subject, _ := ctx.Value(pkgutils.CtxKeySubjectId).(string)
	if subject == "" {
		if offer.Token == nil || *offer.Token == "" || server.JWTValidator == nil {
			return reject("authentication_required")
		}
		claims, _, err := server.JWTValidator.ParseToken(ctx, *offer.Token)
		if err != nil || claims.Subject == "" {
			return reject("authentication_required")
		}
		subject = claims.Subject
	} else if offer.Token != nil && *offer.Token != "" {
		if server.JWTValidator == nil {
			return reject("authentication_required")
		}
		claims, _, err := server.JWTValidator.ParseToken(ctx, *offer.Token)
		if err != nil || claims.Subject != subject {
			return reject("authentication_required")
		}
	}
	server.Registry.CloseConnection(key)
	session, answer, err := server.TaskSignaling.AnswerTaskOffer(ctx, subject, offer)
	if err != nil {
		return reject("invalid_offer")
	}
	server.sendersMu.Lock()
	if server.taskSessions == nil {
		server.taskSessions = make(map[string]string)
	}
	server.taskSessions[key] = offer.SessionID
	if server.taskCandidateStarts == nil {
		server.taskCandidateStarts = make(map[string]func())
	}
	server.taskCandidateStarts[key] = func() {
		go func() {
			if err := datachannel.ForwardCandidates(ctx, session, func(signal datachannel.CandidateSignal) error {
				return server.Send(key, &MessagePayload{TaskCandidate: &signal})
			}); err != nil && ctx.Err() == nil {
				server.TaskSignaling.CloseTaskSession(offer.SessionID)
			}
		}()
	}
	server.sendersMu.Unlock()
	return &MessagePayload{TaskAnswer: answer}, nil
}

func (server *ControlServer) backhaulPeer(key string) *backhaul.Peer {
	var peer *backhaul.Peer
	_, _ = server.Registry.datastore.Get(key, func(value interface{}) error {
		entry, _ := value.(*ConnRegistryData)
		if entry != nil {
			peer = entry.Backhaul
		}
		return nil
	})
	return peer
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
	go func() {
		if err := datachannel.ForwardCandidates(ctx, peer, func(signal datachannel.CandidateSignal) error {
			return server.Send(key, &MessagePayload{BackhaulCandidate: &signal})
		}); err != nil && ctx.Err() == nil {
			peer.Close()
		}
	}()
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
	go func() {
		if err := datachannel.ForwardCandidates(ctx, peer, func(signal datachannel.CandidateSignal) error {
			return server.Send(key, &MessagePayload{IPInfoCandidate: &signal})
		}); err != nil && ctx.Err() == nil {
			peer.Close()
		}
	}()
	return &MessagePayload{IPInfoAnswer: answer}, nil
}
