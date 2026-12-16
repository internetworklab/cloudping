package backhaul

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/pion/webrtc/v4"
)

// ProbeRunner is implemented by both a resident agent and a short-lived CLI agent.
// Implementations must stop their event stream when ctx is canceled.
type ProbeRunner interface {
	Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent
}

type Agent struct {
	connection *datachannel.Channel
	runner     ProbeRunner
	nodeName   string
	mu         sync.Mutex
	requests   map[string]context.CancelFunc
}

func NewAgent(ctx context.Context, config Config, nodeName string, runner ProbeRunner) (*Agent, *Signal, error) {
	if nodeName == "" || runner == nil {
		return nil, nil, fmt.Errorf("backhaul node name and probe runner are required")
	}
	var dispatcher atomic.Pointer[Agent]
	connection, offer, err := datachannel.NewOffer(ctx, config, ProtocolVersion, DataChannelLabel, func(raw webrtc.DataChannelMessage) {
		if agent := dispatcher.Load(); agent != nil {
			agent.handleRawMessage(raw)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	agent := &Agent{connection: connection, runner: runner, nodeName: nodeName, requests: make(map[string]context.CancelFunc)}
	agent.connection.SetOnClose(agent.cancelAll)
	dispatcher.Store(agent)
	return agent, offer, nil
}

func (agent *Agent) SessionID() string                   { return agent.connection.SessionID() }
func (agent *Agent) WaitReady(ctx context.Context) error { return agent.connection.WaitReady(ctx) }
func (agent *Agent) Connected() bool                     { return agent.connection.Connected() }
func (agent *Agent) Done() <-chan struct{}               { return agent.connection.Done() }
func (agent *Agent) Close()                              { agent.connection.Close() }

func (agent *Agent) AcceptAnswer(answer Signal) error {
	return agent.connection.AcceptAnswer(answer)
}

func (agent *Agent) NextCandidate(ctx context.Context) (CandidateSignal, error) {
	return agent.connection.NextCandidate(ctx)
}

func (agent *Agent) AddCandidate(signal CandidateSignal) error {
	return agent.connection.AddCandidate(signal)
}

func (agent *Agent) handleRawMessage(raw webrtc.DataChannelMessage) {
	message, err := decodeMessage(raw)
	if err != nil {
		agent.Close()
		return
	}
	switch message.MessageType {
	case MessageProbeRequest:
		agent.startRequest(message)
	case MessageProbeCancel:
		agent.mu.Lock()
		cancel := agent.requests[message.RequestID]
		agent.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	default:
		agent.Close()
	}
}

func (agent *Agent) startRequest(message Message) {
	if message.Request == nil {
		agent.finishWithError(message.RequestID, "invalid_request", "probe request is required")
		return
	}
	request, err := message.Request.SimplePingRequest()
	if err != nil || len(request.From) != 1 || request.From[0] != agent.nodeName {
		agent.finishWithError(message.RequestID, "invalid_request", "probe request is invalid or names another source")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	agent.mu.Lock()
	if _, exists := agent.requests[message.RequestID]; exists {
		agent.mu.Unlock()
		cancel()
		agent.Close()
		return
	}
	agent.requests[message.RequestID] = cancel
	agent.mu.Unlock()
	go agent.runRequest(ctx, cancel, message.RequestID, request)
}

func (agent *Agent) runRequest(ctx context.Context, cancel context.CancelFunc, requestID string, request *pinger.SimplePingRequest) {
	defer cancel()
	defer func() {
		agent.mu.Lock()
		delete(agent.requests, requestID)
		agent.mu.Unlock()
	}()
	events := agent.runner.Probe(ctx, request)
	if events == nil {
		agent.finishWithError(requestID, "probe_runner_unavailable", "the probe runner returned no event stream")
		return
	}
	for event := range events {
		if err := sendMessage(agent.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeEvent, RequestID: requestID, Event: &event}); err != nil {
			agent.Close()
			return
		}
	}
	if err := sendMessage(agent.connection, Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeEnd, RequestID: requestID}); err != nil {
		agent.Close()
	}
}

func (agent *Agent) finishWithError(requestID, code, message string) {
	_ = sendMessage(agent.connection, Message{
		ProtocolVersion: ProtocolVersion, MessageType: MessageProbeEnd, RequestID: requestID,
		Error: &MessageError{Code: code, Message: message},
	})
}

func (agent *Agent) cancelAll() {
	agent.mu.Lock()
	requests := make([]context.CancelFunc, 0, len(agent.requests))
	for _, cancel := range agent.requests {
		requests = append(requests, cancel)
	}
	agent.mu.Unlock()
	for _, cancel := range requests {
		cancel()
	}
}
