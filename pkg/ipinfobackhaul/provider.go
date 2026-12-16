package ipinfobackhaul

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/pion/webrtc/v4"
)

type LookupHandler interface {
	Lookup(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error)
}

type LookupHandlerFunc func(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error)

func (function LookupHandlerFunc) Lookup(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	return function(ctx, ip)
}

type Provider struct {
	connection *datachannel.Channel
	handler    LookupHandler
	mu         sync.Mutex
	requests   map[string]context.CancelFunc
}

func NewProvider(ctx context.Context, config Config, handler LookupHandler) (*Provider, *Signal, error) {
	if handler == nil {
		return nil, nil, fmt.Errorf("IPInfo lookup handler is required")
	}
	var dispatcher atomic.Pointer[Provider]
	connection, offer, err := datachannel.NewOffer(ctx, config, ProtocolVersion, DataChannelLabel, func(raw webrtc.DataChannelMessage) {
		if provider := dispatcher.Load(); provider != nil {
			provider.handleRawMessage(raw)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	provider := &Provider{connection: connection, handler: handler, requests: make(map[string]context.CancelFunc)}
	provider.connection.SetOnClose(provider.cancelAll)
	dispatcher.Store(provider)
	return provider, offer, nil
}

func (provider *Provider) WaitReady(ctx context.Context) error {
	return provider.connection.WaitReady(ctx)
}
func (provider *Provider) Connected() bool       { return provider.connection.Connected() }
func (provider *Provider) Done() <-chan struct{} { return provider.connection.Done() }
func (provider *Provider) Close()                { provider.connection.Close() }
func (provider *Provider) AcceptAnswer(answer Signal) error {
	return provider.connection.AcceptAnswer(answer)
}
func (provider *Provider) NextCandidate(ctx context.Context) (CandidateSignal, error) {
	return provider.connection.NextCandidate(ctx)
}
func (provider *Provider) AddCandidate(signal CandidateSignal) error {
	return provider.connection.AddCandidate(signal)
}

func (provider *Provider) handleRawMessage(raw webrtc.DataChannelMessage) {
	message, err := decodeMessage(raw)
	if err != nil {
		provider.Close()
		return
	}
	switch message.MessageType {
	case MessageQuery:
		provider.startQuery(message)
	case MessageCancel:
		provider.mu.Lock()
		cancel := provider.requests[message.RequestID]
		provider.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	default:
		provider.Close()
	}
}

func (provider *Provider) startQuery(message Message) {
	if message.Query == nil {
		provider.finishWithError(message.RequestID, "invalid_request")
		return
	}
	address, err := netip.ParseAddr(message.Query.IP)
	if err != nil {
		provider.finishWithError(message.RequestID, "invalid_request")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	provider.mu.Lock()
	if _, exists := provider.requests[message.RequestID]; exists {
		provider.mu.Unlock()
		cancel()
		provider.finishWithError(message.RequestID, "invalid_request")
		return
	}
	provider.requests[message.RequestID] = cancel
	provider.mu.Unlock()
	go provider.runQuery(ctx, cancel, message.RequestID, address.String())
}

func (provider *Provider) runQuery(ctx context.Context, cancel context.CancelFunc, requestID, ip string) {
	defer cancel()
	defer func() {
		provider.mu.Lock()
		delete(provider.requests, requestID)
		provider.mu.Unlock()
	}()
	result, err := provider.handler.Lookup(ctx, ip)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		provider.finishWithError(requestID, "provider_error")
		return
	}
	_ = sendMessage(provider.connection, Message{
		ProtocolVersion: ProtocolVersion, MessageType: MessageResult, RequestID: requestID, Result: result,
	})
}

func (provider *Provider) finishWithError(requestID, code string) {
	_ = sendMessage(provider.connection, Message{
		ProtocolVersion: ProtocolVersion, MessageType: MessageErrorResult, RequestID: requestID,
		Error: &MessageError{Code: code, Message: "the IPInfo provider could not complete the query"},
	})
}

func (provider *Provider) cancelAll() {
	provider.mu.Lock()
	requests := make([]context.CancelFunc, 0, len(provider.requests))
	for _, cancel := range provider.requests {
		requests = append(requests, cancel)
	}
	provider.mu.Unlock()
	for _, cancel := range requests {
		cancel()
	}
}
