package agentexec

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/tcping"
)

func decodeTCPTrackerEvent(event pinger.PingEvent) (tcping.TrackerEvent, error) {
	if event.Data == nil {
		return tcping.TrackerEvent{}, fmt.Errorf("TCP event has no data")
	}
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		return tcping.TrackerEvent{}, fmt.Errorf("marshal TCP event data: %w", err)
	}
	var trackerEvent tcping.TrackerEvent
	if err := json.Unmarshal(encoded, &trackerEvent); err != nil {
		return tcping.TrackerEvent{}, fmt.Errorf("decode TCP tracker event: %w", err)
	}
	if err := validateTCPTrackerEvent(trackerEvent); err != nil {
		return tcping.TrackerEvent{}, err
	}
	return trackerEvent, nil
}

func validateTCPTrackerEvent(trackerEvent tcping.TrackerEvent) error {
	details := trackerEvent.Details
	if details == nil || details.Seq < 0 || details.Request == nil {
		return fmt.Errorf("TCP tracker event has invalid receipt")
	}
	if details.Request.DstIP == nil || details.Request.DstPort < 1 || details.Request.DstPort > 65535 {
		return fmt.Errorf("TCP tracker event has invalid destination")
	}
	switch trackerEvent.Type {
	case tcping.TrackerEVTimeout:
	case tcping.TrackerEVReceived:
		packet := details.ReceivedPkt
		if packet == nil || packet.TCP == nil || packet.SrcIP == nil || !packet.TCP.SYN || !packet.TCP.ACK {
			return fmt.Errorf("received TCP event does not contain a SYN-ACK reply")
		}
	default:
		return fmt.Errorf("unknown TCP tracker event type %q", trackerEvent.Type)
	}
	return nil
}

func convertTCPReply(packet *tcping.PacketInfo, receivedAt time.Time) task.ProbeReply {
	family := 6
	if packet.SrcIP.To4() != nil {
		family = 4
	}
	reply := convertReply(raw.ICMPReceiveReply{
		Peer: packet.SrcIP.String(), PeerRDNS: packet.PeerRDNS, TTL: packet.TTL, Size: packet.Size,
		LastHop: true, ReceivedAt: receivedAt, INetFamily: family, IPProto: 6,
		PeerASN: packet.PeerASN, PeerISP: packet.PeerISP, PeerLocation: packet.PeerLocation,
		PeerExactLocation: packet.PeerExactLocation, PeerIPInfo: packet.PeerIPInfo,
	})
	reply.PeerPort = int(packet.TCP.SrcPort)
	reply.MSS = packet.MSS
	reply.TCPHeaderLen = packet.TCPHeaderLen
	reply.TCPSYN = packet.TCP.SYN
	reply.TCPACK = packet.TCP.ACK
	reply.TCPRST = packet.TCP.RST
	return reply
}

func adaptTCPSnapshot(created task.Task, cell task.Cell, trackerEvent tcping.TrackerEvent, sampleSeq, observationSeq int64, final, duplicate bool, receivedAt time.Time) (task.TaskEvent, error) {
	if err := validateTCPTrackerEvent(trackerEvent); err != nil {
		return task.TaskEvent{}, err
	}
	details := trackerEvent.Details
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return task.TaskEvent{}, err
	}
	payload := task.ProbePayload{
		ProtocolSeq: int64(details.Seq) + 1, SentTTL: details.SentTTL, SentAt: cloneTime(details.SentAt),
		ResolvedIP: details.Request.DstIP.String(), Duplicate: duplicate, RTTNS: []int64{}, Replies: []task.ProbeReply{},
	}
	outcome := task.Outcome{Status: "timeout"}
	var probeErr *task.Error = timeoutError(created.Plan.Effective.PacketTimeoutMS)
	if trackerEvent.Type == tcping.TrackerEVReceived {
		if details.RTT < 0 {
			return task.TaskEvent{}, fmt.Errorf("invalid negative TCP RTT")
		}
		rttNS := details.RTT.Nanoseconds()
		rttMS := float64(rttNS) / 1e6
		payload.RTTNS = append(payload.RTTNS, rttNS)
		payload.Replies = append(payload.Replies, convertTCPReply(details.ReceivedPkt, details.ReceivedAt))
		outcome.Status = "ok"
		outcome.RTTMS = &rttMS
		probeErr = nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return task.TaskEvent{}, fmt.Errorf("marshal adapted TCP payload: %w", err)
	}
	return task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: "probe.tcp.result.v1", OccurredAt: cloneTime(details.SentAt), ReceivedAt: receivedAt.UTC(),
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sampleSeq},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sampleSeq), ObservationSeq: observationSeq, Final: final},
		Outcome:   &outcome, MatrixEligible: true, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	}, nil
}

func (e *Executor) executeTCPPingCell(ctx context.Context, created task.Task, cell task.Cell) error {
	remote, usable, err := e.remotePinger(ctx, created, cell, created.Plan.Effective.Count, &pinger.RangeTTL{TTLs: []int{64}})
	if err != nil || !usable {
		return err
	}
	type tcpOperation struct {
		sample      int64
		observation int64
	}
	operations := make(map[int]*tcpOperation)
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
		trackerEvent, err := decodeTCPTrackerEvent(legacy)
		if err != nil {
			stopped = true
			if err := e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an invalid TCP tracker event"); err != nil {
				return err
			}
			break
		}
		sequence := trackerEvent.Details.Seq + 1
		operation := operations[sequence]
		first := operation == nil
		if first {
			sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
			if err != nil {
				return err
			}
			operation = &tcpOperation{sample: sample}
			operations[sequence] = operation
		}
		event, err := adaptTCPSnapshot(created, cell, trackerEvent, operation.sample, operation.observation, first, !first, e.now())
		if err != nil {
			stopped = true
			if err := e.appendProtocolError(ctx, created, cell, "agent_event_invalid", "the agent returned an inconsistent TCP tracker event"); err != nil {
				return err
			}
			break
		}
		if _, err := e.Store.AppendEvent(ctx, event); err != nil {
			return err
		}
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
			return e.appendProtocolError(ctx, created, cell, "agent_stream_incomplete", "the agent probe stream ended before all TCP Ping operations were observed")
		}
	}
	return nil
}
