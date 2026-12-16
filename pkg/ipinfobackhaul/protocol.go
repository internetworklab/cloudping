// Package ipinfobackhaul implements the Hub-IPInfo Provider WebRTC RPC data plane.
package ipinfobackhaul

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/pion/webrtc/v4"
)

const (
	ProtocolVersion  = "1.0"
	DataChannelLabel = "cloudping.ipinfo.v1"
	MaxMessageBytes  = 256 * 1024
)

type MessageType string

const (
	MessageQuery       MessageType = "ipinfo.query.v1"
	MessageCancel      MessageType = "ipinfo.cancel.v1"
	MessageResult      MessageType = "ipinfo.result.v1"
	MessageErrorResult MessageType = "ipinfo.error.v1"
)

type Config = datachannel.Config
type Signal = datachannel.Signal
type CandidateSignal = datachannel.CandidateSignal
type SignalError = datachannel.SignalError

type Query struct {
	IP string `json:"ip"`
}

type MessageError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Message struct {
	ProtocolVersion string              `json:"protocol_version"`
	MessageType     MessageType         `json:"message_type"`
	RequestID       string              `json:"request_id"`
	Query           *Query              `json:"query,omitempty"`
	Result          *ipinfo.BasicIPInfo `json:"result,omitempty"`
	Error           *MessageError       `json:"error,omitempty"`
}

func encodeMessage(message Message) ([]byte, error) {
	if message.ProtocolVersion != ProtocolVersion || message.RequestID == "" {
		return nil, fmt.Errorf("invalid IPInfo message envelope")
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("marshal IPInfo message: %w", err)
	}
	if len(encoded) > MaxMessageBytes {
		return nil, fmt.Errorf("IPInfo message exceeds %d bytes", MaxMessageBytes)
	}
	return encoded, nil
}

func sendMessage(channel *datachannel.Channel, message Message) error {
	encoded, err := encodeMessage(message)
	if err != nil {
		return err
	}
	return channel.SendText(encoded)
}

func decodeMessage(raw webrtc.DataChannelMessage) (Message, error) {
	var message Message
	if !raw.IsString || len(raw.Data) == 0 || len(raw.Data) > MaxMessageBytes {
		return message, fmt.Errorf("invalid IPInfo text message size")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw.Data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return message, fmt.Errorf("decode IPInfo message: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return message, fmt.Errorf("IPInfo message must contain one JSON value")
	}
	if message.ProtocolVersion != ProtocolVersion || message.RequestID == "" {
		return Message{}, fmt.Errorf("unsupported IPInfo message envelope")
	}
	return message, nil
}
