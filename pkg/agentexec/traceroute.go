package agentexec

import (
	"context"
	"time"

	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
)

func (e *Executor) executeTracerouteCell(ctx context.Context, created task.Task, cell task.Cell) error {
	firstTTL := created.Plan.Effective.FirstTTL
	maxProbes := created.Plan.Effective.MaxHops - firstTTL + 1
	for round := 0; created.Plan.Effective.Count == -1 || round < created.Plan.Effective.Count; round++ {
		if round > 0 {
			if err := waitBetweenRounds(ctx, time.Duration(created.Plan.Effective.IntervalMS)*time.Millisecond); err != nil {
				return err
			}
		}
		remote, usable, err := e.remotePinger(ctx, created, cell, maxProbes, &pinger.AutoTTL{Start: firstTTL, Next: firstTTL})
		if err != nil || !usable {
			return err
		}
		sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
		if err != nil {
			return err
		}
		completed, stop, err := e.executeTracerouteRound(ctx, created, cell, remote, sample, maxProbes)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
		if !completed {
			return e.appendProtocolError(ctx, created, cell, "agent_stream_incomplete", "the agent traceroute stream ended before the round reached its final hop or probe limit")
		}
	}
	return nil
}

func (e *Executor) executeTracerouteRound(ctx context.Context, created task.Task, cell task.Cell, remote pinger.Pinger, sample int64, maxProbes int) (completed, stop bool, err error) {
	roundCtx, cancel := context.WithCancel(ctx)
	events := remote.Ping(roundCtx)
	defer func() {
		cancel()
		go func() {
			for range events {
			}
		}()
	}()
	operations := make(map[int]*legacyOperation)
	observation := int64(0)
	lastHop := false
	for legacy := range events {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		if probeErr := legacyEventError(legacy); probeErr != nil {
			return false, true, e.appendCellError(ctx, created, cell, probeErr)
		}
		entry, err := decodeTrackerEntry(legacy)
		if err != nil || entry.Seq < 1 || entry.Seq > maxProbes || entry.TTL != created.Plan.Effective.FirstTTL+entry.Seq-1 || entry.TTL > created.Plan.Effective.MaxHops {
			return false, true, e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an invalid traceroute hop event")
		}
		operation := operations[entry.Seq]
		if operation == nil {
			operation = &legacyOperation{sample: sample}
			operations[entry.Seq] = operation
		}
		if len(entry.Raw) < operation.seenReplies || (operation.observation > 0 && len(entry.Raw) == operation.seenReplies) {
			continue
		}
		final := entry.FoundLastHop() || entry.Seq == maxProbes
		duplicate := operation.observation > 0
		event, err := adaptSnapshot(created, cell, entry, sample, observation, final, duplicate, operation.seenReplies, e.now())
		if err != nil {
			return false, true, e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an inconsistent traceroute hop event")
		}
		if _, err := e.Store.AppendEvent(ctx, event); err != nil {
			return false, false, err
		}
		operation.seenReplies = len(entry.Raw)
		operation.observation++
		observation++
		if entry.FoundLastHop() {
			lastHop = true
			cancel()
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	return lastHop || len(operations) == maxProbes, false, nil
}
