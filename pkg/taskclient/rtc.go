package taskclient

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/pion/webrtc/v4"
)

type rtcSessionRequest struct {
	Offer          webrtc.SessionDescription `json:"offer"`
	AfterStreamSeq int64                     `json:"after_stream_seq"`
}

type rtcSessionResponse struct {
	SessionID string                    `json:"rtc_session_id"`
	Answer    webrtc.SessionDescription `json:"answer"`
}

func notifyRTCError(errs chan<- error, err error) {
	select {
	case errs <- err:
	default:
	}
}

func (c *Client) subscribeWebRTC(ctx context.Context, taskID string, consumer *streamConsumer, onReady func()) error {
	signalingTimeout := c.SignalingTimeout
	if signalingTimeout <= 0 {
		signalingTimeout = 15 * time.Second
	}
	signalingCtx, cancelSignaling := context.WithTimeout(ctx, signalingTimeout)
	defer cancelSignaling()
	iceServers, err := c.ICEServers(signalingCtx)
	if err != nil {
		return err
	}
	api := c.WebRTCAPI
	if api == nil {
		api = webrtc.NewAPI()
	}
	// The CLI is the active offerer. Client-side ICE servers come from the
	// authenticated hub response and remain in memory only.
	peer, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers})
	if err != nil {
		return fmt.Errorf("create WebRTC peer: %w", err)
	}
	defer peer.Close()
	channel, err := peer.CreateDataChannel(task.DataChannelLabel, nil)
	if err != nil {
		return fmt.Errorf("create task DataChannel: %w", err)
	}
	messages := make(chan task.StreamMessage, 128)
	errs := make(chan error, 1)
	opened := make(chan struct{})
	closed := make(chan struct{})
	var openOnce, closeOnce sync.Once
	channel.OnOpen(func() { openOnce.Do(func() { close(opened) }) })
	channel.OnMessage(func(raw webrtc.DataChannelMessage) {
		message, err := task.DecodeStreamMessage(raw.Data)
		if err != nil {
			notifyRTCError(errs, fmt.Errorf("decode DataChannel message: %w", err))
			return
		}
		messages <- message
	})
	channel.OnError(func(err error) { notifyRTCError(errs, fmt.Errorf("DataChannel error: %w", err)) })
	channel.OnClose(func() { closeOnce.Do(func() { close(closed) }) })
	peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed {
			notifyRTCError(errs, fmt.Errorf("WebRTC connection failed"))
		}
		if state == webrtc.PeerConnectionStateClosed {
			closeOnce.Do(func() { close(closed) })
		}
	})
	offer, err := peer.CreateOffer(nil)
	if err != nil {
		return fmt.Errorf("create WebRTC offer: %w", err)
	}
	gathered := webrtc.GatheringCompletePromise(peer)
	if err := peer.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("set local WebRTC offer: %w", err)
	}
	select {
	case <-gathered:
	case <-signalingCtx.Done():
		return fmt.Errorf("gather WebRTC candidates: %w", signalingCtx.Err())
	}
	var answer rtcSessionResponse
	_, err = c.doJSON(signalingCtx, http.MethodPost, "/v1/tasks/"+taskID+"/rtc-sessions", rtcSessionRequest{Offer: *peer.LocalDescription(), AfterStreamSeq: consumer.next - 1}, &answer, nil)
	if err != nil {
		return fmt.Errorf("exchange WebRTC offer: %w", err)
	}
	if answer.SessionID == "" || answer.Answer.Type != webrtc.SDPTypeAnswer {
		return fmt.Errorf("hub returned an invalid WebRTC answer")
	}
	if err := peer.SetRemoteDescription(answer.Answer); err != nil {
		return fmt.Errorf("set remote WebRTC answer: %w", err)
	}
	select {
	case <-opened:
	case err := <-errs:
		return err
	case <-closed:
		return fmt.Errorf("DataChannel closed before opening")
	case <-signalingCtx.Done():
		return fmt.Errorf("open DataChannel: %w", signalingCtx.Err())
	}
	if onReady != nil {
		onReady()
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errs:
			return err
		case <-closed:
			return fmt.Errorf("DataChannel closed before stream.end.v1")
		case message := <-messages:
			ack, end, err := consumer.accept(message)
			if err != nil {
				return err
			}
			if ack != nil {
				encoded, err := task.EncodeStreamMessage(task.StreamMessage{
					ProtocolVersion: task.SchemaVersion, MessageType: "stream.ack.v1", TaskID: taskID,
					SubscriptionID: message.SubscriptionID, AckedStreamSeq: ack,
				})
				if err != nil {
					return fmt.Errorf("encode stream ack: %w", err)
				}
				if err := channel.SendText(string(encoded)); err != nil {
					return fmt.Errorf("send stream ack: %w", err)
				}
			}
			if end {
				return nil
			}
		}
	}
}
