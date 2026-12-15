package taskapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/internetworklab/cloudping/pkg/task"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/webrtc/v4"
)

func testHTTPHub(t *testing.T) (*httptest.Server, task.Store) {
	t.Helper()
	return testHTTPHubWithConfig(t, Config{})
}

func testHTTPHubWithConfig(t *testing.T, config Config) (*httptest.Server, task.Store) {
	t.Helper()
	return testHTTPHubWithStore(t, task.NewMemoryStore(), config)
}

func testHTTPHubWithStore(t *testing.T, store task.Store, config Config) (*httptest.Server, task.Store) {
	t.Helper()
	hub := New(store, config)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subject := r.Header.Get("X-Test-Subject"); subject != "" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, subject))
		}
		hub.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { hub.Close(); server.Close() })
	return server, store
}

func createHTTPRequestBody() string {
	return `{"kind":"ping","spec":{"sources":[{"node_name":"S1"}],"targets":[{"kind":"host","input":"Example.COM."}],"count":2},"client":{"name":"test"}}`
}

func doCreateHTTP(t *testing.T, server *httptest.Server, subject, key, body string) (*http.Response, task.Task) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/tasks", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	if subject != "" {
		req.Header.Set("X-Test-Subject", subject)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created task.Task
	if response.StatusCode == http.StatusCreated || response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
			t.Fatal(err)
		}
	}
	response.Body.Close()
	return response, created
}

func TestHTTPTaskCreateIdempotencyOwnerAndRecovery(t *testing.T) {
	server, _ := testHTTPHub(t)
	response, _ := doCreateHTTP(t, server, "", "anonymous", createHTTPRequestBody())
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous persistent create = %d", response.StatusCode)
	}
	first, created := doCreateHTTP(t, server, "owner", "same-key", createHTTPRequestBody())
	if first.StatusCode != http.StatusCreated || created.TaskID == "" || created.Plan.Targets[0].Input != "example.com" || first.Header.Get("Location") == "" || first.Header.Get("ETag") == "" {
		t.Fatalf("create response status=%d task=%+v headers=%v", first.StatusCode, created, first.Header)
	}
	second, duplicate := doCreateHTTP(t, server, "owner", "same-key", createHTTPRequestBody())
	if second.StatusCode != http.StatusOK || duplicate.TaskID != created.TaskID {
		t.Fatalf("idempotent retry = %d, %+v", second.StatusCode, duplicate)
	}
	conflictBody := strings.Replace(createHTTPRequestBody(), `"count":2`, `"count":3`, 1)
	conflict, _ := doCreateHTTP(t, server, "owner", "same-key", conflictBody)
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("same key different request = %d", conflict.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/tasks/"+created.TaskID, nil)
	req.Header.Set("X-Test-Subject", "other")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-owner task read = %d", response.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/v1/tasks", nil)
	req.Header.Set("X-Test-Subject", "owner")
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var page task.TaskPage
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if len(page.Items) != 1 || page.Items[0].TaskID != created.TaskID {
		t.Fatalf("owner task recovery = %+v", page)
	}
}

func TestHTTPRejectsMalformedAndFutureCursor(t *testing.T) {
	server, _ := testHTTPHub(t)
	_, created := doCreateHTTP(t, server, "owner", "key", createHTTPRequestBody())
	for _, body := range []string{`{"kind":"ping","unknown":true}`, `{}`, `{} {}`} {
		response, _ := doCreateHTTP(t, server, "owner", "key-"+strings.ReplaceAll(body, "/", ""), body)
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("malformed body %q = %d", body, response.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/tasks/"+created.TaskID+"/events?after_stream_seq=2", nil)
	req.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("future event cursor = %d", response.StatusCode)
	}
}

func TestHTTPNDJSONAndKeyframeShareCommittedEvents(t *testing.T) {
	server, store := testHTTPHub(t)
	_, created := doCreateHTTP(t, server, "owner", "key", createHTTPRequestBody())
	appendStreamProbe(t, store, created, 1)
	appendStreamProbe(t, store, created, 2)
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/tasks/"+created.TaskID+"/events/stream?after_stream_seq=1&follow=false", nil)
	req.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/x-ndjson" || response.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream response = %d %v", response.StatusCode, response.Header)
	}
	var messages []task.StreamMessage
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		message, err := task.DecodeStreamMessage(bytes.TrimSpace(scanner.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	response.Body.Close()
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 || messages[0].MessageType != "stream.ready.v1" || messages[1].Event.StreamSeq != 2 || messages[2].MessageType != "stream.end.v1" {
		t.Fatalf("NDJSON messages = %+v", messages)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/v1/tasks/"+created.TaskID+"/keyframe?as_of_stream_seq=2", nil)
	req.Header.Set("X-Test-Subject", "owner")
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var frame task.Keyframe
	if err := json.NewDecoder(response.Body).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if frame.AsOfStreamSeq != 2 || len(frame.Cells) != 1 || frame.Cells[0].Event.StreamSeq != 2 {
		t.Fatalf("historical keyframe = %+v", frame)
	}
}

func TestICEserversHTTPFiltersClientSideByOrigin(t *testing.T) {
	clientConfig, err := hubconfig.NormalizeICEConfig(hubconfig.ICEConfig{Client: []hubconfig.ICEServer{
		{URLs: []string{"stun:global.example.com:3478"}},
		{URLs: []string{"turn:scoped.example.com:3478"}, Username: "client-user", Credential: "client-test-password", Origins: []string{"https://app.example.com"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server, _ := testHTTPHubWithConfig(t, Config{
		ICEServers:       []webrtc.ICEServer{{URLs: []string{"turn:server-only.example.com:3478"}, Username: "server-user", Credential: "server-test-password"}},
		ClientICEServers: clientConfig.Client,
	})
	tests := []struct {
		name       string
		origin     string
		wantStatus int
		wantURLs   []string
	}{
		{"missing origin receives global only", "", http.StatusOK, []string{"stun:global.example.com:3478"}},
		{"null origin receives global only", "null", http.StatusOK, []string{"stun:global.example.com:3478"}},
		{"default port matches", "https://app.example.com:443", http.StatusOK, []string{"stun:global.example.com:3478", "turn:scoped.example.com:3478"}},
		{"wrong port does not match", "https://app.example.com:444", http.StatusOK, []string{"stun:global.example.com:3478"}},
		{"wrong scheme does not match", "http://app.example.com", http.StatusOK, []string{"stun:global.example.com:3478"}},
		{"path is not an origin", "https://app.example.com/path", http.StatusBadRequest, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/rtc/ice-servers", nil)
			req.Header.Set("X-Test-Subject", "owner")
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d body=%s", response.StatusCode, body)
			}
			if response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Vary") != "Origin" {
				t.Fatalf("cache headers = %v", response.Header)
			}
			if strings.Contains(string(body), "server-test-password") || strings.Contains(string(body), "server-only") || strings.Contains(string(body), "origins") {
				t.Fatalf("response leaked server-side or internal fields: %s", body)
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			var decoded struct {
				ICEServers []hubconfig.PublicICEServer `json:"ice_servers"`
			}
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.ICEServers) != len(tt.wantURLs) {
				t.Fatalf("ICE servers = %+v", decoded.ICEServers)
			}
			for i, want := range tt.wantURLs {
				if decoded.ICEServers[i].URLs[0] != want || decoded.ICEServers[i].CredentialType != hubconfig.CredentialTypePassword {
					t.Fatalf("entry %d = %+v, want URL %s", i, decoded.ICEServers[i], want)
				}
			}
		})
	}
}

func TestICEserversHTTPRejectsAnonymousAndMultipleOrigins(t *testing.T) {
	server, _ := testHTTPHub(t)
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/rtc/ice-servers", nil)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous ICE config = %d", response.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/v1/rtc/ice-servers", nil)
	req.Header.Set("X-Test-Subject", "owner")
	req.Header.Add("Origin", "https://a.example.com")
	req.Header.Add("Origin", "https://b.example.com")
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("multiple origins = %d", response.StatusCode)
	}
}
