package taskclient

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/pion/webrtc/v4"
)

func notifyRTCError(errs chan<- error, err error) {
	select {
	case errs <- err:
	default:
	}
}

func (c *Client) subscribeWebRTC(ctx context.Context, taskID string, consumer *streamConsumer, onReady func()) error {
	started := time.Now()
	record := func(stage, state string) {
		if c.TimingObserver != nil {
			c.TimingObserver(datachannel.TimingEvent{SessionID: taskID, Role: "task-client", Stage: stage, State: state, At: time.Now(), Elapsed: time.Since(started)})
		}
	}
	signalingTimeout := c.SignalingTimeout
	if signalingTimeout <= 0 {
		signalingTimeout = 15 * time.Second
	}
	signalingCtx, cancelSignaling := context.WithTimeout(ctx, signalingTimeout)
	defer cancelSignaling()
	api := c.WebRTCAPI
	if api == nil {
		api = webrtc.NewAPI()
	}
	// The CLI is the active offerer. The hub advertises its public UDPMux host
	// candidates, so the client needs no STUN or TURN configuration.
	peer, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return fmt.Errorf("create WebRTC peer: %w", err)
	}
	defer peer.Close()
	sessionID := uuid.NewString()
	candidates := datachannel.NewCandidateQueue(peer, task.SchemaVersion, sessionID)
	defer candidates.Close()
	channel, err := peer.CreateDataChannel(task.DataChannelLabel, nil)
	if err != nil {
		return fmt.Errorf("create task DataChannel: %w", err)
	}
	messages := make(chan task.StreamMessage, 128)
	errs := make(chan error, 1)
	opened := make(chan struct{})
	closed := make(chan struct{})
	var openOnce, closeOnce sync.Once
	channel.OnOpen(func() {
		record("datachannel_open", "")
		openOnce.Do(func() { close(opened) })
	})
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
	peer.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		record("ice_state", state.String())
	})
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
	if err := peer.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("set local WebRTC offer: %w", err)
	}
	signaling, err := c.dialRTCSignaling(signalingCtx)
	if err != nil {
		return fmt.Errorf("exchange WebRTC offer: %w", err)
	}
	record("control_connected", string(signaling.transport()))
	defer signaling.Close()
	go func() {
		<-signalingCtx.Done()
		_ = signaling.Close()
	}()
	if err := signaling.write(nodereg.MessagePayload{TaskOffer: &datachannel.SubscriptionOffer{TaskID: taskID, AfterStreamSeq: consumer.next - 1, Token: &c.token, SessionID: sessionID, Description: offer}}); err != nil {
		return fmt.Errorf("send WebRTC offer: %w", err)
	}
	var answer nodereg.MessagePayload
	if err := signaling.read(&answer); err != nil {
		return fmt.Errorf("read WebRTC answer: %w", err)
	}
	record("answer_received", "")
	if answer.TaskError != nil {
		return fmt.Errorf("hub rejected RTC session: %s", answer.TaskError.Code)
	}
	if answer.TaskAnswer == nil || answer.TaskAnswer.ProtocolVersion != task.SchemaVersion || answer.TaskAnswer.SessionID != sessionID || answer.TaskAnswer.Description.Type != webrtc.SDPTypeAnswer {
		return fmt.Errorf("hub returned an invalid or stale WebRTC answer")
	}
	if err := peer.SetRemoteDescription(answer.TaskAnswer.Description); err != nil {
		return fmt.Errorf("set remote WebRTC answer: %w", err)
	}
	localDone := make(chan error, 1)
	go func() {
		err := datachannel.ForwardCandidates(signalingCtx, candidates, func(signal datachannel.CandidateSignal) error {
			return signaling.write(nodereg.MessagePayload{TaskCandidate: &signal})
		})
		localDone <- err
		if err != nil && signalingCtx.Err() == nil {
			notifyRTCError(errs, fmt.Errorf("send trickle ICE candidates: %w", err))
			_ = signaling.Close()
		}
	}()
	remoteDone := make(chan error, 1)
	go func() {
		for {
			var payload nodereg.MessagePayload
			if err := signaling.read(&payload); err != nil {
				remoteDone <- err
				if signalingCtx.Err() == nil {
					notifyRTCError(errs, fmt.Errorf("receive trickle ICE candidates: %w", err))
				}
				return
			}
			if payload.TaskCandidate == nil {
				remoteDone <- fmt.Errorf("received a non-candidate Task signaling message")
				notifyRTCError(errs, fmt.Errorf("received a non-candidate Task signaling message"))
				_ = signaling.Close()
				return
			}
			if err := datachannel.AddRemoteCandidate(peer, *payload.TaskCandidate, task.SchemaVersion, sessionID); err != nil {
				remoteDone <- err
				notifyRTCError(errs, err)
				_ = signaling.Close()
				return
			}
			if payload.TaskCandidate.EndOfCandidates {
				remoteDone <- nil
				return
			}
		}
	}()
	go func() {
		<-localDone
		<-remoteDone
		_ = signaling.Close()
	}()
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
