// Package backhaul implements the hub-agent WebRTC data plane. Control
// transports live in nodereg; this package deliberately knows nothing about HTTP.
package backhaul

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/pion/webrtc/v4"
)

const (
	ProtocolVersion                    = "1.0"
	DataChannelLabel                   = "cloudping.backhaul.v1"
	MaxMessageBytes                    = 4 * 1024 * 1024
	DefaultBufferedAmountHighWatermark = 4 * 1024 * 1024
)

type MessageType string

const (
	MessageProbeRequest MessageType = "probe.request.v1"
	MessageProbeCancel  MessageType = "probe.cancel.v1"
	MessageProbeEvent   MessageType = "probe.event.v1"
	MessageProbeEnd     MessageType = "probe.end.v1"
)

var ErrBackpressure = errors.New("backhaul DataChannel backpressure exceeded")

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

type MessageError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Message struct {
	ProtocolVersion string            `json:"protocol_version"`
	MessageType     MessageType       `json:"message_type"`
	RequestID       string            `json:"request_id"`
	Request         *ProbeRequest     `json:"request,omitempty"`
	Event           *pinger.PingEvent `json:"event,omitempty"`
	Error           *MessageError     `json:"error,omitempty"`
}

func encodeMessage(message Message) ([]byte, error) {
	if message.ProtocolVersion != ProtocolVersion || message.RequestID == "" {
		return nil, fmt.Errorf("invalid backhaul message envelope")
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("marshal backhaul message: %w", err)
	}
	if len(encoded) > MaxMessageBytes {
		return nil, fmt.Errorf("backhaul message exceeds %d bytes", MaxMessageBytes)
	}
	return encoded, nil
}

func decodeMessage(raw webrtc.DataChannelMessage) (Message, error) {
	var message Message
	if !raw.IsString || len(raw.Data) == 0 || len(raw.Data) > MaxMessageBytes {
		return message, fmt.Errorf("invalid backhaul text message size")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw.Data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return message, fmt.Errorf("decode backhaul message: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return message, fmt.Errorf("backhaul message must contain one JSON value")
	}
	if message.ProtocolVersion != ProtocolVersion || message.RequestID == "" {
		return Message{}, fmt.Errorf("unsupported backhaul message envelope")
	}
	return message, nil
}
