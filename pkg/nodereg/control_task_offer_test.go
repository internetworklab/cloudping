package nodereg

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/datachannel"

	"github.com/internetworklab/cloudping/pkg/safemap"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/webrtc/v4"
)

type taskOfferCandidateSource struct{ sent bool }

func (source *taskOfferCandidateSource) NextCandidate(context.Context) (datachannel.CandidateSignal, error) {
	if source.sent {
		return datachannel.CandidateSignal{}, io.EOF
	}
	source.sent = true
	return datachannel.CandidateSignal{ProtocolVersion: "1.0", SessionID: "session", EndOfCandidates: true}, nil
}

type taskOfferSignaling struct {
	subject string
	source  *taskOfferCandidateSource
}

func (stub *taskOfferSignaling) AnswerTaskOffer(_ context.Context, subject string, offer datachannel.SubscriptionOffer) (datachannel.CandidateSource, *datachannel.Signal, error) {
	stub.subject = subject
	return stub.source, &datachannel.Signal{ProtocolVersion: "1.0", SessionID: offer.SessionID, Description: webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: "answer"}}, nil
}
func (*taskOfferSignaling) AddTaskCandidate(string, datachannel.CandidateSignal) error { return nil }
func (*taskOfferSignaling) CloseTaskSession(string)                                    {}

func TestTaskOfferUsesContextSubjectAndWritesAnswerBeforeCandidates(t *testing.T) {
	source := &taskOfferCandidateSource{}
	signaling := &taskOfferSignaling{source: source}
	registry := NewConnRegistry(safemap.NewSafeMap())
	defer registry.Shutdown(context.Background())
	server := &ControlServer{Registry: registry, TaskSignaling: signaling}
	var sent []MessagePayload
	var sentMu sync.Mutex
	candidateSent := make(chan struct{}, 1)
	server.OpenConnection("browser", func(payload *MessagePayload) error {
		sentMu.Lock()
		sent = append(sent, *payload)
		sentMu.Unlock()
		if payload.TaskCandidate != nil {
			select {
			case candidateSent <- struct{}{}:
			default:
			}
		}
		return nil
	})
	defer server.CloseConnection("browser")
	ctx := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "browser:owner")
	response, err := server.Handle(ctx, "browser", []byte(`{"task_offer":{"task_id":"task","after_stream_seq":0,"session_id":"session","description":{"type":"offer","sdp":"offer"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if response.TaskAnswer == nil || response.TaskAnswer.Description.SDP != "answer" {
		t.Fatalf("answer = %+v", response)
	}
	if len(sent) != 0 {
		t.Fatalf("candidate was sent before answer: %+v", sent)
	}
	if err := server.Send("browser", response); err != nil {
		t.Fatal(err)
	}
	select {
	case <-candidateSent:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for candidate after answer")
	}
	sentMu.Lock()
	defer sentMu.Unlock()
	if len(sent) != 2 || sent[0].TaskAnswer == nil || sent[1].TaskCandidate == nil {
		t.Fatalf("wire order = %+v", sent)
	}
	if signaling.subject != "browser:owner" {
		t.Fatalf("subject = %q", signaling.subject)
	}
}
