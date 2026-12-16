// Package datachannel provides the business-neutral WebRTC offer/answer and
// ordered reliable DataChannel transport shared by CloudPing data planes.
package datachannel

import (
	"errors"

	"github.com/pion/webrtc/v4"
)

const (
	DefaultMaxMessageBytes             = 4 * 1024 * 1024
	DefaultBufferedAmountHighWatermark = 4 * 1024 * 1024
)

var (
	ErrBackpressure = errors.New("data channel backpressure exceeded")
	ErrNotConnected = errors.New("data channel is not open")
)

type Signal struct {
	ProtocolVersion string                    `json:"protocol_version"`
	SessionID       string                    `json:"session_id"`
	Description     webrtc.SessionDescription `json:"description"`
}

type SignalError struct {
	ProtocolVersion string `json:"protocol_version"`
	SessionID       string `json:"session_id"`
	Code            string `json:"code"`
	Message         string `json:"message"`
}
