package cli

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/pion/webrtc/v4"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/webtransport-go"
)

type hubWTCandidateSource struct{ sent bool }

func (source *hubWTCandidateSource) NextCandidate(context.Context) (datachannel.CandidateSignal, error) {
	if source.sent {
		return datachannel.CandidateSignal{}, io.EOF
	}
	source.sent = true
	return datachannel.CandidateSignal{ProtocolVersion: "1.0", SessionID: "session", EndOfCandidates: true}, nil
}

type hubWTSignaling struct{ source *hubWTCandidateSource }

func (stub *hubWTSignaling) AnswerTaskOffer(_ context.Context, _ string, offer datachannel.SubscriptionOffer) (datachannel.CandidateSource, *datachannel.Signal, error) {
	return stub.source, &datachannel.Signal{ProtocolVersion: "1.0", SessionID: offer.SessionID, Description: webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: "answer"}}, nil
}
func (*hubWTSignaling) AddTaskCandidate(string, datachannel.CandidateSignal) error { return nil }
func (*hubWTSignaling) CloseTaskSession(string)                                    {}

func TestPublicWebTransportAndHTTP3ShareSocket(t *testing.T) {
	certificateServer := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certificateServer.TLS.Certificates[0]
	certificateServer.Close()
	publicTLS, err := publicTLSConfig(&tls.Config{Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("hub-test-secret")
	validator := pkgauth.NewStaticKeyJWTValidator(pkgauth.NewStaticSecretProvider(secret), pkgauth.NewNullBlackListProvider(), false)
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	defer registry.Shutdown(context.Background())
	control := &nodereg.ControlServer{Registry: registry, TaskSignaling: &hubWTSignaling{source: &hubWTCandidateSource{}}, JWTValidator: validator}
	wtServer := &webtransport.Server{}
	mux := http.NewServeMux()
	mux.Handle("/version", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	wtHandler := &pkghandler.WebTransportHandler{Server: wtServer, Control: control, Timeout: 5 * time.Second}
	mux.Handle("/wt", pkghandler.WithJWTAuth(wtHandler, validator, wtHandler))
	assemblyCtx, assemblyCancel := context.WithCancel(context.Background())
	defer assemblyCancel()
	publicHandler, _, err := hubTestCommand().assembleHubPublicHandler(assemblyCtx, mux, http.NotFoundHandler(), validator, pkgauth.NewStaticSecretProvider(secret), nil)
	if err != nil {
		t.Fatal(err)
	}
	serveErrors := make(chan error, 1)
	servers, err := startPublicServers("", "", "127.0.0.1:0", publicHandler, publicTLS, serveErrors, wtServer)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := servers.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	baseURL := "https://" + servers.http3Address
	h3Transport := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	defer h3Transport.Close()
	response, body := doHubTestRequest(t, &http.Client{Transport: h3Transport}, baseURL, http.MethodGet, "/api/version", hubTestToken(t, secret, "browser:owner"))
	if response.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("plain H3 = %d %q", response.StatusCode, body)
	}

	dialer := &webtransport.Dialer{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unauthorized, unauthorizedSession, err := dialer.Dial(ctx, baseURL+"/api/wt", nil)
	if err != nil || unauthorized.StatusCode != http.StatusOK {
		t.Fatalf("unauthenticated WebTransport = %+v, %v", unauthorized, err)
	}
	unauthorizedStream, err := unauthorizedSession.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(unauthorizedStream).Encode(nodereg.MessagePayload{TaskOffer: &datachannel.SubscriptionOffer{TaskID: "task", SessionID: uuid.NewString(), Description: webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: "offer"}}}); err != nil {
		t.Fatal(err)
	}
	var rejected nodereg.MessagePayload
	if err := json.NewDecoder(unauthorizedStream).Decode(&rejected); err != nil {
		t.Fatal(err)
	}
	if rejected.TaskError == nil || rejected.TaskError.Code != "authentication_required" {
		t.Fatalf("unauthenticated offer = %+v", rejected)
	}
	_ = unauthorizedStream.Close()
	_ = unauthorizedSession.CloseWithError(0, "unauthorized test complete")
	_, ticketBody := doHubTestRequest(t, &http.Client{Transport: h3Transport}, baseURL, http.MethodPost, "/api/login/wt-ticket", hubTestToken(t, secret, "browser:owner"))
	var ticket struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(ticketBody), &ticket); err != nil || ticket.Token == "" {
		t.Fatalf("ticket = %q, %v", ticketBody, err)
	}
	response, session, err := dialer.Dial(ctx, baseURL+"/api/wt", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.CloseWithError(0, "test complete")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("WebTransport status = %d", response.StatusCode)
	}
	stream, err := session.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	offer := nodereg.MessagePayload{TaskOffer: &datachannel.SubscriptionOffer{TaskID: "task", AfterStreamSeq: 0, SessionID: uuid.NewString(), Token: &ticket.Token, Description: webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: "offer"}}}
	if err := json.NewEncoder(stream).Encode(offer); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(stream)
	var answer nodereg.MessagePayload
	if err := decoder.Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if answer.TaskAnswer == nil {
		t.Fatalf("answer = %+v", answer)
	}
	var candidate nodereg.MessagePayload
	if err := decoder.Decode(&candidate); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if candidate.TaskCandidate == nil {
		t.Fatalf("candidate = %+v", candidate)
	}
}
