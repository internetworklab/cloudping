package backhaul

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

type Config struct {
	Configuration               webrtc.Configuration
	SettingEngine               webrtc.SettingEngine
	SignalingTimeout            time.Duration
	BufferedAmountHighWatermark uint64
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

type connection struct {
	pc        *webrtc.PeerConnection
	channel   *webrtc.DataChannel
	high      uint64
	ready     chan struct{}
	done      chan struct{}
	readyOnce sync.Once
	closeOnce sync.Once
	sendMu    sync.Mutex
	connected atomic.Bool
	onClose   func()
}

func newConnection(pc *webrtc.PeerConnection, high uint64) *connection {
	connection := &connection{pc: pc, high: high, ready: make(chan struct{}), done: make(chan struct{})}
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			connection.close()
		}
	})
	return connection
}

func validChannel(channel *webrtc.DataChannel) bool {
	return channel != nil && channel.Label() == DataChannelLabel && channel.Ordered() &&
		channel.MaxRetransmits() == nil && channel.MaxPacketLifeTime() == nil && !channel.Negotiated()
}

func (connection *connection) attach(channel *webrtc.DataChannel, onMessage func(webrtc.DataChannelMessage)) {
	connection.channel = channel
	channel.OnOpen(func() {
		connection.connected.Store(true)
		connection.readyOnce.Do(func() { close(connection.ready) })
	})
	channel.OnMessage(onMessage)
	channel.OnClose(connection.close)
	channel.OnError(func(error) { connection.close() })
}

func (connection *connection) waitReady(ctx context.Context) error {
	select {
	case <-connection.ready:
		return nil
	case <-connection.done:
		return fmt.Errorf("backhaul DataChannel closed before opening")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (connection *connection) send(message Message) error {
	encoded, err := encodeMessage(message)
	if err != nil {
		return err
	}
	connection.sendMu.Lock()
	defer connection.sendMu.Unlock()
	if !connection.connected.Load() || connection.channel == nil {
		return fmt.Errorf("backhaul DataChannel is not open")
	}
	if connection.channel.BufferedAmount()+uint64(len(encoded)) > connection.high {
		return ErrBackpressure
	}
	if err := connection.channel.SendText(string(encoded)); err != nil {
		return fmt.Errorf("send backhaul message: %w", err)
	}
	return nil
}

func (connection *connection) close() {
	connection.closeOnce.Do(func() {
		connection.connected.Store(false)
		close(connection.done)
		if connection.onClose != nil {
			connection.onClose()
		}
		_ = connection.pc.Close()
	})
}

func gatheringComplete(ctx context.Context, pc *webrtc.PeerConnection) error {
	complete := webrtc.GatheringCompletePromise(pc)
	select {
	case <-complete:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func signalingContext(ctx context.Context, config Config) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, config.signalingTimeout())
}
