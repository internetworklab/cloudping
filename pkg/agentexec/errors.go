package agentexec

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/task"
)

func cellError(code, message, source, attribution, confidence, stage, retry string) *task.Error {
	return &task.Error{
		Code: code, Message: message, Source: source, Attribution: attribution, Confidence: confidence,
		Stage: stage, Scope: "cell", Terminal: true, RetryHint: retry,
	}
}

func (e *Executor) appendCellError(ctx context.Context, created task.Task, cell task.Cell, probeErr *task.Error) error {
	sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
	if err != nil {
		return err
	}
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return err
	}
	if created.Kind == task.KindDNS {
		return e.appendDNSResult(ctx, created, cell, sample, dnsPayload(target, e.now()), task.Outcome{Status: "error"}, probeErr)
	}
	payload := task.ProbePayload{ProtocolSeq: 1, RTTNS: []int64{}, Replies: []task.ProbeReply{}}
	if created.Kind == task.KindTraceroute {
		payload.Hop = created.Plan.Effective.FirstTTL
	}
	encoded, _ := json.Marshal(payload)
	now := e.now()
	outcome := task.Outcome{Status: "error"}
	_, err = e.Store.AppendEvent(ctx, task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: eventType(created), OccurredAt: &now, ReceivedAt: now,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
		Outcome:   &outcome, MatrixEligible: created.Kind == task.KindPing, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	})
	return err
}

func legacyEventError(event pinger.PingEvent) *task.Error {
	if event.Error != nil {
		return cellError("agent_stream_error", "the hub could not read the agent probe stream", "hub", "platform", "confirmed", "hub_agent_transport", "unknown")
	}
	if event.Err != nil {
		return cellError("agent_probe_error", "the agent reported a probe setup or execution error", "agent", "unknown", "unattributed", "internal", "unknown")
	}
	return nil
}

func decodeTrackerEntry(event pinger.PingEvent) (raw.ICMPTrackerEntry, error) {
	if event.Data == nil {
		return raw.ICMPTrackerEntry{}, fmt.Errorf("legacy event has no data")
	}
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		return raw.ICMPTrackerEntry{}, fmt.Errorf("marshal legacy event data: %w", err)
	}
	var entry raw.ICMPTrackerEntry
	if err := json.Unmarshal(encoded, &entry); err != nil {
		return raw.ICMPTrackerEntry{}, fmt.Errorf("decode legacy ICMP tracker entry: %w", err)
	}
	return entry, nil
}

func (e *Executor) appendProtocolError(ctx context.Context, created task.Task, cell task.Cell, code, message string) error {
	return e.appendCellError(ctx, created, cell, cellError(code, message, "hub", "platform", "confirmed", "hub_agent_transport", "unknown"))
}
