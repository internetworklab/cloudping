package ipinfobackhaul

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/pion/webrtc/v4"
)

type Hub struct {
	mu     sync.RWMutex
	config Config
}

func NewHub(config Config) *Hub { return &Hub{config: config} }

func (hub *Hub) SetConfiguration(configuration webrtc.Configuration) {
	hub.mu.Lock()
	hub.config.Configuration = configuration
	hub.mu.Unlock()
}

func (hub *Hub) snapshot() Config {
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	return hub.config
}

func (hub *Hub) Answer(ctx context.Context, offer Signal) (*Peer, *Signal, error) {
	if offer.ProtocolVersion != ProtocolVersion {
		return nil, nil, fmt.Errorf("invalid IPInfo offer")
	}
	var dispatcher atomic.Pointer[Peer]
	connection, answer, err := datachannel.NewAnswer(ctx, hub.snapshot(), offer, DataChannelLabel, func(raw webrtc.DataChannelMessage) {
		if peer := dispatcher.Load(); peer != nil {
			peer.handleRawMessage(raw)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	peer := newPeer(connection)
	dispatcher.Store(peer)
	return peer, answer, nil
}

type queryResult struct {
	info *ipinfo.BasicIPInfo
	err  error
}

type Peer struct {
	connection *datachannel.Channel
	mu         sync.Mutex
	requests   map[string]chan queryResult
}

func newPeer(connection *datachannel.Channel) *Peer {
	peer := &Peer{connection: connection, requests: make(map[string]chan queryResult)}
	connection.SetOnClose(func() {
		peer.mu.Lock()
		requests := peer.requests
		peer.requests = make(map[string]chan queryResult)
		peer.mu.Unlock()
		for _, result := range requests {
			result <- queryResult{err: ipinfo.ErrUnavailable}
		}
	})
	return peer
}

func (peer *Peer) WaitReady(ctx context.Context) error { return peer.connection.WaitReady(ctx) }
func (peer *Peer) Connected() bool                     { return peer.connection.Connected() }
func (peer *Peer) Done() <-chan struct{}               { return peer.connection.Done() }
func (peer *Peer) Close()                              { peer.connection.Close() }
func (peer *Peer) NextCandidate(ctx context.Context) (CandidateSignal, error) {
	return peer.connection.NextCandidate(ctx)
}
func (peer *Peer) AddCandidate(signal CandidateSignal) error {
	return peer.connection.AddCandidate(signal)
}

func (peer *Peer) handleRawMessage(raw webrtc.DataChannelMessage) {
	message, err := decodeMessage(raw)
	if err != nil {
		peer.Close()
		return
	}
	if message.MessageType != MessageResult && message.MessageType != MessageErrorResult {
		peer.Close()
		return
	}
	peer.mu.Lock()
	result := peer.requests[message.RequestID]
	delete(peer.requests, message.RequestID)
	peer.mu.Unlock()
	if result == nil {
		return
	}
	if message.MessageType == MessageErrorResult {
		if message.Error != nil && message.Error.Code == "provider_error" {
			result <- queryResult{err: ipinfo.ProviderError{}}
		} else {
			result <- queryResult{err: fmt.Errorf("IPInfo provider rejected the query")}
		}
		return
	}
	result <- queryResult{info: message.Result}
}

func (peer *Peer) finishRequest(requestID string) {
	peer.mu.Lock()
	delete(peer.requests, requestID)
	peer.mu.Unlock()
}

func (peer *Peer) Query(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("invalid IPInfo query address: %w", err)
	}
	if !peer.Connected() {
		return nil, ipinfo.ErrUnavailable
	}
	requestID := uuid.NewString()
	result := make(chan queryResult, 1)
	peer.mu.Lock()
	peer.requests[requestID] = result
	peer.mu.Unlock()
	defer peer.finishRequest(requestID)
	if err := sendMessage(peer.connection, Message{
		ProtocolVersion: ProtocolVersion, MessageType: MessageQuery, RequestID: requestID,
		Query: &Query{IP: address.String()},
	}); err != nil {
		return nil, fmt.Errorf("%w: %v", ipinfo.ErrUnavailable, err)
	}
	select {
	case response := <-result:
		return response.info, response.err
	case <-ctx.Done():
		_ = sendMessage(peer.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageCancel, RequestID: requestID})
		return nil, ctx.Err()
	case <-peer.connection.Done():
		return nil, ipinfo.ErrUnavailable
	}
}
