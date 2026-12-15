package backhaul

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/pion/webrtc/v4"
)

// ProbeRunner is implemented by both a resident agent and a short-lived CLI agent.
// Implementations must stop their event stream when ctx is canceled.
type ProbeRunner interface {
	Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent
}

type Agent struct {
	connection *connection
	runner     ProbeRunner
	nodeName   string
	sessionID  string
	mu         sync.Mutex
	requests   map[string]context.CancelFunc
}

func NewAgent(ctx context.Context, config Config, nodeName string, runner ProbeRunner) (*Agent, *Signal, error) {
	if nodeName == "" || runner == nil {
		return nil, nil, fmt.Errorf("backhaul node name and probe runner are required")
	}
	ctx, cancel := signalingContext(ctx, config)
	defer cancel()
	api, err := config.api(false)
	if err != nil {
		return nil, nil, err
	}
	pc, err := api.NewPeerConnection(config.Configuration)
	if err != nil {
		return nil, nil, fmt.Errorf("create agent backhaul peer: %w", err)
	}
	agent := &Agent{connection: newConnection(pc, config.highWatermark()), runner: runner, nodeName: nodeName, sessionID: uuid.NewString(), requests: make(map[string]context.CancelFunc)}
	agent.connection.onClose = agent.cancelAll
	keep := false
	defer func() {
		if !keep {
			agent.Close()
		}
	}()
	channel, err := pc.CreateDataChannel(DataChannelLabel, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create backhaul DataChannel: %w", err)
	}
	if !validChannel(channel) {
		return nil, nil, fmt.Errorf("agent created an invalid backhaul DataChannel")
	}
	agent.connection.attach(channel, agent.handleRawMessage)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create backhaul offer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, nil, fmt.Errorf("set backhaul local offer: %w", err)
	}
	if err := gatheringComplete(ctx, pc); err != nil {
		return nil, nil, fmt.Errorf("gather agent backhaul candidates: %w", err)
	}
	keep = true
	return agent, &Signal{ProtocolVersion: ProtocolVersion, SessionID: agent.sessionID, Description: *pc.LocalDescription()}, nil
}

func (agent *Agent) SessionID() string                   { return agent.sessionID }
func (agent *Agent) WaitReady(ctx context.Context) error { return agent.connection.waitReady(ctx) }
func (agent *Agent) Connected() bool                     { return agent.connection.connected.Load() }
func (agent *Agent) Done() <-chan struct{}               { return agent.connection.done }
func (agent *Agent) Close()                              { agent.connection.close() }

func (agent *Agent) AcceptAnswer(answer Signal) error {
	if answer.ProtocolVersion != ProtocolVersion || answer.SessionID != agent.sessionID || answer.Description.Type != webrtc.SDPTypeAnswer || answer.Description.SDP == "" {
		return fmt.Errorf("received an invalid or stale backhaul answer")
	}
	if err := agent.connection.pc.SetRemoteDescription(answer.Description); err != nil {
		return fmt.Errorf("set backhaul remote answer: %w", err)
	}
	return nil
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
		if err := agent.connection.send(Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeEvent, RequestID: requestID, Event: &event}); err != nil {
			agent.Close()
			return
		}
	}
	if err := agent.connection.send(Message{ProtocolVersion: ProtocolVersion, MessageType: MessageProbeEnd, RequestID: requestID}); err != nil {
		agent.Close()
	}
}

func (agent *Agent) finishWithError(requestID, code, message string) {
	_ = agent.connection.send(Message{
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
