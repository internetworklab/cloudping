package datachannel

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// CandidateSignal carries one Trickle ICE update for an existing SDP session.
// EndOfCandidates is signalled separately so the JSON shape remains unambiguous.
type CandidateSignal struct {
	ProtocolVersion string                  `json:"protocol_version"`
	SessionID       string                  `json:"session_id"`
	Candidate       webrtc.ICECandidateInit `json:"candidate"`
	EndOfCandidates bool                    `json:"end_of_candidates,omitempty"`
}

func (signal CandidateSignal) validate(protocolVersion, sessionID string) error {
	if protocolVersion == "" || signal.ProtocolVersion != protocolVersion || sessionID == "" || signal.SessionID != sessionID {
		return fmt.Errorf("received an invalid or stale ICE candidate")
	}
	candidate := strings.TrimSpace(signal.Candidate.Candidate)
	if signal.EndOfCandidates {
		if candidate != "" {
			return fmt.Errorf("end-of-candidates signal contains a candidate")
		}
		return nil
	}
	if candidate == "" {
		return fmt.Errorf("ICE candidate is empty")
	}
	return nil
}

func AddRemoteCandidate(pc *webrtc.PeerConnection, signal CandidateSignal, protocolVersion, sessionID string) error {
	if pc == nil {
		return fmt.Errorf("peer connection is required")
	}
	if err := signal.validate(protocolVersion, sessionID); err != nil {
		return err
	}
	candidate := signal.Candidate
	if signal.EndOfCandidates {
		candidate = webrtc.ICECandidateInit{}
	}
	if err := pc.AddICECandidate(candidate); err != nil {
		return fmt.Errorf("add remote ICE candidate: %w", err)
	}
	return nil
}

// CandidateQueue turns Pion's callback-based gathering into an ordered,
// non-dropping stream. Pion callbacks only append to an in-memory queue and
// never wait for a network signaling writer.
type CandidateQueue struct {
	protocolVersion string
	sessionID       string
	mu              sync.Mutex
	pending         []CandidateSignal
	complete        bool
	notify          chan struct{}
	onComplete      func()
}

func NewCandidateQueue(pc *webrtc.PeerConnection, protocolVersion, sessionID string) *CandidateQueue {
	queue := &CandidateQueue{
		protocolVersion: protocolVersion,
		sessionID:       sessionID,
		notify:          make(chan struct{}, 1),
	}
	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			queue.finish()
			return
		}
		queue.mu.Lock()
		if !queue.complete {
			queue.pending = append(queue.pending, CandidateSignal{
				ProtocolVersion: protocolVersion,
				SessionID:       sessionID,
				Candidate:       candidate.ToJSON(),
			})
			queue.signalLocked()
		}
		queue.mu.Unlock()
	})
	return queue
}

func (queue *CandidateQueue) signalLocked() {
	select {
	case queue.notify <- struct{}{}:
	default:
	}
}

func (queue *CandidateQueue) finish() {
	queue.mu.Lock()
	if !queue.complete {
		queue.complete = true
		queue.pending = append(queue.pending, CandidateSignal{
			ProtocolVersion: queue.protocolVersion,
			SessionID:       queue.sessionID,
			EndOfCandidates: true,
		})
		queue.signalLocked()
	}
	onComplete := queue.onComplete
	queue.mu.Unlock()
	if onComplete != nil {
		onComplete()
	}
}

// Close releases a blocked reader without manufacturing another wire event.
func (queue *CandidateQueue) Close() {
	queue.mu.Lock()
	queue.complete = true
	queue.pending = nil
	queue.signalLocked()
	queue.mu.Unlock()
}

func (queue *CandidateQueue) Next(ctx context.Context) (CandidateSignal, error) {
	for {
		queue.mu.Lock()
		if len(queue.pending) > 0 {
			signal := queue.pending[0]
			queue.pending = queue.pending[1:]
			queue.mu.Unlock()
			return signal, nil
		}
		if queue.complete {
			queue.mu.Unlock()
			return CandidateSignal{}, io.EOF
		}
		queue.mu.Unlock()
		select {
		case <-queue.notify:
		case <-ctx.Done():
			return CandidateSignal{}, ctx.Err()
		}
	}
}

type CandidateSource interface {
	NextCandidate(context.Context) (CandidateSignal, error)
}

func (queue *CandidateQueue) NextCandidate(ctx context.Context) (CandidateSignal, error) {
	return queue.Next(ctx)
}

func ForwardCandidates(ctx context.Context, source CandidateSource, send func(CandidateSignal) error) error {
	if source == nil || send == nil {
		return fmt.Errorf("candidate source and sender are required")
	}
	for {
		signal, err := source.NextCandidate(ctx)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := send(signal); err != nil {
			return fmt.Errorf("send ICE candidate: %w", err)
		}
	}
}

// TimingEvent is a credential-free, high-precision WebRTC lifecycle mark.
type TimingEvent struct {
	SessionID string
	Role      string
	Stage     string
	At        time.Time
	Elapsed   time.Duration
	State     string
}

type TimingObserver func(TimingEvent)

// SubscriptionOffer is the initial Task signaling frame. Business TaskEvents
// never use this frame or the signaling connection.
type SubscriptionOffer struct {
	TaskID         string                    `json:"task_id"`
	AfterStreamSeq int64                     `json:"after_stream_seq"`
	Token          *string                   `json:"token,omitempty"`
	SessionID      string                    `json:"session_id"`
	Description    webrtc.SessionDescription `json:"description"`
}
