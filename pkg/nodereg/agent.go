package nodereg

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	pkgsafemap "github.com/internetworklab/cloudping/pkg/safemap"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	quicGo "github.com/quic-go/quic-go"
)

const (
	AttributeKeyNodeName            = "NodeName"
	AttributeKeyPingCapability      = "CapabilityPing"
	AttributeKeyDNSProbeCapability  = "CapabilityDNSProbe"
	AttributeKeyHTTPProbeCapability = "CapabilityHTTPProbe"
	AttributeKeyBackhaulProtocol    = "BackhaulProtocol"
	AttributeKeyRespondRange        = "RespondRange"
	AttributeKeyExactLocation       = "ExactLocation"
	AttributeKeyCountryCode         = "CountryCode"
	AttributeKeyCityName            = "CityName"
	AttributeKeyASN                 = "ProviderASN"
	AttributeKeyISP                 = "ProviderName"
	AttributeKeyDN42ASN             = "DN42ProviderASN"
	AttributeKeyDN42ISP             = "DN42ProviderName"
	AttributeKeyDomainRespondRange  = "DomainRespondRange"
	AttributeKeySupportUDP          = "SupportUDP"
	AttributeKeySupportPMTU         = "SupportPMTU"
	AttributeKeySupportTCP          = "SupportTCP"
	AttributeKeyVersion             = "Version"
	AttributeKeyLivenessCheck       = "LivenessCheck"
)

type controlDataPlane interface {
	WaitReady(ctx context.Context) error
	Done() <-chan struct{}
	Close()
	AcceptAnswer(answer datachannel.Signal) error
	NextCandidate(ctx context.Context) (datachannel.CandidateSignal, error)
	AddCandidate(signal datachannel.CandidateSignal) error
}

// NodeRegistrationAgent owns an outbound control connection. It never starts
// an HTTP server; business probes or IPInfo queries use a WebRTC data plane.
type NodeRegistrationAgent struct {
	ClientCert         string
	ClientCertKey      string
	ServerAddress      string
	QUICServerAddress  string
	NodeName           string
	CorrelationID      *string
	SeqID              *uint64
	TickInterval       time.Duration
	NodeAttributes     ConnectionAttributes
	LogEchoReplies     bool
	ServerName         string
	InsecureSkipVerify bool
	UseQUIC            bool
	Token              *string
	Ephemeral          bool
	ProbeRunner        backhaul.ProbeRunner
	BackhaulConfig     backhaul.Config
	IPInfoHandler      ipinfobackhaul.LookupHandler
	IPInfoConfig       ipinfobackhaul.Config
	ProviderName       string
	TimingObserver     datachannel.TimingObserver

	initialized   bool
	timingStarted time.Time
	wsConn        *websocket.Conn
	quicConn      *quicGo.Conn
	quicStream    *quicGo.Stream
	quicDecoder   *json.Decoder
	sendMu        sync.Mutex
	stateMu       sync.Mutex
	ready         chan struct{}
}

func (agent *NodeRegistrationAgent) Init() error {
	if agent.ServerAddress == "" && agent.QUICServerAddress == "" {
		return fmt.Errorf("either server address or QUIC server address is required")
	}
	if agent.NodeName == "" {
		return fmt.Errorf("node name is required")
	}
	if agent.ProbeRunner == nil && agent.IPInfoHandler == nil {
		return fmt.Errorf("probe runner or IPInfo lookup handler is required")
	}
	if agent.ProbeRunner != nil && agent.IPInfoHandler != nil {
		return fmt.Errorf("one control client cannot serve both probes and IPInfo")
	}
	if agent.CorrelationID == nil {
		correlationID := uuid.NewString()
		agent.CorrelationID = &correlationID
	}
	if agent.SeqID == nil {
		sequenceID := uint64(0)
		agent.SeqID = &sequenceID
	}
	if agent.TickInterval <= 0 {
		agent.TickInterval = 5 * time.Second
	}
	agent.UseQUIC = agent.QUICServerAddress != ""
	agent.initialized = true
	return nil
}

func (agent *NodeRegistrationAgent) recordTiming(stage, state string) {
	if agent.TimingObserver == nil {
		return
	}
	agent.TimingObserver(datachannel.TimingEvent{
		SessionID: agent.NodeName,
		Role:      "control",
		Stage:     stage,
		At:        time.Now(),
		Elapsed:   time.Since(agent.timingStarted),
		State:     state,
	})
}

// Run starts one control/backhaul attempt. Callers that reconnect should call
// Run again after the returned error channel completes.
func (agent *NodeRegistrationAgent) Run(ctx context.Context) chan error {
	errCh := make(chan error, 1)
	ready := make(chan struct{})
	agent.timingStarted = time.Now()
	agent.recordTiming("run_start", "")
	agent.stateMu.Lock()
	agent.ready = ready
	agent.stateMu.Unlock()
	go func() { errCh <- agent.doRun(ctx, ready) }()
	return errCh
}

func (agent *NodeRegistrationAgent) WaitReady(ctx context.Context) error {
	agent.stateMu.Lock()
	ready := agent.ready
	agent.stateMu.Unlock()
	if ready == nil {
		return fmt.Errorf("agent has not been started")
	}
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (agent *NodeRegistrationAgent) getTLSConfig() (*tls.Config, error) {
	systemCertPool, err := pkgutils.LoadSystemCAPool()
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{RootCAs: systemCertPool, ServerName: agent.ServerName, InsecureSkipVerify: agent.InsecureSkipVerify}
	if agent.ClientCert != "" && agent.ClientCertKey != "" {
		cert, err := tls.LoadX509KeyPair(agent.ClientCert, agent.ClientCertKey)
		if err != nil {
			return nil, fmt.Errorf("failed to load client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	return tlsConfig, nil
}

func (agent *NodeRegistrationAgent) connectWs(ctx context.Context, tlsConfig *tls.Config) (*websocket.Conn, error) {
	dialer := &websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 45 * time.Second, TLSClientConfig: tlsConfig}
	headers := make(http.Header)
	if agent.Token != nil && *agent.Token != "" {
		headers.Set("Authorization", "Bearer "+*agent.Token)
	}
	connection, _, err := dialer.DialContext(ctx, agent.ServerAddress, headers)
	if err != nil {
		return nil, fmt.Errorf("failed to dial hub WebSocket: %w", err)
	}
	return connection, nil
}

func (agent *NodeRegistrationAgent) getRegisterPayload() MessagePayload {
	registerPayload := RegisterPayload{NodeName: agent.NodeName, Token: agent.Token, Ephemeral: agent.Ephemeral, Role: RoleAgent}
	if agent.IPInfoHandler != nil {
		registerPayload.Role = RoleIPInfoProvider
		registerPayload.ProviderName = agent.ProviderName
	}
	message := MessagePayload{Register: &registerPayload}
	if agent.NodeAttributes != nil {
		message.AttributesAnnouncement = &AttributesAnnouncementPayload{Attributes: agent.NodeAttributes}
	}
	return message
}

func (agent *NodeRegistrationAgent) getTickMsg() (MessagePayload, uint64) {
	message := MessagePayload{Echo: &EchoPayload{
		Direction: EchoDirectionC2S, CorrelationID: *agent.CorrelationID,
		Timestamp: uint64(time.Now().UnixMilli()), SeqID: *agent.SeqID,
	}}
	return message, *agent.SeqID + 1
}

func (agent *NodeRegistrationAgent) doRun(ctx context.Context, ready chan struct{}) error {
	if !agent.initialized {
		return fmt.Errorf("agent not initialized")
	}
	tlsConfig, err := agent.getTLSConfig()
	if err != nil {
		return err
	}
	agent.recordTiming("tls_config_ready", "")
	if agent.UseQUIC {
		if !slices.Contains(tlsConfig.NextProtos, "h3") {
			tlsConfig.NextProtos = append(tlsConfig.NextProtos, "h3")
		}
		connection, err := quicGo.DialAddr(ctx, agent.QUICServerAddress, tlsConfig, nil)
		if err != nil {
			return fmt.Errorf("failed to dial hub QUIC: %w", err)
		}
		agent.quicConn = connection
		agent.recordTiming("control_connected", "quic")
		defer connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "agent closed")
		stream, err := connection.OpenStreamSync(ctx)
		if err != nil {
			return fmt.Errorf("open hub control stream: %w", err)
		}
		agent.quicStream = stream
		agent.quicDecoder = json.NewDecoder(stream)
		agent.recordTiming("control_stream_ready", "quic")
		defer stream.Close()
	} else {
		connection, err := agent.connectWs(ctx, tlsConfig)
		if err != nil {
			return err
		}
		agent.wsConn = connection
		agent.recordTiming("control_connected", "websocket")
		agent.recordTiming("control_stream_ready", "websocket")
		defer connection.Close()
	}

	register := agent.getRegisterPayload()
	if err := agent.sendMsgPayload(&register); err != nil {
		return fmt.Errorf("send agent registration: %w", err)
	}
	agent.recordTiming("registration_sent", "")
	var dataPlane controlDataPlane
	var offer *datachannel.Signal
	if agent.IPInfoHandler != nil {
		dataPlane, offer, err = ipinfobackhaul.NewProvider(ctx, agent.IPInfoConfig, agent.IPInfoHandler)
	} else {
		dataPlane, offer, err = backhaul.NewAgent(ctx, agent.BackhaulConfig, agent.NodeName, agent.ProbeRunner)
	}
	if err != nil {
		return err
	}
	agent.recordTiming("dataplane_offer_ready", "")
	defer dataPlane.Close()
	offerMessage := &MessagePayload{BackhaulOffer: offer}
	if agent.IPInfoHandler != nil {
		offerMessage = &MessagePayload{IPInfoOffer: offer}
	}
	if err := agent.sendMsgPayload(offerMessage); err != nil {
		return fmt.Errorf("send data channel offer: %w", err)
	}
	agent.recordTiming("offer_sent", "")

	candidateExit := make(chan error, 1)
	go func() {
		candidateExit <- datachannel.ForwardCandidates(ctx, dataPlane, func(signal datachannel.CandidateSignal) error {
			if agent.IPInfoHandler != nil {
				return agent.sendMsgPayload(&MessagePayload{IPInfoCandidate: &signal})
			}
			return agent.sendMsgPayload(&MessagePayload{BackhaulCandidate: &signal})
		})
	}()
	receiverExit := make(chan error, 1)
	go func() { receiverExit <- agent.runReceiver(dataPlane) }()
	dataPlaneExit := make(chan error, 2)
	go func() {
		if err := dataPlane.WaitReady(ctx); err != nil {
			dataPlaneExit <- err
			return
		}
		agent.recordTiming("datachannel_ready", "")
		close(ready)
		<-dataPlane.Done()
		dataPlaneExit <- fmt.Errorf("data channel closed")
	}()

	ticker := time.NewTicker(agent.TickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-receiverExit:
			if err == nil {
				return fmt.Errorf("control receiver closed")
			}
			return err
		case err := <-dataPlaneExit:
			return err
		case err := <-candidateExit:
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("forward local ICE candidates: %w", err)
			}
			candidateExit = nil
		case <-ticker.C:
			message, next := agent.getTickMsg()
			*agent.SeqID = next
			if err := agent.sendMsgPayload(&message); err != nil {
				return fmt.Errorf("send control heartbeat: %w", err)
			}
		}
	}
}

func (agent *NodeRegistrationAgent) runReceiver(dataPlane controlDataPlane) error {
	for {
		payload, err := agent.recvMsgPayload()
		if err != nil {
			return err
		}
		if payload.Echo != nil && payload.Echo.Direction == EchoDirectionS2C && payload.Echo.CorrelationID == *agent.CorrelationID {
			rtt, onTrip, backTrip := payload.Echo.CalculateDelays(time.Now())
			if agent.LogEchoReplies {
				log.Printf("Received echo reply: Seq: %d, RTT: %d ms, On-trip: %d ms, Back-trip: %d ms", payload.Echo.SeqID, rtt.Milliseconds(), onTrip.Milliseconds(), backTrip.Milliseconds())
			}
		}
		var answer *datachannel.Signal
		if payload.BackhaulAnswer != nil {
			answer = payload.BackhaulAnswer
		}
		if payload.IPInfoAnswer != nil {
			answer = payload.IPInfoAnswer
		}
		if answer != nil {
			agent.recordTiming("answer_received", "")
			if err := dataPlane.AcceptAnswer(*answer); err != nil {
				return err
			}
		}
		if payload.BackhaulCandidate != nil {
			if err := dataPlane.AddCandidate(*payload.BackhaulCandidate); err != nil {
				return err
			}
		}
		if payload.IPInfoCandidate != nil {
			if err := dataPlane.AddCandidate(*payload.IPInfoCandidate); err != nil {
				return err
			}
		}
		if payload.BackhaulError != nil {
			return fmt.Errorf("hub rejected backhaul session: %s", payload.BackhaulError.Code)
		}
		if payload.IPInfoError != nil {
			return fmt.Errorf("hub rejected IPInfo session: %s", payload.IPInfoError.Code)
		}
	}
}

func (agent *NodeRegistrationAgent) sendMsgPayload(payload *MessagePayload) error {
	agent.sendMu.Lock()
	defer agent.sendMu.Unlock()
	if agent.UseQUIC {
		if agent.quicStream == nil {
			return fmt.Errorf("QUIC control stream is not open")
		}
		return json.NewEncoder(agent.quicStream).Encode(payload)
	}
	if agent.wsConn == nil {
		return fmt.Errorf("WebSocket control connection is not open")
	}
	return agent.wsConn.WriteJSON(payload)
}

func (agent *NodeRegistrationAgent) recvMsgPayload() (*MessagePayload, error) {
	var payload MessagePayload
	if agent.UseQUIC {
		if agent.quicDecoder == nil {
			return nil, fmt.Errorf("QUIC control decoder is not initialized")
		}
		if err := agent.quicDecoder.Decode(&payload); err != nil {
			return nil, fmt.Errorf("read QUIC control message: %w", err)
		}
		return &payload, nil
	}
	if agent.wsConn == nil {
		return nil, fmt.Errorf("WebSocket control connection is not open")
	}
	if err := agent.wsConn.ReadJSON(&payload); err != nil {
		return nil, fmt.Errorf("read WebSocket control message: %w", err)
	}
	return &payload, nil
}

type MessagePayload struct {
	Register               *RegisterPayload                `json:"register,omitempty"`
	Echo                   *EchoPayload                    `json:"echo,omitempty"`
	AttributesAnnouncement *AttributesAnnouncementPayload  `json:"attributes_announcement,omitempty"`
	BackhaulOffer          *backhaul.Signal                `json:"backhaul_offer,omitempty"`
	BackhaulAnswer         *backhaul.Signal                `json:"backhaul_answer,omitempty"`
	BackhaulCandidate      *backhaul.CandidateSignal       `json:"backhaul_candidate,omitempty"`
	BackhaulError          *backhaul.SignalError           `json:"backhaul_error,omitempty"`
	IPInfoOffer            *ipinfobackhaul.Signal          `json:"ipinfo_offer,omitempty"`
	IPInfoAnswer           *ipinfobackhaul.Signal          `json:"ipinfo_answer,omitempty"`
	IPInfoCandidate        *ipinfobackhaul.CandidateSignal `json:"ipinfo_candidate,omitempty"`
	IPInfoError            *ipinfobackhaul.SignalError     `json:"ipinfo_error,omitempty"`
	TaskOffer              *datachannel.SubscriptionOffer  `json:"task_offer,omitempty"`
	TaskAnswer             *datachannel.Signal             `json:"task_answer,omitempty"`
	TaskCandidate          *datachannel.CandidateSignal    `json:"task_candidate,omitempty"`
	TaskError              *datachannel.SignalError        `json:"task_error,omitempty"`
}

type RegisterPayload struct {
	NodeName     string  `json:"node_name"`
	Token        *string `json:"token,omitempty"`
	Ephemeral    bool    `json:"ephemeral,omitempty"`
	Role         string  `json:"role,omitempty"`
	ProviderName string  `json:"provider_name,omitempty"`
}

type EchoDirection string

const (
	EchoDirectionC2S EchoDirection = "ping"
	EchoDirectionS2C EchoDirection = "pong"
)

type EchoPayload struct {
	Direction       EchoDirection `json:"direction"`
	CorrelationID   string        `json:"correlation_id"`
	ServerTimestamp uint64        `json:"server_timestamp"`
	Timestamp       uint64        `json:"timestamp"`
	SeqID           uint64        `json:"seq_id"`
}

type AttributesAnnouncementPayload struct {
	Attributes  ConnectionAttributes `json:"attributes,omitempty"`
	Withdrawals []string             `json:"withdrawals,omitempty"`
}

func (payload *EchoPayload) CalculateDelays(now time.Time) (rtt time.Duration, onTrip time.Duration, backTrip time.Duration) {
	rtt = now.Sub(time.UnixMilli(int64(payload.Timestamp)))
	onTrip = time.UnixMilli(int64(payload.ServerTimestamp)).Sub(time.UnixMilli(int64(payload.Timestamp)))
	backTrip = now.Sub(time.UnixMilli(int64(payload.ServerTimestamp)))
	return rtt, onTrip, backTrip
}

type ConnectionAttributes map[string]string

type AuthenticationType string

const (
	AuthenticationTypeJWT  AuthenticationType = "jwt"
	AuthenticationTypeMTLS AuthenticationType = "mtls"
)

type ConnRegistryData struct {
	NodeName       *string               `json:"node_name,omitempty"`
	ConnectedAt    uint64                `json:"connected_at"`
	RegisteredAt   *uint64               `json:"registered_at,omitempty"`
	LastHeartbeat  *uint64               `json:"last_heartbeat,omitempty"`
	Attributes     ConnectionAttributes  `json:"attributes,omitempty"`
	Claims         *jwt.RegisteredClaims `json:"-"`
	Authentication AuthenticationType    `json:"authentication"`
	Backhaul       *backhaul.Peer        `json:"-"`
	Ephemeral      bool                  `json:"ephemeral,omitempty"`
	OwnerSubject   string                `json:"-"`
}

func (data *ConnRegistryData) Clone() *ConnRegistryData {
	if data == nil {
		return nil
	}
	cloned := *data
	if data.NodeName != nil {
		name := *data.NodeName
		cloned.NodeName = &name
	}
	if data.RegisteredAt != nil {
		value := *data.RegisteredAt
		cloned.RegisteredAt = &value
	}
	if data.LastHeartbeat != nil {
		value := *data.LastHeartbeat
		cloned.LastHeartbeat = &value
	}
	cloned.Attributes = make(ConnectionAttributes, len(data.Attributes))
	for key, value := range data.Attributes {
		cloned.Attributes[key] = value
	}
	return &cloned
}

func cloneConnRegistryData(value interface{}) interface{} {
	data, ok := value.(*ConnRegistryData)
	if !ok {
		panic(fmt.Errorf("failed to convert registry value to *ConnRegistryData"))
	}
	return data.Clone()
}

func (data *ConnRegistryData) VisibleTo(subject string) bool {
	return data != nil && (!data.Ephemeral || (subject != "" && data.OwnerSubject == subject))
}

type ConnRegistry struct {
	datastore pkgsafemap.DataStore
}

func (registry *ConnRegistry) OpenConnection(key string) {
	now := uint64(time.Now().Unix())
	registry.datastore.Set(key, &ConnRegistryData{ConnectedAt: now, Attributes: make(ConnectionAttributes)})
}

func (registry *ConnRegistry) CloseConnection(key string) {
	var entry *ConnRegistryData
	_, found := registry.datastore.Get(key, func(value interface{}) error {
		entry, _ = value.(*ConnRegistryData)
		return nil
	})
	registry.datastore.Delete(key)
	if found && entry != nil && entry.Backhaul != nil {
		entry.Backhaul.Close()
	}
}

func (registry *ConnRegistry) Register(key string, payload RegisterPayload, claims *jwt.RegisteredClaims) error {
	if payload.NodeName == "" {
		return fmt.Errorf("node name is required")
	}
	if payload.Ephemeral && (claims == nil || claims.Subject == "") {
		return fmt.Errorf("ephemeral agents require an authenticated subject")
	}
	_, found := registry.datastore.Get(key, func(value interface{}) error {
		entry := value.(*ConnRegistryData)
		now := uint64(time.Now().Unix())
		entry.NodeName = &payload.NodeName
		entry.RegisteredAt = &now
		entry.Ephemeral = payload.Ephemeral
		if claims != nil {
			entry.Claims = claims
			entry.Authentication = AuthenticationTypeJWT
			entry.OwnerSubject = claims.Subject
		} else {
			entry.Authentication = AuthenticationTypeMTLS
		}
		return nil
	})
	if !found {
		return fmt.Errorf("connection from %s not found in registry", key)
	}
	return nil
}

func (registry *ConnRegistry) AttachBackhaul(key string, peer *backhaul.Peer) error {
	var previous *backhaul.Peer
	operationErr, found := registry.datastore.Get(key, func(value interface{}) error {
		entry := value.(*ConnRegistryData)
		if entry.NodeName == nil {
			return fmt.Errorf("connection is not registered")
		}
		previous = entry.Backhaul
		entry.Backhaul = peer
		return nil
	})
	if operationErr != nil {
		return operationErr
	}
	if !found {
		return fmt.Errorf("connection from %s not found in registry", key)
	}
	if previous != nil && previous != peer {
		previous.Close()
	}
	return nil
}

func (registry *ConnRegistry) UpdateHeartbeat(key string) error {
	_, found := registry.datastore.Get(key, func(value interface{}) error {
		entry := value.(*ConnRegistryData)
		now := uint64(time.Now().Unix())
		entry.LastHeartbeat = &now
		return nil
	})
	if !found {
		return fmt.Errorf("connection from %s not found in registry", key)
	}
	return nil
}

func (registry *ConnRegistry) SetAttributes(key string, announcement *AttributesAnnouncementPayload) error {
	_, found := registry.datastore.Get(key, func(value interface{}) error {
		entry := value.(*ConnRegistryData)
		attributes := make(ConnectionAttributes)
		for key, value := range entry.Attributes {
			attributes[key] = value
		}
		for _, withdrawal := range announcement.Withdrawals {
			delete(attributes, withdrawal)
		}
		for key, value := range announcement.Attributes {
			attributes[key] = value
		}
		entry.Attributes = attributes
		return nil
	})
	if !found {
		return fmt.Errorf("connection from %s not found in registry", key)
	}
	return nil
}

type NodeTesterFunc func(nodeKey string, nodeData *ConnRegistryData) bool

func (registry *ConnRegistry) DumpFunc(tester NodeTesterFunc) map[string]*ConnRegistryData {
	dumped := registry.datastore.Dump(cloneConnRegistryData)
	result := make(map[string]*ConnRegistryData)
	for key, value := range dumped {
		if value == nil {
			continue
		}
		data := value.(*ConnRegistryData)
		if tester != nil && !tester(key, data) {
			continue
		}
		result[key] = data
	}
	return result
}

func IsLiveNode(_ string, data *ConnRegistryData) bool {
	return data != nil && data.Attributes[AttributeKeyLivenessCheck] == "true" && data.Backhaul != nil && data.Backhaul.Connected()
}

func (registry *ConnRegistry) DumpLive() map[string]*ConnRegistryData {
	return registry.DumpFunc(IsLiveNode)
}
func (registry *ConnRegistry) Dump() map[string]*ConnRegistryData { return registry.DumpFunc(nil) }
func (registry *ConnRegistry) Count() int                         { return registry.datastore.Len() }

func NewConnRegistry(datastore pkgsafemap.DataStore) *ConnRegistry {
	return &ConnRegistry{datastore: datastore}
}

func (data *ConnRegistryData) TestAgainstAttributes(expected ConnectionAttributes) bool {
	for key, value := range expected {
		if data.Attributes[key] != value {
			return false
		}
	}
	return true
}

func (registry *ConnRegistry) SearchByAttributesForSubject(expected ConnectionAttributes, subject string) (data *ConnRegistryData, err error) {
	return registry.searchByAttributesForSubject(expected, subject, false)
}

func (registry *ConnRegistry) SearchConnectedByAttributesForSubject(expected ConnectionAttributes, subject string) (data *ConnRegistryData, err error) {
	return registry.searchByAttributesForSubject(expected, subject, true)
}

func (registry *ConnRegistry) searchByAttributesForSubject(expected ConnectionAttributes, subject string, connectedOnly bool) (data *ConnRegistryData, err error) {
	err = registry.datastore.Walk(func(key string, value interface{}) (bool, error) {
		entry, ok := value.(*ConnRegistryData)
		if !ok {
			return false, fmt.Errorf("failed to convert registry value")
		}
		matches := entry.VisibleTo(subject) && entry.TestAgainstAttributes(expected)
		if matches && connectedOnly {
			matches = entry.Backhaul != nil && entry.Backhaul.Connected()
		}
		if matches {
			data = entry.Clone()
		}
		return !matches, nil
	})
	return data, err
}

func (registry *ConnRegistry) SearchByAttributes(expected ConnectionAttributes) (*ConnRegistryData, error) {
	return registry.SearchByAttributesForSubject(expected, "")
}

func (registry *ConnRegistry) Shutdown(ctx context.Context) error {
	for key := range registry.Dump() {
		registry.CloseConnection(key)
	}
	return ctx.Err()
}
