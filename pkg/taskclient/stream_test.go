package taskclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	quicGo "github.com/quic-go/quic-go"
)

func loopbackAPISettingEngine() webrtc.SettingEngine {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return settings
}

func loopbackAPI() *webrtc.API {
	return webrtc.NewAPI(webrtc.WithSettingEngine(loopbackAPISettingEngine()))
}

type testControlJWTValidator struct{}

func (testControlJWTValidator) ParseToken(_ context.Context, token string) (*jwt.RegisteredClaims, any, error) {
	if token != "test-token" {
		return nil, nil, errors.New("invalid test token")
	}
	return &jwt.RegisteredClaims{Subject: "owner"}, nil, nil
}

func (validator testControlJWTValidator) ValidateToken(ctx context.Context, token string) (bool, string, error) {
	_, _, err := validator.ParseToken(ctx, token)
	return err == nil, "", err
}

type clientTestEnvironment struct {
	store             *task.MemoryStore
	client            *Client
	iceRequests       atomic.Int32
	rtcRequests       atomic.Int32
	candidateRequests atomic.Int32
	quicAddress       string
}

func newClientTestEnvironment(t *testing.T, failRTC bool) *clientTestEnvironment {
	t.Helper()
	store := task.NewMemoryStore()
	hub := taskapi.New(store, taskapi.Config{
		Sources:  source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping"}}},
		Executor: &taskmock.Executor{Store: store}, WebRTCAPI: loopbackAPI(), HeartbeatInterval: time.Hour,
	})
	environment := &clientTestEnvironment{store: store}
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certServer.TLS.Certificates[0]
	certServer.Close()
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	control := &nodereg.ControlServer{
		Registry:          registry,
		Backhaul:          backhaul.NewHub(backhaul.Config{SettingEngine: loopbackAPISettingEngine()}),
		TaskSignaling:     hub,
		ShouldValidateJWT: true, JWTValidator: testControlJWTValidator{},
	}
	quicListener, err := quicGo.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	environment.quicAddress = quicListener.Addr().String()
	quicHandler := &pkghandler.QUICHandler{Control: control, Timeout: 15 * time.Second, Listener: quicListener}
	go quicHandler.Serve()
	t.Cleanup(func() { _ = quicListener.Close() })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/rtc/ice-servers" {
			environment.iceRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/candidates") {
			environment.candidateRequests.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/rtc-sessions") {
			environment.rtcRequests.Add(1)
			if failRTC {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "Unavailable", "status": 503, "detail": "test RTC failure", "code": "test_rtc_failure"})
				return
			}
		}
		if r.Header.Get("Authorization") == "Bearer test-token" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "owner"))
		}
		http.StripPrefix("/api", hub).ServeHTTP(w, r)
	}))
	client, err := New(server.URL, "test-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.WebRTCAPI = loopbackAPI()
	client.QUICServerAddress = environment.quicAddress
	client.InsecureSkipVerify = true
	client.TimingObserver = func(event datachannel.TimingEvent) {
		t.Logf("rtc timing role=%s stage=%s state=%s elapsed=%s", event.Role, event.Stage, event.State, event.Elapsed)
	}
	if failRTC {
		client.QUICDial = func(context.Context, string, *tls.Config) (*quicGo.Conn, error) {
			return nil, context.DeadlineExceeded
		}
	}
	client.SignalingTimeout = 5 * time.Second
	environment.client = client
	t.Cleanup(func() { hub.Close(); server.Close() })
	return environment
}

func testSpec() task.Spec {
	return task.Spec{Sources: []task.SourceSpec{{NodeName: "mock-source"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: 2, IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "icmp"}
}

func collectMessages(messages *[]task.StreamMessage) func(task.StreamMessage) error {
	return func(message task.StreamMessage) error {
		*messages = append(*messages, message)
		return nil
	}
}

func TestWebRTCSubscriptionUsesEmptyClientICE(t *testing.T) {
	environment := newClientTestEnvironment(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	created, err := environment.client.CreateTask(ctx, task.KindPing, testSpec())
	if err != nil {
		t.Fatal(err)
	}
	var messages []task.StreamMessage
	var started, ready []Transport
	progress := SubscribeProgress{
		OnStart: func(transport Transport) { started = append(started, transport) },
		OnReady: func(transport Transport) {
			if len(messages) != 0 {
				t.Errorf("ready callback followed %d messages", len(messages))
			}
			ready = append(ready, transport)
		},
	}
	report, err := environment.client.SubscribeWithProgress(ctx, created.TaskID, TransportWebRTC, collectMessages(&messages), progress)
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || started[0] != TransportWebRTC || len(ready) != 1 || ready[0] != TransportWebRTC {
		t.Fatalf("WebRTC progress start=%v ready=%v", started, ready)
	}
	if len(report.UsedTransports) != 1 || report.UsedTransports[0] != TransportWebRTC || report.LastStreamSeq == 0 {
		t.Fatalf("WebRTC report = %+v", report)
	}
	probes := 0
	completed := false
	for _, message := range messages {
		if message.Event.Type == "probe.icmp.result.v1" {
			probes++
		}
		if message.Event.Type == "task.state_changed.v1" {
			var change task.StateChangePayload
			_ = json.Unmarshal(message.Event.Payload, &change)
			completed = completed || change.ToState == task.StatusCompleted
		}
	}
	if probes != 2 || !completed {
		t.Fatalf("WebRTC messages probes=%d completed=%v", probes, completed)
	}
	if environment.iceRequests.Load() != 0 || environment.rtcRequests.Load() != 0 {
		t.Fatalf("unexpected REST signaling requests: ICE=%d RTC=%d", environment.iceRequests.Load(), environment.rtcRequests.Load())
	}
	if environment.candidateRequests.Load() != 0 {
		t.Fatalf("unexpected HTTP candidate requests=%d", environment.candidateRequests.Load())
	}
}

func TestAutoFallbackResumesSameTaskWithoutDuplicateEvents(t *testing.T) {
	environment := newClientTestEnvironment(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	created, err := environment.client.CreateTask(ctx, task.KindPing, testSpec())
	if err != nil {
		t.Fatal(err)
	}
	var messages []task.StreamMessage
	var started, ready []Transport
	progress := SubscribeProgress{
		OnStart: func(transport Transport) { started = append(started, transport) },
		OnReady: func(transport Transport) { ready = append(ready, transport) },
	}
	report, err := environment.client.SubscribeWithProgress(ctx, created.TaskID, TransportAuto, collectMessages(&messages), progress)
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 2 || started[0] != TransportWebRTC || started[1] != TransportNDJSON || len(ready) != 1 || ready[0] != TransportNDJSON {
		t.Fatalf("fallback progress start=%v ready=%v", started, ready)
	}
	if len(report.UsedTransports) != 2 || report.UsedTransports[0] != TransportWebRTC || report.UsedTransports[1] != TransportNDJSON {
		t.Fatalf("fallback report = %+v", report)
	}
	probes := 0
	for _, message := range messages {
		if message.Event.Type == "probe.icmp.result.v1" {
			probes++
		}
	}
	if probes != 2 {
		t.Fatalf("fallback rendered %d probes, want exactly 2", probes)
	}
	page, err := environment.store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner"})
	if err != nil || len(page.Items) != 1 || page.Items[0].TaskID != created.TaskID || page.Items[0].Status != task.StatusCompleted {
		t.Fatalf("fallback task list = %+v, %v", page, err)
	}
}

func TestStreamConsumerDeduplicatesAndRejectsGap(t *testing.T) {
	consumer := newStreamConsumer("task", 0, func(task.StreamMessage) error { return nil })
	if _, _, err := consumer.accept(task.StreamMessage{MessageType: "stream.ready.v1", TaskID: "task", NextStreamSeq: int64PointerForTest(1)}); err != nil {
		t.Fatal(err)
	}
	event := task.StreamMessage{MessageType: "event.v1", TaskID: "task", Event: &task.TaskEvent{TaskID: "task", StreamSeq: 1}}
	if _, _, err := consumer.accept(event); err != nil {
		t.Fatal(err)
	}
	if _, _, err := consumer.accept(event); err != nil {
		t.Fatalf("duplicate committed event was not idempotent: %v", err)
	}
	gap := task.StreamMessage{MessageType: "event.v1", TaskID: "task", Event: &task.TaskEvent{TaskID: "task", StreamSeq: 3}}
	if _, _, err := consumer.accept(gap); err == nil {
		t.Fatal("stream gap was silently accepted")
	}
}

func int64PointerForTest(value int64) *int64 { return &value }

func TestHandlerFailureIsNotRetriedAsTransportFailure(t *testing.T) {
	sentinel := errors.New("bad payload")
	consumer := newStreamConsumer("task", 0, func(task.StreamMessage) error { return sentinel })
	_, _, err := consumer.accept(task.StreamMessage{MessageType: "event.v1", TaskID: "task", Event: &task.TaskEvent{TaskID: "task", StreamSeq: 1}})
	var handlerErr *HandlerError
	if !errors.As(err, &handlerErr) || !errors.Is(err, sentinel) {
		t.Fatalf("handler error = %v", err)
	}
}
