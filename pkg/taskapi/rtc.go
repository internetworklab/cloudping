package taskapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/pion/webrtc/v4"
)

var errBackpressure = errors.New("subscription backpressure exceeded")

type rtcSession struct {
	id          string
	taskID      string
	ownerID     string
	pc          *webrtc.PeerConnection
	cancel      context.CancelFunc
	done        chan struct{}
	closeOnce   sync.Once
	sendMu      sync.Mutex
	stateMu     sync.Mutex
	highestSent int64
	lastAcked   int64
}

func (s *rtcSession) close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.pc.Close()
		close(s.done)
	})
}

func (s *rtcSession) sent(seq int64) {
	s.stateMu.Lock()
	s.highestSent = seq
	s.stateMu.Unlock()
}

func (s *rtcSession) ack(seq int64) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if seq > s.highestSent {
		return fmt.Errorf("ack %d exceeds highest sent seq %d", seq, s.highestSent)
	}
	if seq > s.lastAcked {
		s.lastAcked = seq
	}
	return nil
}

func (s *rtcSession) acked() int64 {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.lastAcked
}

type rtcSessionRequest struct {
	Offer          webrtc.SessionDescription `json:"offer"`
	AfterStreamSeq int64                     `json:"after_stream_seq"`
}

type rtcSessionResponse struct {
	RTCSessionID string                    `json:"rtc_session_id"`
	Answer       webrtc.SessionDescription `json:"answer"`
}

func (h *Hub) createRTCSession(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var request rtcSessionRequest
	if err := decodeJSON(w, r, &request, 1024*1024); err != nil {
		writeProblem(w, r, err)
		return
	}
	if request.Offer.Type != webrtc.SDPTypeOffer || request.Offer.SDP == "" || request.AfterStreamSeq < 0 {
		writeProblem(w, r, &task.ValidationError{Field: "offer", Message: "a non-empty SDP offer and non-negative after_stream_seq are required"})
		return
	}
	if request.AfterStreamSeq > created.LastEventSeq {
		writeProblem(w, r, fmt.Errorf("%w: cursor exceeds committed watermark", task.ErrConflict))
		return
	}
	pc, err := h.webrtcAPI.NewPeerConnection(webrtc.Configuration{ICEServers: h.config.ICEServers, ICETransportPolicy: h.config.ICETransportPolicy})
	if err != nil {
		writeProblem(w, r, fmt.Errorf("create WebRTC peer: %w", err))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	session := &rtcSession{id: uuid.NewString(), taskID: created.TaskID, ownerID: created.Owner.OwnerID, pc: pc, cancel: cancel, done: make(chan struct{}), lastAcked: request.AfterStreamSeq}
	keep := false
	defer func() {
		if !keep {
			session.close()
		}
	}()
	var channelSeen atomic.Bool
	pc.OnDataChannel(func(channel *webrtc.DataChannel) {
		if !channelSeen.CompareAndSwap(false, true) || channel.Label() != task.DataChannelLabel || !channel.Ordered() || channel.MaxRetransmits() != nil || channel.MaxPacketLifeTime() != nil || channel.Negotiated() {
			_ = channel.Close()
			session.close()
			return
		}
		h.configureDataChannel(ctx, session, channel, request.AfterStreamSeq)
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			h.removeSession(session.id)
		}
	})
	if err := pc.SetRemoteDescription(request.Offer); err != nil {
		writeProblem(w, r, &task.ValidationError{Field: "offer", Message: "Pion rejected the SDP offer"})
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		writeProblem(w, r, fmt.Errorf("create WebRTC answer: %w", err))
		return
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		writeProblem(w, r, fmt.Errorf("set WebRTC answer: %w", err))
		return
	}
	select {
	case <-gathered:
	case <-r.Context().Done():
		writeProblem(w, r, r.Context().Err())
		return
	case <-time.After(h.config.SignalingTimeout):
		writeProblem(w, r, context.DeadlineExceeded)
		return
	}
	h.sessionMu.Lock()
	h.sessions[session.id] = session
	h.sessionMu.Unlock()
	keep = true
	writeJSON(w, http.StatusCreated, rtcSessionResponse{RTCSessionID: session.id, Answer: *pc.LocalDescription()})
}

func closeDataChannel(session *rtcSession, channel *webrtc.DataChannel) {
	session.cancel()
	if err := channel.GracefulClose(); err != nil {
		session.close()
	}
}

func (h *Hub) configureDataChannel(ctx context.Context, session *rtcSession, channel *webrtc.DataChannel, after int64) {
	channel.SetBufferedAmountLowThreshold(h.config.BufferedAmountLowWatermark)
	send := func(message task.StreamMessage) error {
		encoded, err := task.EncodeStreamMessage(message)
		if err != nil {
			return err
		}
		session.sendMu.Lock()
		defer session.sendMu.Unlock()
		if channel.BufferedAmount()+uint64(len(encoded)) > h.config.BufferedAmountHighWatermark {
			return errBackpressure
		}
		if err := channel.SendText(string(encoded)); err != nil {
			return err
		}
		if message.Event != nil {
			session.sent(message.Event.StreamSeq)
		}
		return nil
	}
	channel.OnMessage(func(raw webrtc.DataChannelMessage) {
		message, err := task.DecodeStreamMessage(raw.Data)
		if err != nil || message.TaskID != session.taskID || message.SubscriptionID != session.id {
			_ = send(streamError(session.taskID, session.id, "invalid_stream_message", session.acked()))
			closeDataChannel(session, channel)
			return
		}
		switch message.MessageType {
		case "stream.ack.v1":
			if message.AckedStreamSeq == nil || *message.AckedStreamSeq < after {
				_ = send(streamError(session.taskID, session.id, "invalid_ack", session.acked()))
				closeDataChannel(session, channel)
				return
			}
			if err := session.ack(*message.AckedStreamSeq); err != nil {
				_ = send(streamError(session.taskID, session.id, "invalid_ack", session.acked()))
				closeDataChannel(session, channel)
			}
		case "stream.ping.v1":
			_ = send(task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.pong.v1", TaskID: session.taskID, SubscriptionID: session.id})
		case "stream.unsubscribe.v1":
			session.close()
		default:
			_ = send(streamError(session.taskID, session.id, "unexpected_client_message", session.acked()))
			closeDataChannel(session, channel)
		}
	})
	channel.OnClose(func() { session.close() })
	channel.OnError(func(error) { session.close() })
	channel.OnOpen(func() {
		go func() {
			err := ServeStream(ctx, h.store, session.taskID, session.id, after, true, h.config.HeartbeatInterval, send)
			if err != nil && ctx.Err() == nil {
				code := "subscription_interrupted"
				if errors.Is(err, errBackpressure) {
					code = "subscription_backpressure_exceeded"
				}
				_ = send(streamError(session.taskID, session.id, code, session.acked()))
				session.close()
			}
		}()
	})
}

func (h *Hub) removeSession(id string) {
	h.sessionMu.Lock()
	session := h.sessions[id]
	delete(h.sessions, id)
	h.sessionMu.Unlock()
	if session != nil {
		session.close()
	}
}

func (h *Hub) deleteRTCSession(w http.ResponseWriter, r *http.Request) {
	owner, ok := requireOwner(w, r)
	if !ok {
		return
	}
	h.sessionMu.Lock()
	session := h.sessions[r.PathValue("sessionID")]
	h.sessionMu.Unlock()
	if session == nil || session.ownerID != owner.OwnerID {
		writeProblem(w, r, task.ErrNotFound)
		return
	}
	h.removeSession(session.id)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) Close() error {
	h.closeOnce.Do(func() {
		h.executorMu.Lock()
		h.executorClosing = true
		h.cancel()
		h.executorMu.Unlock()
		h.sessionMu.Lock()
		ids := make([]string, 0, len(h.sessions))
		for id := range h.sessions {
			ids = append(ids, id)
		}
		h.sessionMu.Unlock()
		for _, id := range ids {
			h.removeSession(id)
		}
		h.executors.Wait()
	})
	return nil
}
