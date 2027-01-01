package agentexec

import (
	"context"

	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
)

type legacyOperation struct {
	sample      int64
	observation int64
	seenReplies int
}

func (e *Executor) executePingCell(ctx context.Context, created task.Task, cell task.Cell) error {
	if created.Plan.Effective.L4PacketType == "tcp" {
		return e.executeTCPPingCell(ctx, created, cell)
	}
	remote, usable, err := e.remotePinger(ctx, created, cell, created.Plan.Effective.Count, &pinger.RangeTTL{TTLs: []int{64}})
	if err != nil || !usable {
		return err
	}
	operations := make(map[int]*legacyOperation)
	stopped := false
	for legacy := range remote.Ping(ctx) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if probeErr := legacyEventError(legacy); probeErr != nil {
			stopped = true
			if err := e.appendCellError(ctx, created, cell, probeErr); err != nil {
				return err
			}
			break
		}
		entry, err := decodeTrackerEntry(legacy)
		if err != nil {
			stopped = true
			if err := e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an invalid ICMP tracker event"); err != nil {
				return err
			}
			break
		}
		operation := operations[entry.Seq]
		first := operation == nil
		if first {
			sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
			if err != nil {
				return err
			}
			operation = &legacyOperation{sample: sample}
			operations[entry.Seq] = operation
		}
		if entry.Seq < 1 || len(entry.Raw) < operation.seenReplies || (!first && len(entry.Raw) == operation.seenReplies) {
			continue
		}
		event, err := adaptSnapshot(created, cell, entry, operation.sample, operation.observation, first, !first, operation.seenReplies, e.now())
		if err != nil {
			stopped = true
			if err := e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an inconsistent ICMP tracker event"); err != nil {
				return err
			}
			break
		}
		if _, err := e.Store.AppendEvent(ctx, event); err != nil {
			return err
		}
		operation.seenReplies = len(entry.Raw)
		operation.observation++
	}
	if stopped {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for sequence := 1; sequence <= created.Plan.Effective.Count; sequence++ {
		if operations[sequence] == nil {
			return e.appendProtocolError(ctx, created, cell, "agent_stream_incomplete", "the agent probe stream ended before all Ping operations were observed")
		}
	}
	return nil
}
