package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func TestTaskBatchRunnerClampsPingDurationAndSourceLimits(t *testing.T) {
	client := &fakeTaskAPIClient{}
	runner := &TaskBatchRunner{Client: client}
	args := []string{
		"--count=99", "--interval=5s", "--timeout=5s",
		"--source=S1", "--source=S2", "--source=S3", "--source=S4", "--source=S5",
		"192.0.2.1",
	}
	if err := runner.Run(context.Background(), BatchCommandPing, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if client.spec.Count != 5 || client.spec.IntervalMS != 1000 || client.spec.PacketTimeoutMS != 1000 {
		t.Fatalf("clamped Ping spec = %+v", client.spec)
	}
	if len(client.spec.Sources) != 4 {
		t.Fatalf("clamped sources = %d", len(client.spec.Sources))
	}
}

func TestTaskBatchRunnerMakesContinuousCommandsFinite(t *testing.T) {
	for _, test := range []struct {
		name      string
		command   BatchCommand
		args      []string
		wantCount int
	}{
		{name: "Ping zero", command: BatchCommandPing, args: []string{"--count=0", "--source=S1", "192.0.2.1"}, wantCount: 1},
		{name: "Ping negative", command: BatchCommandPing, args: []string{"--count=-3", "--source=S1", "192.0.2.1"}, wantCount: 1},
		{name: "Trace rounds", command: BatchCommandTraceroute, args: []string{"--count=99", "--max-hops=90", "--source=S1", "192.0.2.1"}, wantCount: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeTaskAPIClient{}
			runner := &TaskBatchRunner{Client: client}
			if err := runner.Run(context.Background(), test.command, test.args, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			if client.spec.Count != test.wantCount {
				t.Fatalf("count = %d, want %d", client.spec.Count, test.wantCount)
			}
			if test.command == BatchCommandTraceroute && client.spec.MaxHops != 30 {
				t.Fatalf("max hops = %d", client.spec.MaxHops)
			}
		})
	}
}

func TestTaskBatchRunnerRejectsServerRootFlags(t *testing.T) {
	for _, flag := range []string{
		"--hub-url=http://127.0.0.1:8082",
		"--token-from-env=SECRET",
		"--insecure",
		"--backhaul-quic-address=127.0.0.1:18448",
	} {
		t.Run(flag, func(t *testing.T) {
			client := &fakeTaskAPIClient{}
			runner := &TaskBatchRunner{Client: client}
			err := runner.Run(context.Background(), BatchCommandPing, []string{flag, "192.0.2.1"}, &bytes.Buffer{})
			var usageErr *BatchUsageError
			if !errors.As(err, &usageErr) {
				t.Fatalf("root flag error = %v, want BatchUsageError", err)
			}
			if client.spec.Targets != nil {
				t.Fatal("invalid input reached CreateTask")
			}
		})
	}
}

func TestTaskBatchRunnerDeadlineCancelsRemoteTask(t *testing.T) {
	for _, subscriptionError := range []error{context.DeadlineExceeded, errors.New("socket closed")} {
		t.Run(subscriptionError.Error(), func(t *testing.T) {
			client := &fakeTaskAPIClient{}
			client.subscribe = func(ctx context.Context, _ taskclient.Transport, _ func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
				<-ctx.Done()
				return taskclient.SubscribeReport{}, subscriptionError
			}
			runner := &TaskBatchRunner{Client: client, Limits: BatchLimits{MaxExecutionTime: 10 * time.Millisecond}}
			err := runner.Run(context.Background(), BatchCommandPing, []string{"--source=S1", "192.0.2.1"}, &bytes.Buffer{})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("deadline error = %v", err)
			}
			if client.cancelledID != "fake-task" {
				t.Fatalf("cancelled task = %q", client.cancelledID)
			}
		})
	}
}

func TestTaskBatchRunnerHelpDoesNotCreateTask(t *testing.T) {
	client := &fakeTaskAPIClient{}
	runner := &TaskBatchRunner{Client: client}
	var output bytes.Buffer
	if err := runner.Run(context.Background(), BatchCommandPing, []string{"--help"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Usage:") || client.spec.Targets != nil {
		t.Fatalf("help output = %q, spec = %+v", output.String(), client.spec)
	}
}

func TestCommandOutputUsesInjectedKongWriter(t *testing.T) {
	var root TaskCLICmd
	var output bytes.Buffer
	parser, err := kong.New(&root, kong.Writers(&output, &output))
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := parser.Parse([]string{"ping", "192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if commandOutput(ctx) != &output {
		t.Fatal("Kong stdout was not used")
	}
	if commandOutput(nil) != os.Stdout {
		t.Fatal("default output is not os.Stdout")
	}
}
