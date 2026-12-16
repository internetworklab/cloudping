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
	"github.com/internetworklab/cloudping/pkg/datachannel"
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
	reaper      *time.Timer
	sendMu      sync.Mutex
	stateMu     sync.Mutex
	highestSent int64
	lastAcked   int64

	candidates     *datachannel.CandidateQueue
	opened         atomic.Bool
	iceMu          sync.Mutex
	remoteComplete bool
}

func (s *rtcSession) close() {
	s.closeOnce.Do(func() {
		if s.reaper != nil {
			s.reaper.Stop()
		}
		s.cancel()
		if s.candidates != nil {
			s.candidates.Close()
		}
		_ = s.pc.Close()
		close(s.done)
	})
}

func (s *rtcSession) NextCandidate(ctx context.Context) (datachannel.CandidateSignal, error) {
	return s.candidates.Next(ctx)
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
	RTCSessionID   string                    `json:"rtc_session_id"`
}

func (h *Hub) newRTCSession(created task.Task, request rtcSessionRequest) (*rtcSession, webrtc.SessionDescription, error) {
	if request.Offer.Type != webrtc.SDPTypeOffer || request.Offer.SDP == "" || request.AfterStreamSeq < 0 {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("invalid Task RTC offer")
	}
	if request.AfterStreamSeq > created.LastEventSeq {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("cursor exceeds committed watermark")
	}
	sessionID := request.RTCSessionID
	if _, err := uuid.Parse(sessionID); err != nil {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("a UUID is required for trickle ICE")
	}
	pc, err := h.webrtcAPI.NewPeerConnection(webrtc.Configuration{ICETransportPolicy: h.config.ICETransportPolicy})
	if err != nil {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("create WebRTC peer: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	session := &rtcSession{id: sessionID, taskID: created.TaskID, ownerID: created.Owner.OwnerID, pc: pc, cancel: cancel, done: make(chan struct{}), lastAcked: request.AfterStreamSeq}
	session.candidates = datachannel.NewCandidateQueue(pc, task.SchemaVersion, sessionID)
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
		return nil, webrtc.SessionDescription{}, fmt.Errorf("set remote Task offer: %w", err)
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("create WebRTC answer: %w", err)
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return nil, webrtc.SessionDescription{}, fmt.Errorf("set WebRTC answer: %w", err)
	}
	h.sessionMu.Lock()
	if _, exists := h.sessions[session.id]; exists {
		h.sessionMu.Unlock()
		return nil, webrtc.SessionDescription{}, fmt.Errorf("RTC session ID already exists")
	}
	h.sessions[session.id] = session
	h.sessionMu.Unlock()
	session.reaper = time.AfterFunc(h.config.SignalingTimeout, func() {
		if !session.opened.Load() {
			h.removeSession(session.id)
		}
	})
	keep = true
	return session, answer, nil
}

func (h *Hub) AnswerTaskOffer(ctx context.Context, subject string, offer datachannel.SubscriptionOffer) (datachannel.CandidateSource, *datachannel.Signal, error) {
	created, err := h.store.GetTask(ctx, offer.TaskID, "subject:"+subject)
	if err != nil {
		return nil, nil, err
	}
	session, answer, err := h.newRTCSession(created, rtcSessionRequest{Offer: offer.Description, AfterStreamSeq: offer.AfterStreamSeq, RTCSessionID: offer.SessionID})
	if err != nil {
		return nil, nil, err
	}
	return session, &datachannel.Signal{ProtocolVersion: task.SchemaVersion, SessionID: session.id, Description: answer}, nil
}

func (h *Hub) AddTaskCandidate(sessionID string, signal datachannel.CandidateSignal) error {
	h.sessionMu.Lock()
	session := h.sessions[sessionID]
	h.sessionMu.Unlock()
	if session == nil {
		return fmt.Errorf("Task RTC session not found")
	}
	session.iceMu.Lock()
	defer session.iceMu.Unlock()
	if session.remoteComplete {
		return fmt.Errorf("candidate arrived after end-of-candidates")
	}
	if err := datachannel.AddRemoteCandidate(session.pc, signal, task.SchemaVersion, session.id); err != nil {
		return err
	}
	if signal.EndOfCandidates {
		session.remoteComplete = true
	}
	return nil
}

func (h *Hub) CloseTaskSession(sessionID string) {
	h.removeSession(sessionID)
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
		session.opened.Store(true)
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
