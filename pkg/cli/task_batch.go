package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/alecthomas/kong"
)

// BatchCommand is a measurement command exposed by non-streaming adapters.
type BatchCommand string

const (
	BatchCommandPing       BatchCommand = "ping"
	BatchCommandTraceroute BatchCommand = "traceroute"
	BatchCommandDNS        BatchCommand = "dns"
	BatchCommandSources    BatchCommand = "sources"
)

// BatchLimits bounds both task duration and the amount of returned output.
// Zero values are replaced by DefaultBatchLimits values.
type BatchLimits struct {
	DefaultCount     int
	MaxPingCount     int
	MaxTraceCount    int
	MaxDNSCount      int
	MaxInterval      time.Duration
	MaxPacketTimeout time.Duration
	MaxHops          int
	MaxSources       int
	MaxExecutionTime time.Duration
	MaxConcurrent    int
}

// DefaultBatchLimits prevents continuous tasks and bounds full route rounds.
func DefaultBatchLimits() BatchLimits {
	return BatchLimits{
		DefaultCount:     1,
		MaxPingCount:     5,
		MaxTraceCount:    2,
		MaxDNSCount:      5,
		MaxInterval:      time.Second,
		MaxPacketTimeout: time.Second,
		MaxHops:          30,
		MaxSources:       4,
		MaxExecutionTime: 45 * time.Second,
		MaxConcurrent:    4,
	}
}

func (limits BatchLimits) withDefaults() BatchLimits {
	defaults := DefaultBatchLimits()
	if limits.DefaultCount <= 0 {
		limits.DefaultCount = defaults.DefaultCount
	}
	if limits.MaxPingCount <= 0 {
		limits.MaxPingCount = defaults.MaxPingCount
	}
	if limits.MaxTraceCount <= 0 {
		limits.MaxTraceCount = defaults.MaxTraceCount
	}
	if limits.MaxDNSCount <= 0 {
		limits.MaxDNSCount = defaults.MaxDNSCount
	}
	if limits.MaxInterval <= 0 {
		limits.MaxInterval = defaults.MaxInterval
	}
	if limits.MaxPacketTimeout <= 0 {
		limits.MaxPacketTimeout = defaults.MaxPacketTimeout
	}
	if limits.MaxHops <= 0 {
		limits.MaxHops = defaults.MaxHops
	}
	if limits.MaxSources <= 0 {
		limits.MaxSources = defaults.MaxSources
	}
	if limits.MaxExecutionTime <= 0 {
		limits.MaxExecutionTime = defaults.MaxExecutionTime
	}
	if limits.MaxConcurrent <= 0 {
		limits.MaxConcurrent = defaults.MaxConcurrent
	}
	return limits
}

// BatchUsageError reports invalid adapter input without contacting the Hub.
type BatchUsageError struct {
	Err error
}

func (e *BatchUsageError) Error() string { return e.Err.Error() }
func (e *BatchUsageError) Unwrap() error { return e.Err }

// TaskBatchRunner reuses the Task CLI parsers, API client and renderers for
// bounded, non-streaming execution. Root is server-owned configuration; only
// subcommand flags are parsed from args, never Hub or credential root flags.
type TaskBatchRunner struct {
	Root   TaskCLICmd
	Client TaskAPIClient
	Limits BatchLimits
	once   sync.Once
	slots  chan struct{}
}

func clampBatchDuration(value, maximum time.Duration) time.Duration {
	if value <= 0 || value > maximum {
		return maximum
	}
	if value < time.Millisecond {
		return time.Millisecond
	}
	return value
}

func clampBatchProbe(probe *probeFlags, limits BatchLimits) {
	probe.Interval = clampBatchDuration(probe.Interval, limits.MaxInterval)
	probe.Timeout = clampBatchDuration(probe.Timeout, limits.MaxPacketTimeout)
	if len(probe.Source) > limits.MaxSources {
		probe.Source = probe.Source[:limits.MaxSources]
	}
}

func clampBatchCount(count *int, maximum, defaultCount int) {
	if *count <= 0 {
		*count = defaultCount
	}
	if *count > maximum {
		*count = maximum
	}
}

func parseBatchArgs(model any, name string, args []string, out io.Writer) (bool, error) {
	exited := false
	exitCode := 0
	parser, err := kong.New(
		model,
		kong.Name(name),
		kong.Writers(out, out),
		kong.Exit(func(code int) { exited = true; exitCode = code }),
	)
	if err != nil {
		return false, fmt.Errorf("construct %s parser: %w", name, err)
	}
	_, parseErr := parser.Parse(args)
	if exited {
		if exitCode != 0 {
			return true, &BatchUsageError{Err: fmt.Errorf("%s help exited with status %d", name, exitCode)}
		}
		return true, nil
	}
	if parseErr != nil {
		return false, &BatchUsageError{Err: parseErr}
	}
	return false, nil
}

func (r *TaskBatchRunner) client(ctx context.Context, out io.Writer) (TaskAPIClient, error) {
	if r.Client != nil {
		return r.Client, nil
	}
	root := r.Root
	root.disableInteractiveAuth = true
	return root.newClientWithContext(ctx, out)
}

func (r *TaskBatchRunner) acquire(ctx context.Context, limits BatchLimits) (func(), error) {
	r.once.Do(func() { r.slots = make(chan struct{}, limits.MaxConcurrent) })
	select {
	case r.slots <- struct{}{}:
		return func() { <-r.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Run executes one command to completion. The writer may be an os.File, a
// VirtualTerminal, or another writer; interactive rendering is opt-in through
// TerminalSizer rather than tied to the process's controlling terminal.
func (r *TaskBatchRunner) Run(ctx context.Context, command BatchCommand, args []string, out io.Writer) error {
	if out == nil {
		return &BatchUsageError{Err: errors.New("output writer is required")}
	}
	limits := r.Limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, limits.MaxExecutionTime)
	defer cancel()

	var execute func(context.Context, TaskAPIClient) error
	switch command {
	case BatchCommandPing:
		cmd := &TaskPingCmd{}
		help, err := parseBatchArgs(cmd, "ping", args, out)
		if err != nil || help {
			return err
		}
		clampBatchCount(&cmd.Count, limits.MaxPingCount, limits.DefaultCount)
		clampBatchProbe(&cmd.Probe, limits)
		execute = func(ctx context.Context, client TaskAPIClient) error {
			return cmd.RunWithClient(ctx, client, out)
		}
	case BatchCommandTraceroute:
		cmd := &TaskTraceCmd{}
		help, err := parseBatchArgs(cmd, "traceroute", args, out)
		if err != nil || help {
			return err
		}
		clampBatchCount(&cmd.Count, limits.MaxTraceCount, limits.DefaultCount)
		clampBatchProbe(&cmd.Probe, limits)
		if cmd.MaxHops > limits.MaxHops {
			cmd.MaxHops = limits.MaxHops
		}
		execute = func(ctx context.Context, client TaskAPIClient) error {
			return cmd.RunWithClient(ctx, client, out)
		}
	case BatchCommandDNS:
		cmd := &TaskDNSCmd{}
		help, err := parseBatchArgs(cmd, "dns", args, out)
		if err != nil || help {
			return err
		}
		if len(cmd.Targets) != 1 {
			return &BatchUsageError{Err: fmt.Errorf("dns batch command accepts exactly one query name")}
		}
		clampBatchCount(&cmd.Count, limits.MaxDNSCount, limits.DefaultCount)
		probe := cmd.probeFlags()
		clampBatchProbe(&probe, limits)
		cmd.applyProbeFlags(probe)
		cmd.clampResolvers(maxBatchDNSResolvers)
		execute = func(ctx context.Context, client TaskAPIClient) error {
			return cmd.RunWithClient(ctx, client, out)
		}
	case BatchCommandSources:
		cmd := &SourcesListCmd{}
		help, err := parseBatchArgs(cmd, "sources ls", args, out)
		if err != nil || help {
			return err
		}
		execute = func(ctx context.Context, client TaskAPIClient) error {
			return cmd.RunWithClient(ctx, client, out)
		}
	default:
		return &BatchUsageError{Err: fmt.Errorf("unsupported command %q", command)}
	}

	client, err := r.client(ctx, out)
	if err != nil {
		return err
	}
	release, err := r.acquire(ctx, limits)
	if err != nil {
		return err
	}
	defer release()
	runErr := execute(ctx, client)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.Join(fmt.Errorf("command exceeded %s: %w", limits.MaxExecutionTime, context.DeadlineExceeded), runErr)
	}
	return runErr
}
