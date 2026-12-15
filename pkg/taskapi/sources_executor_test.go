package taskapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
)

func TestHTTPSourcesRequireOwnerAndUseProvider(t *testing.T) {
	server, _ := testHTTPHubWithConfig(t, Config{Sources: source.StaticProvider{{SourceID: "S1", NodeName: "S1", Capabilities: []string{"ping"}}}})
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/sources", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous sources = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodGet, server.URL+"/v1/sources", nil)
	request.Header.Set("X-Test-Subject", "owner")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var page source.Page
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || len(page.Items) != 1 || page.Items[0].NodeName != "S1" {
		t.Fatalf("sources response = %d %+v", response.StatusCode, page)
	}
}

type blockingExecutor struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (e *blockingExecutor) Execute(ctx context.Context, created task.Task) error {
	e.calls.Add(1)
	close(e.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.release:
		return nil
	}
}

func TestExecutorRunsOnceOutsideCreateRequestAndIdempotency(t *testing.T) {
	executor := &blockingExecutor{started: make(chan struct{}), release: make(chan struct{})}
	server, _ := testHTTPHubWithConfig(t, Config{Executor: executor})
	response, created := doCreateHTTP(t, server, "owner", "once", createHTTPRequestBody())
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", response.StatusCode)
	}
	select {
	case <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not start")
	}
	duplicate, same := doCreateHTTP(t, server, "owner", "once", createHTTPRequestBody())
	duplicate.Body.Close()
	if same.TaskID != created.TaskID || executor.calls.Load() != 1 {
		t.Fatalf("idempotent executor calls = %d", executor.calls.Load())
	}
	close(executor.release)
}

func TestHTTPCancelTaskStopsExecutor(t *testing.T) {
	executor := &blockingExecutor{started: make(chan struct{}), release: make(chan struct{})}
	server, store := testHTTPHubWithConfig(t, Config{Executor: executor})
	response, created := doCreateHTTP(t, server, "owner", "cancel", createHTTPRequestBody())
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", response.StatusCode)
	}
	select {
	case <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("executor did not start")
	}
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/tasks/"+created.TaskID+"/cancel", nil)
	request.Header.Set("X-Test-Subject", "other")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-owner cancel = %d", response.StatusCode)
	}
	request, _ = http.NewRequest(http.MethodPost, server.URL+"/v1/tasks/"+created.TaskID+"/cancel", nil)
	request.Header.Set("X-Test-Subject", "owner")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cancel = %d", response.StatusCode)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status == task.StatusCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled task status = %s", stored.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHTTPFollowStreamEndsForAlreadyTerminalTask(t *testing.T) {
	server, store := testHTTPHub(t)
	_, created := doCreateHTTP(t, server, "owner", "terminal", createHTTPRequestBody())
	if _, err := task.TransitionTask(context.Background(), store, created.TaskID, task.StatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := task.TransitionTask(context.Background(), store, created.TaskID, task.StatusCompleted, nil); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/tasks/"+created.TaskID+"/events/stream?after_stream_seq=0&follow=true", nil)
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
	if len(messages) != 4 || messages[0].MessageType != "stream.ready.v1" || messages[3].MessageType != "stream.end.v1" {
		t.Fatalf("terminal follow messages = %+v", messages)
	}
}

func TestServeStreamEndsAfterLiveTerminalState(t *testing.T) {
	store, created := streamFixture(t)
	messages := make(chan task.StreamMessage, 8)
	done := make(chan error, 1)
	go func() {
		done <- ServeStream(context.Background(), store, created.TaskID, "sub", 0, true, time.Hour, func(message task.StreamMessage) error {
			messages <- message
			return nil
		})
	}()
	if got := receiveMessage(t, messages).MessageType; got != "stream.ready.v1" {
		t.Fatalf("first = %s", got)
	}
	if _, err := task.TransitionTask(context.Background(), store, created.TaskID, task.StatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	if got := receiveMessage(t, messages).Event.StreamSeq; got != 1 {
		t.Fatalf("running seq = %d", got)
	}
	if _, err := task.TransitionTask(context.Background(), store, created.TaskID, task.StatusCompleted, nil); err != nil {
		t.Fatal(err)
	}
	if got := receiveMessage(t, messages).Event.StreamSeq; got != 2 {
		t.Fatalf("completed seq = %d", got)
	}
	if got := receiveMessage(t, messages).MessageType; got != "stream.end.v1" {
		t.Fatalf("terminal message = %s", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
