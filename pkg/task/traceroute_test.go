package task

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func validTracerouteSpec() Spec {
	return Spec{Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com"}}}
}

func TestTracerouteEffectiveDefaultsAndValidation(t *testing.T) {
	created, err := NewTask("trace", Owner{OwnerID: "subject:test", Subject: "test"}, KindTraceroute, validTracerouteSpec(), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if created.Plan.Effective.FirstTTL != 1 || created.Plan.Effective.MaxHops != 30 {
		t.Fatalf("traceroute defaults = %+v", created.Plan.Effective)
	}
	for _, test := range []struct {
		first, max int
		contains   string
	}{{0, 0, ""}, {2, 2, ""}, {0, 1, ""}, {2, 1, "max_hops"}, {256, 256, "first_ttl"}, {1, 256, "max_hops"}} {
		spec := validTracerouteSpec()
		spec.FirstTTL, spec.MaxHops = test.first, test.max
		_, err := NewTask("trace", Owner{OwnerID: "subject:test", Subject: "test"}, KindTraceroute, spec, nil, time.Now())
		if test.contains == "" && err != nil {
			t.Errorf("first=%d max=%d: %v", test.first, test.max, err)
		}
		if test.contains != "" && (err == nil || !strings.Contains(err.Error(), test.contains)) {
			t.Errorf("first=%d max=%d error=%v, want %s", test.first, test.max, err, test.contains)
		}
	}
	spec := validTracerouteSpec()
	spec.MaxHops = 30
	if _, err := NewTask("ping", Owner{OwnerID: "subject:test", Subject: "test"}, KindPing, spec, nil, time.Now()); err == nil {
		t.Fatal("Ping accepted traceroute-only hop limits")
	}
}

func TestTransitionTaskPersistsStateAndEventAtomically(t *testing.T) {
	store := NewMemoryStore()
	created, err := NewTask("transition", Owner{OwnerID: "subject:test", Subject: "test"}, KindPing, validTracerouteSpec(), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(context.Background(), created, "key", "hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := TransitionTask(context.Background(), store, created.TaskID, StatusRunning, nil); err != nil {
		t.Fatal(err)
	}
	completed, err := TransitionTask(context.Background(), store, created.TaskID, StatusCompleted, nil)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != StatusCompleted || completed.LastEventSeq != 2 || completed.FinishedAt == nil {
		t.Fatalf("completed task = %+v", completed)
	}
	page, err := store.ReadEvents(context.Background(), EventQuery{TaskID: created.TaskID})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("state events = %+v, %v", page, err)
	}
	var change StateChangePayload
	if err := json.Unmarshal(page.Items[1].Payload, &change); err != nil || change.ToState != StatusCompleted || change.Revision != 3 {
		t.Fatalf("state payload = %+v, %v", change, err)
	}
}
