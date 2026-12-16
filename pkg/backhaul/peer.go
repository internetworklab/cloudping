package backhaul

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/pion/webrtc/v4"
)

const maxQueuedEventsPerRequest = 256

// EventEnricher runs at the Hub boundary after an Agent event arrives and
// before either the legacy NDJSON adapter or persistent Task adapter sees it.
type EventEnricher func(ctx context.Context, event pinger.PingEvent) pinger.PingEvent

type Hub struct {
	mu       sync.RWMutex
	config   Config
	enricher EventEnricher
}

func NewHub(config Config) *Hub {
	return &Hub{config: config}
}

// SetConfiguration affects only PeerConnections created by later offers.
func (hub *Hub) SetConfiguration(configuration webrtc.Configuration) {
	hub.mu.Lock()
	hub.config.Configuration = configuration
	hub.mu.Unlock()
}

func (hub *Hub) SetEventEnricher(enricher EventEnricher) {
	hub.mu.Lock()
	hub.enricher = enricher
	hub.mu.Unlock()
}

func (hub *Hub) snapshot() (Config, EventEnricher) {
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	return hub.config, hub.enricher
}

func (hub *Hub) Answer(ctx context.Context, offer Signal) (*Peer, *Signal, error) {
	if offer.ProtocolVersion != ProtocolVersion {
		return nil, nil, fmt.Errorf("invalid backhaul offer")
	}
	config, enricher := hub.snapshot()
	var dispatcher atomic.Pointer[Peer]
	connection, answer, err := datachannel.NewAnswer(ctx, config, offer, DataChannelLabel, func(raw webrtc.DataChannelMessage) {
		if peer := dispatcher.Load(); peer != nil {
			peer.handleRawMessage(raw)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	peer := newPeer(connection, enricher)
	dispatcher.Store(peer)
	return peer, answer, nil
}

type requestCall struct {
	mu       sync.Mutex
	queue    []pinger.PingEvent
	notify   chan struct{}
	ended    bool
	endError *MessageError
}

func newRequestCall() *requestCall {
	return &requestCall{notify: make(chan struct{}, 1)}
}

func (call *requestCall) signal() {
	select {
	case call.notify <- struct{}{}:
	default:
	}
}

func (call *requestCall) push(event pinger.PingEvent) bool {
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.ended || len(call.queue) >= maxQueuedEventsPerRequest {
		return false
	}
	call.queue = append(call.queue, event)
	call.signal()
	return true
}

func (call *requestCall) end(messageError *MessageError) {
	call.mu.Lock()
	if !call.ended {
		call.ended = true
		call.endError = messageError
	}
	call.mu.Unlock()
	call.signal()
}

func (call *requestCall) pop() (*pinger.PingEvent, bool, *MessageError) {
	call.mu.Lock()
	defer call.mu.Unlock()
	if len(call.queue) > 0 {
		event := call.queue[0]
		call.queue = call.queue[1:]
		return &event, false, nil
	}
	if call.ended {
		return nil, true, call.endError
	}
	return nil, false, nil
}

type Peer struct {
	connection *datachannel.Channel
	enricher   EventEnricher
	mu         sync.Mutex
	requests   map[string]*requestCall
}

func newPeer(connection *datachannel.Channel, enricher EventEnricher) *Peer {
	peer := &Peer{connection: connection, enricher: enricher, requests: make(map[string]*requestCall)}
	peer.connection.SetOnClose(func() {
		peer.mu.Lock()
		requests := peer.requests
		peer.requests = make(map[string]*requestCall)
		peer.mu.Unlock()
		for _, call := range requests {
			call.end(&MessageError{Code: "backhaul_closed", Message: "the backhaul DataChannel closed"})
		}
	})
	return peer
}

func (peer *Peer) WaitReady(ctx context.Context) error { return peer.connection.WaitReady(ctx) }
func (peer *Peer) Connected() bool                     { return peer.connection.Connected() }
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
	peer.mu.Lock()
	call := peer.requests[message.RequestID]
	if message.MessageType == MessageProbeEnd {
		delete(peer.requests, message.RequestID)
	}
	peer.mu.Unlock()
	switch message.MessageType {
	case MessageProbeEvent:
		if call == nil || message.Event == nil {
			return
		}
		if !call.push(*message.Event) {
			peer.finishRequest(message.RequestID, &MessageError{Code: "backpressure_exceeded", Message: "the hub request queue overflowed"})
			_ = sendMessage(peer.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeCancel, RequestID: message.RequestID})
		}
	case MessageProbeEnd:
		if call != nil {
			call.end(message.Error)
		}
	default:
		peer.Close()
	}
}

func (peer *Peer) finishRequest(requestID string, messageError *MessageError) {
	peer.mu.Lock()
	call := peer.requests[requestID]
	delete(peer.requests, requestID)
	peer.mu.Unlock()
	if call != nil {
		call.end(messageError)
	}
}

func requestError(messageError *MessageError) error {
	if messageError == nil {
		return nil
	}
	if messageError.Code == "" {
		return fmt.Errorf("backhaul request ended with an unspecified error")
	}
	return fmt.Errorf("backhaul request failed: %s", messageError.Code)
}

func (peer *Peer) enrich(ctx context.Context, event pinger.PingEvent) pinger.PingEvent {
	if peer.enricher == nil {
		return event
	}
	return peer.enricher(ctx, event)
}

// Ping implements the streaming probe shape while all transport messages
// remain correlated JSON DataChannel messages.
func (peer *Peer) Ping(ctx context.Context, request pinger.SimplePingRequest) <-chan pinger.PingEvent {
	output := make(chan pinger.PingEvent)
	go func() {
		defer close(output)
		emitError := func(err error) {
			select {
			case output <- pinger.PingEvent{Error: err}:
			case <-ctx.Done():
			}
		}
		if !peer.Connected() {
			emitError(fmt.Errorf("backhaul DataChannel is not connected"))
			return
		}
		requestID := uuid.NewString()
		call := newRequestCall()
		peer.mu.Lock()
		peer.requests[requestID] = call
		peer.mu.Unlock()
		defer peer.finishRequest(requestID, nil)
		wireRequest := NewProbeRequest(request)
		if err := sendMessage(peer.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeRequest, RequestID: requestID, Request: &wireRequest}); err != nil {
			peer.finishRequest(requestID, nil)
			emitError(err)
			return
		}
		for {
			event, ended, messageError := call.pop()
			if event != nil {
				enriched := peer.enrich(ctx, *event)
				select {
				case output <- enriched:
				case <-ctx.Done():
					_ = sendMessage(peer.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeCancel, RequestID: requestID})
					return
				}
				continue
			}
			if ended {
				if err := requestError(messageError); err != nil {
					emitError(err)
				}
				return
			}
			select {
			case <-call.notify:
			case <-ctx.Done():
				_ = sendMessage(peer.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeCancel, RequestID: requestID})
				peer.finishRequest(requestID, nil)
				return
			}
		}
	}()
	return output
}

type RemotePinger struct {
	Peer    *Peer
	Request pinger.SimplePingRequest
}

func (pingerRemote *RemotePinger) Ping(ctx context.Context) <-chan pinger.PingEvent {
	if pingerRemote == nil || pingerRemote.Peer == nil {
		output := make(chan pinger.PingEvent, 1)
		output <- pinger.PingEvent{Error: fmt.Errorf("backhaul peer is unavailable")}
		close(output)
		return output
	}
	return pingerRemote.Peer.Ping(ctx, pingerRemote.Request)
}
