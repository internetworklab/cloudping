package taskapi

import (
	"context"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func TestReadAllEventsUsesFixedWatermarkAndLimit(t *testing.T) {
	store := task.NewMemoryStore()
	hub := New(store, Config{})
	defer hub.Close()
	created, err := task.NewTask("fixed-watermark", task.Owner{OwnerID: "subject:owner", Subject: "owner"}, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "source"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: 1,
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(context.Background(), created, "key", "hash"); err != nil {
		t.Fatal(err)
	}
	appendStreamProbe(t, store, created, 1)
	appendStreamProbe(t, store, created, 2)
	ctx := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "owner")
	page, err := hub.ReadEventPage(ctx, created.TaskID, 0, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].StreamSeq != 1 {
		t.Fatalf("fixed-watermark events = %+v", page.Items)
	}
	empty, err := hub.ReadEventPage(ctx, created.TaskID, 0, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Items) != 0 || empty.Page.LatestStreamSeq != 0 {
		t.Fatalf("zero-watermark page = %+v", empty)
	}
	first, err := hub.ReadEventPage(ctx, created.TaskID, 0, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Page.HasMore || first.Page.NextAfterStreamSeq != 1 {
		t.Fatalf("first event page = %+v", first.Page)
	}
	second, err := hub.ReadEventPage(ctx, created.TaskID, first.Page.NextAfterStreamSeq, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if second.Page.HasMore || len(second.Items) != 1 || second.Items[0].StreamSeq != 2 {
		t.Fatalf("second event page = %+v", second)
	}
}
