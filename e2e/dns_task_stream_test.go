package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
)

func assertDNSE2ECapability(t *testing.T, ctx context.Context, environment *testEnvironment) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, environment.server.URL+"/api/v1/sources", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("DNS Sources status = %d", response.StatusCode)
	}
	var page source.Page
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].NodeName != dnsE2ESource || !slices.Contains(page.Items[0].Capabilities, "dns") {
		t.Fatalf("DNS Source capabilities = %+v", page.Items)
	}
}

func assertDNSE2ENDJSONReplay(t *testing.T, ctx context.Context, environment *testEnvironment, stored task.Task, persisted []task.TaskEvent, after int64) {
	t.Helper()
	url := environment.server.URL + "/api/v1/tasks/" + stored.TaskID + "/events/stream?follow=false&after_stream_seq=" + strconv.FormatInt(after, 10)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("DNS NDJSON status = %d", response.StatusCode)
	}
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
	wantMessages := int(stored.LastEventSeq-after) + 2
	if len(messages) != wantMessages || messages[0].MessageType != "stream.ready.v1" || messages[len(messages)-1].MessageType != "stream.end.v1" {
		t.Fatalf("DNS NDJSON framing = %+v", messages)
	}
	ready := messages[0]
	if ready.RequestedAfterStreamSeq == nil || *ready.RequestedAfterStreamSeq != after || ready.NextStreamSeq == nil || *ready.NextStreamSeq != after+1 ||
		ready.LatestStreamSeq == nil || *ready.LatestStreamSeq != stored.LastEventSeq {
		t.Fatalf("DNS NDJSON ready = %+v", ready)
	}
	for index := after; index < stored.LastEventSeq; index++ {
		message := messages[index-after+1]
		want := persisted[index]
		if message.MessageType != "event.v1" || message.Event == nil || message.Event.StreamSeq != index+1 || message.Event.EventID != want.EventID {
			t.Fatalf("DNS NDJSON replay at %d = %+v, want %s", index, message, want.EventID)
		}
	}
}

func assertDNSE2EWebRTCReplay(t *testing.T, environment *testEnvironment, stored task.Task, persisted []task.TaskEvent, after int64) {
	t.Helper()
	ua := connectMockUA(t, environment, stored.TaskID, after)
	defer ua.close()
	ready := ua.next(t)
	if ready.MessageType != "stream.ready.v1" || ready.RequestedAfterStreamSeq == nil || *ready.RequestedAfterStreamSeq != after ||
		ready.NextStreamSeq == nil || *ready.NextStreamSeq != after+1 || ready.LatestStreamSeq == nil || *ready.LatestStreamSeq != stored.LastEventSeq {
		t.Fatalf("DNS WebRTC replay ready = %+v", ready)
	}
	for index := after; index < stored.LastEventSeq; index++ {
		event := expectEvent(t, ua, index+1)
		if event.EventID != persisted[index].EventID {
			t.Fatalf("DNS WebRTC replay event = %s, want %s", event.EventID, persisted[index].EventID)
		}
	}
}

func assertDNSE2EKeyframe(t *testing.T, ctx context.Context, environment *testEnvironment, stored task.Task) {
	t.Helper()
	url := environment.server.URL + "/api/v1/tasks/" + stored.TaskID + "/keyframe?as_of_stream_seq=" + strconv.FormatInt(stored.LastEventSeq, 10)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("DNS Keyframe status = %d", response.StatusCode)
	}
	var frame task.Keyframe
	if err := json.NewDecoder(response.Body).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.TaskID != stored.TaskID || frame.AsOfStreamSeq != stored.LastEventSeq || !frame.HistoryComplete || !frame.Coverage.Complete ||
		frame.Coverage.ExpectedCells != 2 || frame.Coverage.PresentCells != 2 || len(frame.Cells) != 2 {
		t.Fatalf("DNS Keyframe = %+v", frame)
	}
	for _, cell := range frame.Cells {
		if cell.Event.Type != dnsE2EEventType || cell.Event.Cell == nil || cell.Event.Cell.SampleSeq != 2 || cell.Event.StreamSeq > stored.LastEventSeq {
			t.Fatalf("DNS Keyframe cell = %+v", cell)
		}
	}
}
