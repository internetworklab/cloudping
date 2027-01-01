// Package taskmock provides a deterministic executor for local integration tests.
// It writes the same durable contracts as a production executor; its results are not network measurements.
package taskmock

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

type Executor struct {
	Store task.Store
	Now   func() time.Time
}

type Payload = task.ProbePayload
type Reply = task.ProbeReply

func (e *Executor) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func timeoutError(deadlineMS int) *task.Error {
	return &task.Error{
		Code: "reply_timeout", Message: "no reply was observed before the probe deadline",
		Source: "agent", Attribution: "unknown", Confidence: "unattributed", Stage: "receive",
		Scope: "observation", Terminal: true, RetryHint: "unknown",
		Details: map[string]any{"deadline_ms": deadlineMS},
	}
}

func wait(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (e *Executor) append(ctx context.Context, created task.Task, cell task.Cell, sample int64, observation int64, final bool, eventType string, outcome task.Outcome, payload any, probeErr *task.Error) error {
	source := created.Plan.Sources[0]
	target := created.Plan.Targets[0]
	for _, candidate := range created.Plan.Sources {
		if candidate.SourceID == cell.SourceID {
			source = candidate
		}
	}
	for _, candidate := range created.Plan.Targets {
		if candidate.TargetID == cell.TargetID {
			target = candidate
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal mock payload: %w", err)
	}
	now := e.now()
	agentEventID := fmt.Sprintf("mock-agent:%s:%d:%d", cell.CellKey, sample, observation)
	_, err = e.Store.AppendEvent(ctx, task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: eventType, OccurredAt: &now, ReceivedAt: now, AgentEventID: &agentEventID,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), ObservationSeq: observation, Final: final},
		Outcome:   &outcome, MatrixEligible: created.Kind == task.KindPing || created.Kind == task.KindDNS, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	})
	return err
}

func targetAddress(target task.Target) string {
	input := target.Input
	if host, _, err := net.SplitHostPort(input); err == nil {
		input = host
	}
	if address, err := netip.ParseAddr(input); err == nil {
		return address.String()
	}
	return "192.0.2.1"
}

func targetPort(target task.Target) int {
	_, port, err := net.SplitHostPort(target.Input)
	if err != nil {
		return 0
	}
	value, _ := strconv.Atoi(port)
	return value
}

func targetForCell(created task.Task, cell task.Cell) task.Target {
	for _, target := range created.Plan.Targets {
		if target.TargetID == cell.TargetID {
			return target
		}
	}
	return task.Target{}
}

func (e *Executor) executePing(ctx context.Context, created task.Task, cell task.Cell) error {
	for sample := 1; created.Plan.Effective.Count == -1 || sample <= created.Plan.Effective.Count; sample++ {
		if sample > 1 {
			if err := wait(ctx, time.Duration(created.Plan.Effective.IntervalMS)*time.Millisecond); err != nil {
				return err
			}
		}
		allocated, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
		if err != nil {
			return err
		}
		payload := Payload{ProtocolSeq: allocated, RTTNS: []int64{}, Replies: []Reply{}}
		outcome := task.Outcome{Status: "ok"}
		var probeErr *task.Error
		if allocated%4 == 0 {
			outcome.Status = "timeout"
			probeErr = timeoutError(created.Plan.Effective.PacketTimeoutMS)
		} else {
			rttNS := int64(10+len(cell.SourceID)%20)*int64(time.Millisecond) + allocated*250000
			rttMS := float64(rttNS) / 1e6
			payload.RTTNS = []int64{rttNS}
			target := targetForCell(created, cell)
			payload.Replies = []Reply{{Peer: targetAddress(target), ReceivedTTL: 54, Size: 64, LastHop: true}}
			if created.Plan.Effective.L4PacketType == "tcp" {
				mss, headerLen := 1460, 24
				payload.Replies[0].PeerPort = targetPort(target)
				payload.Replies[0].MSS = &mss
				payload.Replies[0].TCPHeaderLen = &headerLen
				payload.Replies[0].TCPSYN = true
				payload.Replies[0].TCPACK = true
				payload.Replies[0].IPProto = 6
			}
			outcome.RTTMS = &rttMS
		}
		eventType := "probe.icmp.result.v1"
		if created.Plan.Effective.L4PacketType == "udp" {
			eventType = "probe.udp.result.v1"
		}
		if created.Plan.Effective.L4PacketType == "tcp" {
			eventType = "probe.tcp.result.v1"
		}
		if err := e.append(ctx, created, cell, allocated, 0, true, eventType, outcome, payload, probeErr); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) executeTraceroute(ctx context.Context, created task.Task, cell task.Cell) error {
	first := created.Plan.Effective.FirstTTL
	last := min(created.Plan.Effective.MaxHops, first+2)
	for round := 1; created.Plan.Effective.Count == -1 || round <= created.Plan.Effective.Count; round++ {
		if round > 1 {
			if err := wait(ctx, time.Duration(created.Plan.Effective.IntervalMS)*time.Millisecond); err != nil {
				return err
			}
		}
		sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
		if err != nil {
			return err
		}
		for hop := first; hop <= last; hop++ {
			payload := Payload{ProtocolSeq: int64(hop), Hop: hop, RTTNS: []int64{}, Replies: []Reply{}}
			outcome := task.Outcome{Status: "ok"}
			var probeErr *task.Error
			if (sample+int64(hop))%5 == 0 {
				outcome.Status = "timeout"
				probeErr = timeoutError(created.Plan.Effective.PacketTimeoutMS)
			} else {
				rttNS := int64(hop)*1250000 + sample*250000
				rttMS := float64(rttNS) / 1e6
				peer := fmt.Sprintf("192.0.2.%d", (hop-1)%254+1)
				if hop == last {
					peer = targetAddress(targetForCell(created, cell))
				}
				payload.RTTNS = []int64{rttNS}
				payload.Replies = []Reply{{Peer: peer, RDNS: fmt.Sprintf("hop-%d.mock.invalid", hop), ReceivedTTL: 254, Size: 64, LastHop: hop == last}}
				outcome.RTTMS = &rttMS
			}
			if err := e.append(ctx, created, cell, sample, int64(hop-first), hop == last, "probe.traceroute.hop.v1", outcome, payload, probeErr); err != nil {
				return err
			}
		}
	}
	return nil
}

func mockDNSAnswers(queryType string) []string {
	switch queryType {
	case task.DNSQueryTypeA:
		return []string{"192.0.2.1"}
	case task.DNSQueryTypeAAAA:
		return []string{"2001:db8::1"}
	case task.DNSQueryTypeMX:
		return []string{"mail.mock.invalid (pref=10)"}
	case task.DNSQueryTypeNS:
		return []string{"ns.mock.invalid"}
	case task.DNSQueryTypeTXT:
		return []string{"mock TXT answer"}
	default:
		return []string{"target.mock.invalid"}
	}
}

func (e *Executor) executeDNS(ctx context.Context, created task.Task, cell task.Cell) error {
	target := targetForCell(created, cell)
	if target.DNS == nil {
		return fmt.Errorf("mock DNS target %s has no DNS metadata", target.TargetID)
	}
	for round := 0; round < created.Plan.Effective.Count; round++ {
		if round > 0 {
			if err := wait(ctx, time.Duration(created.Plan.Effective.IntervalMS)*time.Millisecond); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
		if err != nil {
			return err
		}
		elapsed := time.Millisecond
		rttMS := float64(1)
		payload := task.DNSResultPayload{
			Resolver: target.DNS.Resolver, Query: target.Input, QueryType: target.DNS.QueryType,
			Transport: target.DNS.Transport, ServerName: target.DNS.ServerName, Rcode: "NOERROR",
			Answers: mockDNSAnswers(target.DNS.QueryType), ElapsedNS: elapsed.Nanoseconds(), StartedAt: e.now(),
		}
		if err := e.append(ctx, created, cell, sample, 0, true, "probe.dns.result.v1", task.Outcome{Status: "ok", RTTMS: &rttMS}, payload, nil); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) Execute(ctx context.Context, created task.Task) error {
	if e == nil || e.Store == nil {
		return fmt.Errorf("mock executor store is required")
	}
	if _, err := task.TransitionTask(ctx, e.Store, created.TaskID, task.StatusRunning, nil); err != nil {
		return err
	}
	for _, cell := range created.Plan.Cells {
		var err error
		switch created.Kind {
		case task.KindPing:
			err = e.executePing(ctx, created, cell)
		case task.KindTraceroute:
			err = e.executeTraceroute(ctx, created, cell)
		case task.KindDNS:
			err = e.executeDNS(ctx, created, cell)
		default:
			err = fmt.Errorf("mock executor does not support task kind %q", created.Kind)
		}
		if err != nil {
			return err
		}
	}
	_, err := task.TransitionTask(ctx, e.Store, created.TaskID, task.StatusCompleted, nil)
	return err
}
