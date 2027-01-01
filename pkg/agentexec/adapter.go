package agentexec

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/task"
)

func planEndpoints(created task.Task, cell task.Cell) (task.Source, task.Target, error) {
	var source *task.Source
	var target *task.Target
	for index := range created.Plan.Sources {
		if created.Plan.Sources[index].SourceID == cell.SourceID {
			source = &created.Plan.Sources[index]
		}
	}
	for index := range created.Plan.Targets {
		if created.Plan.Targets[index].TargetID == cell.TargetID {
			target = &created.Plan.Targets[index]
		}
	}
	if source == nil || target == nil {
		return task.Source{}, task.Target{}, fmt.Errorf("plan cell %s has no source or target", cell.CellKey)
	}
	return *source, *target, nil
}

func cloneTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	value = value.UTC()
	return &value
}

func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func convertReply(reply raw.ICMPReceiveReply) task.ProbeReply {
	converted := task.ProbeReply{
		Peer: reply.Peer, RDNS: firstString(reply.PeerRDNS), ReceivedTTL: reply.TTL, Size: reply.Size,
		LastHop: reply.LastHop, ReceivedAt: cloneTime(reply.ReceivedAt), INetFamily: reply.INetFamily,
		ICMPType: reply.ICMPType, ICMPCode: reply.ICMPCode, IPProto: reply.IPProto, SetMTUTo: reply.SetMTUTo,
	}
	if reply.PeerASN != nil {
		converted.ASN = *reply.PeerASN
	}
	if reply.PeerISP != nil {
		converted.ISP = *reply.PeerISP
	}
	if reply.PeerLocation != nil {
		converted.Location = *reply.PeerLocation
	}
	if reply.PeerExactLocation != nil {
		latitude, longitude := reply.PeerExactLocation.Latitude, reply.PeerExactLocation.Longitude
		converted.Latitude, converted.Longitude = &latitude, &longitude
	}
	if info := reply.PeerIPInfo; info != nil {
		if converted.ASN == "" {
			converted.ASN = info.ASN
		}
		if converted.ISP == "" {
			converted.ISP = info.ISP
		}
		if converted.Location == "" {
			converted.Location = info.Location
		}
		if info.Region != nil {
			converted.Region = *info.Region
		}
		if info.City != nil {
			converted.City = *info.City
		}
		if info.Country != nil {
			converted.Country = *info.Country
		}
		if info.ISO3166Alpha2 != nil {
			converted.CountryCode = *info.ISO3166Alpha2
		}
		if info.Exact != nil {
			latitude, longitude := info.Exact.Latitude, info.Exact.Longitude
			converted.Latitude, converted.Longitude = &latitude, &longitude
		}
	}
	return converted
}

func timeoutError(deadlineMS int) *task.Error {
	return &task.Error{
		Code: "reply_timeout", Message: "no reply was observed before the probe deadline",
		Source: "agent", Attribution: "unknown", Confidence: "unattributed", Stage: "receive",
		Scope: "observation", Terminal: true, RetryHint: "unknown", Details: map[string]any{"deadline_ms": deadlineMS},
	}
}

func responseError(created task.Task, reply raw.ICMPReceiveReply) (string, *task.Error) {
	if reply.ICMPType == nil {
		return "ok", nil
	}
	typeValue := *reply.ICMPType
	isTimeExceeded := (reply.INetFamily == 4 && typeValue == 11) || (reply.INetFamily == 6 && typeValue == 3)
	isDestinationUnreachable := (reply.INetFamily == 4 && typeValue == 3) || (reply.INetFamily == 6 && typeValue == 1)
	details := map[string]any{"inet_family": reply.INetFamily, "icmp_type": typeValue}
	if reply.ICMPCode != nil {
		details["icmp_code"] = *reply.ICMPCode
	}
	if created.Kind == task.KindPing && isTimeExceeded {
		return "unreachable", &task.Error{
			Code: "icmp_time_exceeded", Message: "an intermediate router reported ICMP time exceeded",
			Source: "intermediate_response", Attribution: "network_path", Confidence: "confirmed", Stage: "receive",
			Scope: "observation", Terminal: true, RetryHint: "unknown", Details: details,
		}
	}
	if isDestinationUnreachable {
		source, attribution, stage := "intermediate_response", "network_path", "receive"
		message := "an intermediate router reported ICMP destination unreachable"
		if reply.LastHop {
			source, attribution, stage = "target_response", "target", "target_protocol"
			message = "the target reported ICMP destination unreachable"
		}
		return "unreachable", &task.Error{
			Code: "icmp_destination_unreachable", Message: message,
			Source: source, Attribution: attribution, Confidence: "confirmed", Stage: stage,
			Scope: "observation", Terminal: true, RetryHint: "unknown", Details: details,
		}
	}
	return "ok", nil
}

func eventType(created task.Task) string {
	if created.Kind == task.KindDNS {
		return "probe.dns.result.v1"
	}
	if created.Kind == task.KindTraceroute {
		return "probe.traceroute.hop.v1"
	}
	if created.Plan.Effective.L4PacketType == "udp" {
		return "probe.udp.result.v1"
	}
	if created.Plan.Effective.L4PacketType == "tcp" {
		return "probe.tcp.result.v1"
	}
	return "probe.icmp.result.v1"
}

// adaptSnapshot converts only replies after previousReplies. Legacy snapshots
// accumulate Raw replies, so every later conversion must be incremental.
func adaptSnapshot(created task.Task, cell task.Cell, entry raw.ICMPTrackerEntry, sampleSeq, observationSeq int64, final, duplicate bool, previousReplies int, receivedAt time.Time) (task.TaskEvent, error) {
	if previousReplies < 0 || previousReplies > len(entry.Raw) || len(entry.RTTNanoSecs) < len(entry.Raw) {
		return task.TaskEvent{}, fmt.Errorf("invalid legacy snapshot reply/RTT cardinality")
	}
	if entry.Seq < 1 || entry.TTL < 1 {
		return task.TaskEvent{}, fmt.Errorf("invalid legacy protocol seq or TTL")
	}
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return task.TaskEvent{}, err
	}
	payload := task.ProbePayload{
		ProtocolSeq: int64(entry.Seq), SentTTL: entry.TTL, SentAt: cloneTime(entry.SentAt), Duplicate: duplicate,
		RTTNS: append([]int64(nil), entry.RTTNanoSecs[previousReplies:]...), Replies: []task.ProbeReply{},
	}
	if entry.OriginDstAddr != nil {
		payload.ResolvedIP = entry.OriginDstAddr.IP.String()
	}
	if created.Kind == task.KindTraceroute {
		payload.Hop = entry.TTL
	}
	for _, reply := range entry.Raw[previousReplies:] {
		payload.Replies = append(payload.Replies, convertReply(reply))
	}
	outcome := task.Outcome{Status: "ok"}
	var probeErr *task.Error
	if len(entry.Raw) == 0 {
		outcome.Status = "timeout"
		probeErr = timeoutError(created.Plan.Effective.PacketTimeoutMS)
	} else {
		outcome.Status, probeErr = responseError(created, entry.Raw[previousReplies])
	}
	if len(payload.RTTNS) > 0 {
		rttMS := float64(payload.RTTNS[0]) / 1e6
		outcome.RTTMS = &rttMS
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return task.TaskEvent{}, fmt.Errorf("marshal adapted probe payload: %w", err)
	}
	return task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: eventType(created), OccurredAt: cloneTime(entry.SentAt), ReceivedAt: receivedAt.UTC(),
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sampleSeq},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sampleSeq), ObservationSeq: observationSeq, Final: final},
		Outcome:   &outcome, MatrixEligible: created.Kind == task.KindPing, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	}, nil
}
