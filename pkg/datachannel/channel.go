package datachannel

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
)

type Config struct {
	Configuration               webrtc.Configuration
	SettingEngine               webrtc.SettingEngine
	SignalingTimeout            time.Duration
	BufferedAmountHighWatermark uint64
	MaxMessageBytes             int
	TimingObserver              TimingObserver
}

func (config Config) api(hubAnswerer bool) (*webrtc.API, error) {
	settings := config.SettingEngine
	if hubAnswerer {
		if err := settings.SetAnsweringDTLSRole(webrtc.DTLSRoleServer); err != nil {
			return nil, fmt.Errorf("configure hub DTLS server role: %w", err)
		}
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings)), nil
}

func (config Config) signalingTimeout() time.Duration {
	if config.SignalingTimeout > 0 {
		return config.SignalingTimeout
	}
	return 15 * time.Second
}

func (config Config) highWatermark() uint64 {
	if config.BufferedAmountHighWatermark > 0 {
		return config.BufferedAmountHighWatermark
	}
	return DefaultBufferedAmountHighWatermark
}

func (config Config) maxMessageBytes() int {
	if config.MaxMessageBytes > 0 {
		return config.MaxMessageBytes
	}
	return DefaultMaxMessageBytes
}

type MessageHandler func(webrtc.DataChannelMessage)

type Channel struct {
	pc              *webrtc.PeerConnection
	channel         *webrtc.DataChannel
	protocolVersion string
	sessionID       string
	high            uint64
	maxMessageBytes int
	ready           chan struct{}
	done            chan struct{}
	readyOnce       sync.Once
	closeOnce       sync.Once
	sendMu          sync.Mutex
	closeHandlerMu  sync.Mutex
	onClose         func()
	connected       atomic.Bool

	candidates *CandidateQueue
	observer   TimingObserver
	role       string
	started    time.Time

	remoteMu                sync.Mutex
	remoteDescriptionSet    bool
	remoteGatheringComplete bool
	pendingRemote           []CandidateSignal
}

func newChannel(pc *webrtc.PeerConnection, config Config, protocolVersion, sessionID, role string) *Channel {
	channel := &Channel{
		pc: pc, protocolVersion: protocolVersion, sessionID: sessionID,
		high: config.highWatermark(), maxMessageBytes: config.maxMessageBytes(),
		ready: make(chan struct{}), done: make(chan struct{}),
		observer: config.TimingObserver, role: role, started: time.Now(),
	}
	channel.candidates = NewCandidateQueue(pc, protocolVersion, sessionID)
	channel.candidates.onComplete = func() { channel.record("ice_gathering_complete", "") }
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		channel.record("ice_state", state.String())
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		channel.record("peer_connection_state", state.String())
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			channel.Close()
		}
	})
	channel.record("peer_connection_created", "")
	return channel
}

func (channel *Channel) record(stage, state string) {
	if channel.observer == nil {
		return
	}
	channel.observer(TimingEvent{
		SessionID: channel.sessionID,
		Role:      channel.role,
		Stage:     stage,
		At:        time.Now(),
		Elapsed:   time.Since(channel.started),
		State:     state,
	})
}

func validChannel(channel *webrtc.DataChannel, label string) bool {
	return channel != nil && channel.Label() == label && channel.Ordered() &&
		channel.MaxRetransmits() == nil && channel.MaxPacketLifeTime() == nil && !channel.Negotiated()
}

func (channel *Channel) attach(dataChannel *webrtc.DataChannel, onMessage MessageHandler) {
	channel.channel = dataChannel
	dataChannel.OnOpen(func() {
		channel.record("datachannel_open", "")
		channel.connected.Store(true)
		channel.readyOnce.Do(func() { close(channel.ready) })
	})
	dataChannel.OnMessage(onMessage)
	dataChannel.OnClose(channel.Close)
	dataChannel.OnError(func(error) { channel.Close() })
}

func (channel *Channel) WaitReady(ctx context.Context) error {
	select {
	case <-channel.ready:
		return nil
	case <-channel.done:
		return fmt.Errorf("data channel closed before opening")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (channel *Channel) SendText(encoded []byte) error {
	if len(encoded) == 0 || len(encoded) > channel.maxMessageBytes {
		return fmt.Errorf("data channel message exceeds the allowed size")
	}
	channel.sendMu.Lock()
	defer channel.sendMu.Unlock()
	if !channel.connected.Load() || channel.channel == nil {
		return ErrNotConnected
	}
	if channel.channel.BufferedAmount()+uint64(len(encoded)) > channel.high {
		return ErrBackpressure
	}
	if err := channel.channel.SendText(string(encoded)); err != nil {
		return fmt.Errorf("send data channel message: %w", err)
	}
	return nil
}

func (channel *Channel) SetOnClose(handler func()) {
	channel.closeHandlerMu.Lock()
	closed := false
	select {
	case <-channel.done:
		closed = true
	default:
		channel.onClose = handler
	}
	channel.closeHandlerMu.Unlock()
	if closed && handler != nil {
		handler()
	}
}

func (channel *Channel) Close() {
	channel.closeOnce.Do(func() {
		channel.record("closed", "")
		channel.connected.Store(false)
		channel.candidates.Close()
		close(channel.done)
		channel.closeHandlerMu.Lock()
		handler := channel.onClose
		channel.onClose = nil
		channel.closeHandlerMu.Unlock()
		if handler != nil {
			handler()
		}
		_ = channel.pc.Close()
	})
}

func (channel *Channel) Connected() bool         { return channel.connected.Load() }
func (channel *Channel) Done() <-chan struct{}   { return channel.done }
func (channel *Channel) SessionID() string       { return channel.sessionID }
func (channel *Channel) ProtocolVersion() string { return channel.protocolVersion }

func (channel *Channel) NextCandidate(ctx context.Context) (CandidateSignal, error) {
	return channel.candidates.Next(ctx)
}

func (channel *Channel) LocalDescription() *webrtc.SessionDescription {
	return channel.pc.LocalDescription()
}

func (channel *Channel) AddCandidate(signal CandidateSignal) error {
	if err := signal.validate(channel.protocolVersion, channel.sessionID); err != nil {
		return err
	}
	channel.remoteMu.Lock()
	defer channel.remoteMu.Unlock()
	if channel.remoteGatheringComplete {
		return fmt.Errorf("received an ICE candidate after end-of-candidates")
	}
	if !channel.remoteDescriptionSet {
		if len(channel.pendingRemote) >= 256 {
			return fmt.Errorf("too many early remote ICE candidates")
		}
		channel.pendingRemote = append(channel.pendingRemote, signal)
		return nil
	}
	return channel.addCandidateLocked(signal)
}

func (channel *Channel) addCandidateLocked(signal CandidateSignal) error {
	if err := AddRemoteCandidate(channel.pc, signal, channel.protocolVersion, channel.sessionID); err != nil {
		return err
	}
	if signal.EndOfCandidates {
		channel.remoteGatheringComplete = true
	}
	channel.record("remote_candidate_added", "")
	return nil
}

func (channel *Channel) setRemoteDescription(description webrtc.SessionDescription) error {
	if err := channel.pc.SetRemoteDescription(description); err != nil {
		return fmt.Errorf("set remote description: %w", err)
	}
	channel.remoteMu.Lock()
	channel.remoteDescriptionSet = true
	pending := channel.pendingRemote
	channel.pendingRemote = nil
	for _, signal := range pending {
		if err := channel.addCandidateLocked(signal); err != nil {
			channel.remoteMu.Unlock()
			return err
		}
	}
	channel.remoteMu.Unlock()
	channel.record("remote_description_set", description.Type.String())
	return nil
}

func (channel *Channel) AcceptAnswer(answer Signal) error {
	if answer.ProtocolVersion != channel.protocolVersion || answer.SessionID != channel.sessionID ||
		answer.Description.Type != webrtc.SDPTypeAnswer || answer.Description.SDP == "" {
		return fmt.Errorf("received an invalid or stale data channel answer")
	}
	if err := channel.setRemoteDescription(answer.Description); err != nil {
		return fmt.Errorf("set remote answer: %w", err)
	}
	return nil
}

func signalingContext(ctx context.Context, config Config) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, config.signalingTimeout())
}

func NewOffer(ctx context.Context, config Config, protocolVersion, label string, onMessage MessageHandler) (*Channel, *Signal, error) {
	if protocolVersion == "" || label == "" || onMessage == nil {
		return nil, nil, fmt.Errorf("protocol version, channel label and message handler are required")
	}
	ctx, cancel := signalingContext(ctx, config)
	defer cancel()
	api, err := config.api(false)
	if err != nil {
		return nil, nil, err
	}
	pc, err := api.NewPeerConnection(config.Configuration)
	if err != nil {
		return nil, nil, fmt.Errorf("create offerer peer connection: %w", err)
	}
	sessionID := uuid.NewString()
	channel := newChannel(pc, config, protocolVersion, sessionID, "offerer")
	keep := false
	defer func() {
		if !keep {
			channel.Close()
		}
	}()
	dataChannel, err := pc.CreateDataChannel(label, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create data channel: %w", err)
	}
	if !validChannel(dataChannel, label) {
		return nil, nil, fmt.Errorf("offerer created an invalid data channel")
	}
	channel.attach(dataChannel, onMessage)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create data channel offer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, nil, fmt.Errorf("set local offer: %w", err)
	}
	channel.record("local_description_set", offer.Type.String())
	keep = true
	return channel, &Signal{ProtocolVersion: protocolVersion, SessionID: sessionID, Description: offer}, nil
}

func NewAnswer(ctx context.Context, config Config, offer Signal, label string, onMessage MessageHandler) (*Channel, *Signal, error) {
	if offer.ProtocolVersion == "" || offer.SessionID == "" || offer.Description.Type != webrtc.SDPTypeOffer || offer.Description.SDP == "" || label == "" || onMessage == nil {
		return nil, nil, fmt.Errorf("invalid data channel offer")
	}
	ctx, cancel := signalingContext(ctx, config)
	defer cancel()
	api, err := config.api(true)
	if err != nil {
		return nil, nil, err
	}
	pc, err := api.NewPeerConnection(config.Configuration)
	if err != nil {
		return nil, nil, fmt.Errorf("create answerer peer connection: %w", err)
	}
	channel := newChannel(pc, config, offer.ProtocolVersion, offer.SessionID, "answerer")
	keep := false
	defer func() {
		if !keep {
			channel.Close()
		}
	}()
	var channelSeen atomic.Bool
	pc.OnDataChannel(func(dataChannel *webrtc.DataChannel) {
		if !channelSeen.CompareAndSwap(false, true) || !validChannel(dataChannel, label) {
			channel.Close()
			return
		}
		channel.attach(dataChannel, onMessage)
	})
	if err := channel.setRemoteDescription(offer.Description); err != nil {
		return nil, nil, fmt.Errorf("set remote offer: %w", err)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create data channel answer: %w", err)
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return nil, nil, fmt.Errorf("set local answer: %w", err)
	}
	channel.record("local_description_set", answer.Type.String())
	keep = true
	return channel, &Signal{ProtocolVersion: offer.ProtocolVersion, SessionID: offer.SessionID, Description: answer}, nil
}
