package cli

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func TestTaskBatchRunnerDeadlinePreservesCancellationFailure(t *testing.T) {
	cancelErr := errors.New("cancel failed")
	client := &fakeTaskAPIClient{cancelErr: cancelErr}
	client.subscribe = func(ctx context.Context, _ taskclient.Transport, _ func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		<-ctx.Done()
		return taskclient.SubscribeReport{}, ctx.Err()
	}
	runner := &TaskBatchRunner{Client: client, Limits: BatchLimits{MaxExecutionTime: 10 * time.Millisecond}}
	err := runner.Run(context.Background(), BatchCommandPing, []string{"--source=S1", "192.0.2.1"}, &bytes.Buffer{})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cancelErr) {
		t.Fatalf("deadline/cancel error = %v", err)
	}
}

func TestTaskBatchRunnerBoundsConcurrentExecution(t *testing.T) {
	runner := &TaskBatchRunner{Limits: BatchLimits{MaxConcurrent: 2}}
	limits := runner.Limits.withDefaults()
	releaseFirst, err := runner.acquire(context.Background(), limits)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	releaseSecond, err := runner.acquire(context.Background(), limits)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSecond()
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := runner.acquire(waitCtx, limits); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third acquire error = %v", err)
	}
}
