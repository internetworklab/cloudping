package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/internetworklab/cloudping/pkg/agentexec"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	"github.com/internetworklab/cloudping/pkg/taskmongo"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	quicGo "github.com/quic-go/quic-go"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type testControlJWTValidator struct{}

func (testControlJWTValidator) ParseToken(_ context.Context, token string) (*jwt.RegisteredClaims, any, error) {
	if token != "test-token" {
		return nil, nil, fmt.Errorf("invalid test token")
	}
	return &jwt.RegisteredClaims{Subject: "owner"}, nil, nil
}

func (validator testControlJWTValidator) ValidateToken(ctx context.Context, token string) (bool, string, error) {
	_, _, err := validator.ParseToken(ctx, token)
	return err == nil, "", err
}

type testEnvironment struct {
	store        task.Store
	backend      string
	hub          *taskapi.Hub
	server       *httptest.Server
	quicAddress  string
	webSocketURL string
}

func loopbackWebRTCAPI() *webrtc.API {
	return filteredWebRTCAPI(nil)
}

func filteredWebRTCSettingEngine(additionalIP net.IP) webrtc.SettingEngine {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() || (additionalIP != nil && ip.Equal(additionalIP)) })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return settings
}

func filteredWebRTCAPI(additionalIP net.IP) *webrtc.API {
	settings := filteredWebRTCSettingEngine(additionalIP)
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings))
}

type testEnvironmentOptions struct {
	mockTasks     bool
	agentRegistry *nodereg.ConnRegistry
}

func newTestEnvironment(t *testing.T) *testEnvironment {
	t.Helper()
	return newTestEnvironmentWithOptions(t, testEnvironmentOptions{})
}

func newTestEnvironmentWithOptions(t *testing.T, environmentOptions testEnvironmentOptions) *testEnvironment {
	t.Helper()
	backend := "memory"
	var store task.Store = task.NewMemoryStore()
	var cleanupStore func()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri != "" {
		client, err := mongo.Connect(options.Client().ApplyURI(uri))
		if err != nil {
			t.Fatal(err)
		}
		databaseName := fmt.Sprintf("cloudping_e2e_%d", time.Now().UnixNano())
		mongoStore := taskmongo.NewStore(client, databaseName)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := mongoStore.EnsureIndexes(ctx); err != nil {
			t.Fatal(err)
		}
		store = mongoStore
		backend = "mongodb"
		cleanupStore = func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = client.Database(databaseName).Drop(ctx)
			_ = client.Disconnect(ctx)
		}
	}
	hubConfig := taskapi.Config{
		SignalingTimeout: 10 * time.Second, HeartbeatInterval: time.Hour, WebRTCAPI: filteredWebRTCAPI(nil),
	}
	if environmentOptions.mockTasks {
		hubConfig.Sources = source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", CountryCode: "US", City: "Test City", Capabilities: []string{"ping", "udp"}}}
		hubConfig.Executor = &taskmock.Executor{Store: store}
	}
	if environmentOptions.agentRegistry != nil {
		hubConfig.Sources = &source.RegistryProvider{Registry: environmentOptions.agentRegistry}
		hubConfig.Executor = &agentexec.Executor{Store: store, ConnRegistry: environmentOptions.agentRegistry}
	}
	hub := taskapi.New(store, hubConfig)
	var webSocketHandler http.Handler
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "missing control token", http.StatusUnauthorized)
			return
		}
		webSocketHandler.ServeHTTP(w, r)
	})
	mux.Handle("/api/", http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Subject") == "owner" || r.Header.Get("Authorization") == "Bearer test-token" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "owner"))
		}
		hub.ServeHTTP(w, r)
	})))
	server := httptest.NewServer(mux)
	environment := &testEnvironment{store: store, backend: backend, hub: hub, server: server, webSocketURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws"}
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certServer.TLS.Certificates[0]
	certServer.Close()
	controlRegistry := environmentOptions.agentRegistry
	if controlRegistry == nil {
		controlRegistry = nodereg.NewConnRegistry(safemap.NewSafeMap())
	}
	control := &nodereg.ControlServer{
		Registry:          controlRegistry,
		Backhaul:          backhaul.NewHub(backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil)}),
		TaskSignaling:     hub,
		ShouldValidateJWT: true, JWTValidator: testControlJWTValidator{},
	}
	webSocketHandler = pkghandler.NewWebsocketHandler(&websocket.Upgrader{}, control, 15*time.Second)
	quicListener, err := quicGo.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	environment.quicAddress = quicListener.Addr().String()
	quicHandler := &pkghandler.QUICHandler{Control: control, Timeout: 15 * time.Second, Listener: quicListener}
	go quicHandler.Serve()
	t.Cleanup(func() {
		_ = quicListener.Close()
		hub.Close()
		server.Close()
		if cleanupStore != nil {
			cleanupStore()
		}
	})
	return environment
}

func TestEnvironmentDefaultsToSelfContainedStore(t *testing.T) {
	t.Setenv("CLOUDPING_TEST_MONGODB_URI", "")
	environment := newTestEnvironment(t)
	if environment.backend != "memory" {
		t.Fatalf("default backend = %q", environment.backend)
	}
	if _, ok := environment.store.(*task.MemoryStore); !ok {
		t.Fatalf("default store type = %T", environment.store)
	}
}

func createTask(t *testing.T, environment *testEnvironment) task.Task {
	t.Helper()
	body := `{"kind":"ping","spec":{"sources":[{"node_name":"mock-source"}],"targets":[{"kind":"host","input":"192.0.2.1"}],"count":4},"client":{"name":"e2e-mock-executor"}}`
	request, _ := http.NewRequest(http.MethodPost, environment.server.URL+"/api/v1/tasks", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "e2e-create")
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("create task = %d: %v", response.StatusCode, problem)
	}
	var created task.Task
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	return created
}

// mockProbeExecutor is deliberately independent of all subscriber contexts.
func mockProbeExecutor(t *testing.T, store task.Store, created task.Task, wantSample int64) task.TaskEvent {
	t.Helper()
	cell := created.Plan.Cells[0]
	sample, err := store.AllocateSampleSeq(context.Background(), created.TaskID, cell.CellKey)
	if err != nil {
		t.Fatal(err)
	}
	if sample != wantSample {
		t.Fatalf("sample_seq = %d, want %d", sample, wantSample)
	}
	source := created.Plan.Sources[0]
	target := created.Plan.Targets[0]
	agentEventID := fmt.Sprintf("mock-agent:%d:0", sample)
	event, err := store.AppendEvent(context.Background(), task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: 1, Category: task.CategoryProbe,
		Type: "probe.icmp.result.v1", ReceivedAt: time.Now().UTC(), AgentEventID: &agentEventID,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
		Outcome:   &task.Outcome{Status: "ok"}, MatrixEligible: true,
		Payload: json.RawMessage(fmt.Sprintf(`{"mock_sample":%d}`, sample)), Warnings: []task.Error{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return event
}

type mockUA struct {
	pc       *webrtc.PeerConnection
	channel  *webrtc.DataChannel
	messages chan task.StreamMessage
	errs     chan error
	opened   chan struct{}
	cancel   context.CancelFunc
}

func connectMockUA(t *testing.T, environment *testEnvironment, taskID string, after int64) *mockUA {
	t.Helper()
	return connectMockUAWithConfiguration(t, environment, taskID, after, webrtc.Configuration{})
}

func connectMockUAWithConfiguration(t *testing.T, environment *testEnvironment, taskID string, after int64, configuration webrtc.Configuration) *mockUA {
	t.Helper()
	return connectMockUAWithAPI(t, environment, taskID, after, loopbackWebRTCAPI(), configuration)
}

type mockSignaling struct {
	connection *quicGo.Conn
	stream     *quicGo.Stream
	decoder    *json.Decoder
	writeMu    sync.Mutex
}

func dialMockSignaling(ctx context.Context, environment *testEnvironment, taskID string) (*mockSignaling, error) {
	tlsConfig := &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}
	connection, err := quicGo.DialAddr(ctx, environment.quicAddress, tlsConfig, nil)
	if err != nil {
		return nil, err
	}
	stream, err := connection.OpenStreamSync(ctx)
	if err != nil {
		_ = connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "open signaling stream failed")
		return nil, err
	}
	return &mockSignaling{connection: connection, stream: stream, decoder: json.NewDecoder(stream)}, nil
}

func (s *mockSignaling) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return json.NewEncoder(s.stream).Encode(value)
}

func (s *mockSignaling) read(destination any) error {
	return s.decoder.Decode(destination)
}

func (s *mockSignaling) close() {
	_ = s.stream.Close()
	_ = s.connection.CloseWithError(quicGo.ApplicationErrorCode(quicGo.NoError), "signaling complete")
}

func connectMockUAWithAPI(t *testing.T, environment *testEnvironment, taskID string, after int64, api *webrtc.API, configuration webrtc.Configuration) *mockUA {
	t.Helper()
	pc, err := api.NewPeerConnection(configuration)
	if err != nil {
		t.Fatal(err)
	}
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		t.Logf("UA ICE state: %s", state)
	})
	ctx, cancel := context.WithCancel(context.Background())
	ua := &mockUA{pc: pc, messages: make(chan task.StreamMessage, 64), errs: make(chan error, 1), opened: make(chan struct{}), cancel: cancel}
	t.Cleanup(func() { cancel(); _ = pc.Close() })
	sessionID := uuid.NewString()
	candidates := datachannel.NewCandidateQueue(pc, task.SchemaVersion, sessionID)
	t.Cleanup(candidates.Close)
	channel, err := pc.CreateDataChannel(task.DataChannelLabel, nil)
	if err != nil {
		pc.Close()
		t.Fatal(err)
	}
	ua.channel = channel
	channel.OnMessage(func(raw webrtc.DataChannelMessage) {
		message, err := task.DecodeStreamMessage(raw.Data)
		if err != nil {
			ua.errs <- err
			return
		}
		ua.messages <- message
	})
	channel.OnOpen(func() { close(ua.opened) })
	channel.OnError(func(err error) { ua.errs <- err })
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	signaling, err := dialMockSignaling(ctx, environment, taskID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(signaling.close)
	token := "test-token"
	if err := signaling.write(nodereg.MessagePayload{TaskOffer: &datachannel.SubscriptionOffer{TaskID: taskID, AfterStreamSeq: after, Token: &token, SessionID: sessionID, Description: offer}}); err != nil {
		t.Fatal(err)
	}
	var answer nodereg.MessagePayload
	if err := signaling.read(&answer); err != nil {
		t.Fatal(err)
	}
	if answer.TaskError != nil {
		t.Fatalf("RTC session rejected: %s", answer.TaskError.Code)
	}
	if answer.TaskAnswer == nil || answer.TaskAnswer.ProtocolVersion != task.SchemaVersion || answer.TaskAnswer.SessionID != sessionID || answer.TaskAnswer.Description.Type != webrtc.SDPTypeAnswer {
		t.Fatalf("invalid answer: %+v", answer)
	}
	if err := pc.SetRemoteDescription(answer.TaskAnswer.Description); err != nil {
		t.Fatal(err)
	}
	reportSignalError := func(err error) {
		if err != nil && ctx.Err() == nil {
			select {
			case ua.errs <- err:
			default:
			}
		}
	}
	localDone := make(chan error, 1)
	go func() {
		err := datachannel.ForwardCandidates(ctx, candidates, func(signal datachannel.CandidateSignal) error {
			return signaling.write(nodereg.MessagePayload{TaskCandidate: &signal})
		})
		localDone <- err
		if err != nil {
			reportSignalError(err)
			signaling.close()
		}
	}()
	remoteDone := make(chan error, 1)
	go func() {
		for {
			var payload nodereg.MessagePayload
			if err := signaling.read(&payload); err != nil {
				remoteDone <- err
				reportSignalError(err)
				return
			}
			if payload.TaskCandidate == nil {
				remoteDone <- fmt.Errorf("received a non-candidate Task signaling message")
				reportSignalError(fmt.Errorf("received a non-candidate Task signaling message"))
				signaling.close()
				return
			}
			if err := datachannel.AddRemoteCandidate(pc, *payload.TaskCandidate, task.SchemaVersion, sessionID); err != nil {
				remoteDone <- err
				reportSignalError(err)
				signaling.close()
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
		signaling.close()
	}()
	select {
	case <-ua.opened:
	case err := <-ua.errs:
		t.Fatalf("DataChannel error: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("loopback DataChannel did not open")
	}
	return ua
}

func (ua *mockUA) next(t *testing.T) task.StreamMessage {
	t.Helper()
	select {
	case message := <-ua.messages:
		return message
	case err := <-ua.errs:
		t.Fatalf("mock UA receive error: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for DataChannel message")
	}
	return task.StreamMessage{}
}

func (ua *mockUA) send(t *testing.T, message task.StreamMessage) {
	t.Helper()
	encoded, err := task.EncodeStreamMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := ua.channel.SendText(string(encoded)); err != nil {
		t.Fatal(err)
	}
}

func (ua *mockUA) close() {
	ua.cancel()
	_ = ua.pc.Close()
}

func expectEvent(t *testing.T, ua *mockUA, sequence int64) task.TaskEvent {
	t.Helper()
	message := ua.next(t)
	if message.MessageType != "event.v1" || message.Event == nil || message.Event.StreamSeq != sequence {
		t.Fatalf("message = %+v, want event seq %d", message, sequence)
	}
	return *message.Event
}

func TestWebRTCTaskExecutionSurvivesDisconnectAndReconnectReplays(t *testing.T) {
	environment := newTestEnvironment(t)
	created := createTask(t, environment)
	mockProbeExecutor(t, environment.store, created, 1)

	first := connectMockUA(t, environment, created.TaskID, 0)
	ready := first.next(t)
	if ready.MessageType != "stream.ready.v1" || *ready.RequestedAfterStreamSeq != 0 || *ready.NextStreamSeq != 1 || *ready.LatestStreamSeq != 1 {
		t.Fatalf("first ready = %+v", ready)
	}
	expectEvent(t, first, 1)
	mockProbeExecutor(t, environment.store, created, 2)
	expectEvent(t, first, 2)
	first.send(t, task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.ack.v1", TaskID: created.TaskID, SubscriptionID: ready.SubscriptionID, AckedStreamSeq: int64Pointer(2)})
	first.send(t, task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.ping.v1", TaskID: created.TaskID, SubscriptionID: ready.SubscriptionID})
	if pong := first.next(t); pong.MessageType != "stream.pong.v1" {
		t.Fatalf("pong = %+v", pong)
	}
	first.close()

	// No subscriber exists while these operations are allocated and committed.
	mockProbeExecutor(t, environment.store, created, 3)
	mockProbeExecutor(t, environment.store, created, 4)
	stored, err := environment.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.LastEventSeq != 4 || stored.DeletionState != task.DeletionActive || stored.DesiredState != task.DesiredRunning {
		t.Fatalf("closing DataChannel changed execution: %+v, %v", stored, err)
	}

	second := connectMockUA(t, environment, created.TaskID, 2)
	defer second.close()
	reconnected := second.next(t)
	if reconnected.MessageType != "stream.ready.v1" || *reconnected.NextStreamSeq != 3 || *reconnected.LatestStreamSeq != 4 {
		t.Fatalf("reconnect ready = %+v", reconnected)
	}
	expectEvent(t, second, 3)
	expectEvent(t, second, 4)
	second.send(t, task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.ack.v1", TaskID: created.TaskID, SubscriptionID: reconnected.SubscriptionID, AckedStreamSeq: int64Pointer(4)})

	assertNDJSONReplay(t, environment, created.TaskID)
	assertHistoricalKeyframe(t, environment, created.TaskID)

	request, _ := http.NewRequest(http.MethodDelete, environment.server.URL+"/api/v1/rtc-sessions/"+reconnected.SubscriptionID, nil)
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete RTC session = %d", response.StatusCode)
	}
	stored, err = environment.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.DeletionState != task.DeletionActive {
		t.Fatalf("deleting a subscription deleted task: %+v, %v", stored, err)
	}
}

func TestInvalidAckClosesOnlySubscription(t *testing.T) {
	environment := newTestEnvironment(t)
	created := createTask(t, environment)
	mockProbeExecutor(t, environment.store, created, 1)
	ua := connectMockUA(t, environment, created.TaskID, 0)
	defer ua.close()
	ready := ua.next(t)
	expectEvent(t, ua, 1)
	ua.send(t, task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.ack.v1", TaskID: created.TaskID, SubscriptionID: ready.SubscriptionID, AckedStreamSeq: int64Pointer(2)})
	message := ua.next(t)
	if message.MessageType != "stream.error.v1" || message.Code != "invalid_ack" || *message.ResumeFromStreamSeq != 0 {
		t.Fatalf("invalid ack response = %+v", message)
	}
	mockProbeExecutor(t, environment.store, created, 2)
	stored, err := environment.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.LastEventSeq != 2 || stored.DeletionState != task.DeletionActive {
		t.Fatalf("invalid ack stopped task: %+v, %v", stored, err)
	}
}

func TestMalformedOfferDoesNotMutateTask(t *testing.T) {
	environment := newTestEnvironment(t)
	created := createTask(t, environment)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	signaling, err := dialMockSignaling(ctx, environment, created.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	defer signaling.close()
	token := "test-token"
	if err := signaling.write(nodereg.MessagePayload{TaskOffer: &datachannel.SubscriptionOffer{
		TaskID: created.TaskID, AfterStreamSeq: 0, Token: &token, SessionID: uuid.NewString(),
		Description: webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: "not an SDP offer"},
	}}); err != nil {
		t.Fatal(err)
	}
	var rejection nodereg.MessagePayload
	if err := signaling.read(&rejection); err != nil {
		t.Fatal(err)
	}
	if rejection.TaskError == nil || rejection.TaskError.Code != "invalid_offer" {
		t.Fatalf("malformed offer rejection = %+v", rejection)
	}
	stored, err := environment.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.LastEventSeq != 0 || stored.DeletionState != task.DeletionActive {
		t.Fatalf("malformed offer mutated task: %+v, %v", stored, err)
	}
}

func assertNDJSONReplay(t *testing.T, environment *testEnvironment, taskID string) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, environment.server.URL+"/api/v1/tasks/"+taskID+"/events/stream?after_stream_seq=1&follow=false", nil)
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var messages []task.StreamMessage
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		message, err := task.DecodeStreamMessage(scanner.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 5 || messages[0].MessageType != "stream.ready.v1" || messages[4].MessageType != "stream.end.v1" {
		t.Fatalf("NDJSON replay framing = %+v", messages)
	}
	for i, want := range []int64{2, 3, 4} {
		if messages[i+1].Event == nil || messages[i+1].Event.StreamSeq != want {
			t.Fatalf("NDJSON event %d = %+v, want %d", i, messages[i+1], want)
		}
	}
}

func assertHistoricalKeyframe(t *testing.T, environment *testEnvironment, taskID string) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, environment.server.URL+"/api/v1/tasks/"+taskID+"/keyframe?as_of_stream_seq=3", nil)
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var frame task.Keyframe
	if err := json.NewDecoder(response.Body).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.AsOfStreamSeq != 3 || len(frame.Cells) != 1 || frame.Cells[0].Event.Cell.SampleSeq != 3 || frame.Cells[0].Event.StreamSeq != 3 {
		t.Fatalf("historical keyframe = %+v", frame)
	}
}

func int64Pointer(value int64) *int64 { return &value }
