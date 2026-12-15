package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/agentexec"
	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/internetworklab/cloudping/pkg/hubconfigmongo"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	"github.com/internetworklab/cloudping/pkg/taskmongo"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type testEnvironment struct {
	store  *taskmongo.Store
	hub    *taskapi.Hub
	server *httptest.Server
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
	iceConfig     *hubconfig.ICEConfig
	relayOnly     bool
	turnIP        net.IP
	mockTasks     bool
	agentRegistry *nodereg.ConnRegistry
}

func newTestEnvironment(t *testing.T) *testEnvironment {
	t.Helper()
	return newTestEnvironmentWithOptions(t, testEnvironmentOptions{})
}

func newTestEnvironmentWithOptions(t *testing.T, environmentOptions testEnvironmentOptions) *testEnvironment {
	t.Helper()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("start e2e MongoDB and set CLOUDPING_TEST_MONGODB_URI")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	databaseName := fmt.Sprintf("cloudping_e2e_%d", time.Now().UnixNano())
	store := taskmongo.NewStore(client, databaseName)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := store.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	configStore := hubconfigmongo.NewStore(client, databaseName)
	if environmentOptions.iceConfig != nil {
		if _, err := configStore.Replace(ctx, *environmentOptions.iceConfig); err != nil {
			t.Fatal(err)
		}
	}
	iceDocument, err := configStore.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hubConfig := taskapi.Config{
		SignalingTimeout: 10 * time.Second, HeartbeatInterval: time.Hour, WebRTCAPI: filteredWebRTCAPI(environmentOptions.turnIP),
		ICEServers: taskapi.ToPionICEServers(iceDocument.Server), ClientICEServers: iceDocument.Client,
	}
	if environmentOptions.relayOnly {
		hubConfig.ICETransportPolicy = webrtc.ICETransportPolicyRelay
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Subject") == "owner" || r.Header.Get("Authorization") == "Bearer test-token" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "owner"))
		}
		hub.ServeHTTP(w, r)
	}))
	environment := &testEnvironment{store: store, hub: hub, server: server}
	t.Cleanup(func() {
		hub.Close()
		server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = client.Database(databaseName).Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	return environment
}

func createTask(t *testing.T, environment *testEnvironment) task.Task {
	t.Helper()
	body := `{"kind":"ping","spec":{"sources":[{"node_name":"mock-source"}],"targets":[{"kind":"host","input":"192.0.2.1"}],"count":4},"client":{"name":"e2e-mock-executor"}}`
	request, _ := http.NewRequest(http.MethodPost, environment.server.URL+"/v1/tasks", strings.NewReader(body))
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
}

func connectMockUA(t *testing.T, environment *testEnvironment, taskID string, after int64) *mockUA {
	t.Helper()
	return connectMockUAWithConfiguration(t, environment, taskID, after, webrtc.Configuration{})
}

func connectMockUAWithConfiguration(t *testing.T, environment *testEnvironment, taskID string, after int64, configuration webrtc.Configuration) *mockUA {
	t.Helper()
	return connectMockUAWithAPI(t, environment, taskID, after, loopbackWebRTCAPI(), configuration)
}

func connectMockUAWithAPI(t *testing.T, environment *testEnvironment, taskID string, after int64, api *webrtc.API, configuration webrtc.Configuration) *mockUA {
	t.Helper()
	pc, err := api.NewPeerConnection(configuration)
	if err != nil {
		t.Fatal(err)
	}
	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate != nil {
			t.Logf("UA candidate: type=%s address=%s port=%d", candidate.Typ, candidate.Address, candidate.Port)
		}
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		t.Logf("UA ICE state: %s", state)
	})
	ua := &mockUA{pc: pc, messages: make(chan task.StreamMessage, 64), errs: make(chan error, 1), opened: make(chan struct{})}
	t.Cleanup(func() { _ = pc.Close() })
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
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("mock UA ICE gathering timed out")
	}
	body, _ := json.Marshal(map[string]any{"offer": *pc.LocalDescription(), "after_stream_seq": after})
	request, _ := http.NewRequest(http.MethodPost, environment.server.URL+"/v1/tasks/"+taskID+"/rtc-sessions", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("RTC session = %d: %v", response.StatusCode, problem)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("SDP answer is cacheable")
	}
	var answer struct {
		SessionID string                    `json:"rtc_session_id"`
		Answer    webrtc.SessionDescription `json:"answer"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if answer.SessionID == "" || answer.Answer.Type != webrtc.SDPTypeAnswer {
		t.Fatalf("invalid answer: %+v", answer)
	}
	for _, line := range strings.Split(answer.Answer.SDP, "\n") {
		if strings.HasPrefix(line, "a=candidate:") {
			fields := strings.Fields(line)
			if len(fields) >= 8 {
				t.Logf("hub answer candidate: address=%s port=%s type=%s", fields[4], fields[5], fields[7])
			}
		}
	}
	if err := pc.SetRemoteDescription(answer.Answer); err != nil {
		t.Fatal(err)
	}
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

func (ua *mockUA) close() { _ = ua.pc.Close() }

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

	request, _ := http.NewRequest(http.MethodDelete, environment.server.URL+"/v1/rtc-sessions/"+reconnected.SubscriptionID, nil)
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
	body := `{"offer":{"type":"offer","sdp":"not an SDP offer"},"after_stream_seq":0}`
	request, _ := http.NewRequest(http.MethodPost, environment.server.URL+"/v1/tasks/"+created.TaskID+"/rtc-sessions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("malformed offer = %d", response.StatusCode)
	}
	stored, err := environment.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.LastEventSeq != 0 || stored.DeletionState != task.DeletionActive {
		t.Fatalf("malformed offer mutated task: %+v, %v", stored, err)
	}
}

func assertNDJSONReplay(t *testing.T, environment *testEnvironment, taskID string) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, environment.server.URL+"/v1/tasks/"+taskID+"/events/stream?after_stream_seq=1&follow=false", nil)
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
	request, _ := http.NewRequest(http.MethodGet, environment.server.URL+"/v1/tasks/"+taskID+"/keyframe?as_of_stream_seq=3", nil)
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

func getClientICEServers(t *testing.T, environment *testEnvironment, origin string) []webrtc.ICEServer {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, environment.server.URL+"/v1/rtc/ice-servers", nil)
	request.Header.Set("X-Test-Subject", "owner")
	request.Header.Set("Origin", origin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("get ICE servers = %d", response.StatusCode)
	}
	var decoded struct {
		ICEServers []hubconfig.PublicICEServer `json:"ice_servers"`
	}
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	servers := make([]webrtc.ICEServer, 0, len(decoded.ICEServers))
	for _, server := range decoded.ICEServers {
		servers = append(servers, webrtc.ICEServer{URLs: server.URLs, Username: server.Username, Credential: server.Credential, CredentialType: webrtc.ICECredentialTypePassword})
	}
	return servers
}

func TestMongoICEServersEstablishRelayOnlyDataChannel(t *testing.T) {
	turnURL := os.Getenv("CLOUDPING_TEST_TURN_URL")
	username := os.Getenv("CLOUDPING_TEST_TURN_USERNAME")
	credential := os.Getenv("CLOUDPING_TEST_TURN_CREDENTIAL")
	if turnURL == "" || username == "" || credential == "" {
		t.Skip("start e2e coturn and set CLOUDPING_TEST_TURN_URL/USERNAME/CREDENTIAL")
	}
	origin := "https://app.example.com"
	authority := strings.TrimPrefix(turnURL, "turn:")
	authority, _, _ = strings.Cut(authority, "?")
	turnHost, _, err := net.SplitHostPort(authority)
	if err != nil {
		t.Fatalf("TURN test URL must include host and port: %v", err)
	}
	turnIP := net.ParseIP(turnHost)
	if turnIP == nil {
		t.Fatal("TURN test currently requires an explicit IP address")
	}
	config := hubconfig.ICEConfig{
		Server: []hubconfig.ICEServer{{URLs: []string{turnURL}, Username: username, Credential: credential}},
		Client: []hubconfig.ICEServer{{URLs: []string{turnURL}, Username: username, Credential: credential, Origins: []string{origin}}},
	}
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{iceConfig: &config, relayOnly: true, turnIP: turnIP})
	created := createTask(t, environment)
	mockProbeExecutor(t, environment.store, created, 1)
	clientServers := getClientICEServers(t, environment, origin)
	if len(clientServers) != 1 || len(clientServers[0].URLs) != 1 || clientServers[0].URLs[0] != turnURL {
		t.Fatalf("client TURN config = %+v", clientServers)
	}
	ua := connectMockUAWithAPI(t, environment, created.TaskID, 0, filteredWebRTCAPI(turnIP), webrtc.Configuration{ICEServers: clientServers, ICETransportPolicy: webrtc.ICETransportPolicyRelay})
	defer ua.close()
	if ready := ua.next(t); ready.MessageType != "stream.ready.v1" {
		t.Fatalf("TURN ready = %+v", ready)
	}
	expectEvent(t, ua, 1)
	pair, err := ua.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil {
		t.Fatal(err)
	}
	if pair == nil || pair.Local == nil || pair.Remote == nil || pair.Local.Typ != webrtc.ICECandidateTypeRelay || pair.Remote.Typ != webrtc.ICECandidateTypeRelay {
		t.Fatalf("selected candidate pair is not relay-to-relay: %+v", pair)
	}
}
