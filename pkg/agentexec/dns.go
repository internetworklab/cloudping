package agentexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	"github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
)

const maxDNSAnswers = 256

func dnsResolverHost(address string) (string, error) {
	if strings.HasPrefix(address, "tls://") {
		address = strings.TrimPrefix(address, "tls://")
	}
	if strings.HasPrefix(address, "https://") {
		u, err := url.Parse(address)
		if err != nil {
			return "", fmt.Errorf("invalid planned DoH resolver: %w", err)
		}
		address = u.Host
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("invalid planned DNS resolver %q: %w", address, err)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("invalid planned DNS resolver IP %q: %w", host, err)
	}
	return addr.Unmap().String(), nil
}

func (e *Executor) dnsAgent(ctx context.Context, created task.Task, cell task.Cell) (task.Source, task.Target, *nodereg.ConnRegistryData, bool, error) {
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return task.Source{}, task.Target{}, nil, false, err
	}
	if target.DNS == nil {
		return task.Source{}, task.Target{}, nil, false, fmt.Errorf("planned DNS target %s has no DNS metadata", target.TargetID)
	}
	registration := handler.GetConnWithCapabilitiesForSubject(e.ConnRegistry, source.NodeName, created.Owner.Subject, nodereg.AttributeKeyDNSProbeCapability)
	if registration == nil {
		return source, target, nil, false, e.appendCellError(ctx, created, cell, cellError(
			"agent_unavailable", "the source agent is unavailable or lacks the required DNS capability", "hub", "platform", "confirmed", "scheduling", "unknown"))
	}
	policyTarget, err := dnsResolverHost(target.DNS.Resolver)
	if err != nil {
		return task.Source{}, task.Target{}, nil, false, err
	}
	resolver := e.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	if !handler.CheckRemotePingerPolicy(ctx, registration, policyTarget, resolver, e.OutOfRespondRangePolicy) {
		return source, target, nil, false, e.appendCellError(ctx, created, cell, cellError(
			"target_policy_denied", "the DNS resolver is outside the source agent response range", "hub", "requester", "confirmed", "validation", "no"))
	}
	return source, target, registration, true, nil
}

func newDNSRequest(created task.Task, source task.Source, target task.Target, cellKey string, sample int64) pinger.SimplePingRequest {
	protocol := pinger.L7ProtoDNS
	transport := dnsprobe.Transport(target.DNS.Transport)
	timeout := int64(created.Plan.Effective.PacketTimeoutMS)
	return pinger.SimplePingRequest{
		From: []string{source.NodeName}, IntvMilliseconds: created.Plan.Effective.IntervalMS, PktTimeoutMilliseconds: created.Plan.Effective.PacketTimeoutMS,
		L7PacketType: &protocol,
		DNSTargets: []dnsprobe.LookupParameter{{
			CorrelationID: task.OperationID(created.TaskID, cellKey, sample),
			AddrPort:      target.DNS.Resolver, Target: target.Input, TimeoutMs: &timeout, Transport: &transport,
			QueryType: dnsprobe.DNSQueryType(target.DNS.QueryType), DoTServerName: target.DNS.ServerName,
		}},
	}
}

func dnsPayload(target task.Target, startedAt time.Time) task.DNSResultPayload {
	return task.DNSResultPayload{
		Resolver: target.DNS.Resolver, Query: target.Input, QueryType: target.DNS.QueryType, Transport: target.DNS.Transport,
		ServerName: target.DNS.ServerName, Answers: []string{}, StartedAt: startedAt.UTC(),
	}
}

func decodeDNSResult(event pinger.PingEvent) (dnsprobe.QueryResult, error) {
	if event.Data == nil {
		return dnsprobe.QueryResult{}, fmt.Errorf("DNS event has no data")
	}
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		return dnsprobe.QueryResult{}, fmt.Errorf("marshal DNS event: %w", err)
	}
	var result dnsprobe.QueryResult
	if err := json.Unmarshal(encoded, &result); err != nil {
		return dnsprobe.QueryResult{}, fmt.Errorf("decode DNS event: %w", err)
	}
	return result, nil
}

func observationError(code, message, source, attribution, confidence, stage string, rcode string) *task.Error {
	details := map[string]any{}
	if rcode != "" {
		details["rcode"] = rcode
	}
	return &task.Error{
		Code: code, Message: message, Source: source, Attribution: attribution, Confidence: confidence, Stage: stage,
		Scope: "observation", Terminal: true, RetryHint: "unknown", Details: details,
	}
}

func dnsObservation(target task.Target, result dnsprobe.QueryResult, fallbackStart time.Time) (task.DNSResultPayload, task.Outcome, *task.Error) {
	payload := dnsPayload(target, fallbackStart)
	if !result.StartedAt.IsZero() {
		payload.StartedAt = result.StartedAt.UTC()
	}
	payload.Rcode = result.Rcode
	payload.Answers = append([]string(nil), result.AnswerStrings...)
	if payload.Answers == nil {
		payload.Answers = []string{}
	}
	payload.ElapsedNS = result.Elapsed.Nanoseconds()
	outcome := task.Outcome{Status: "ok"}
	if result.Elapsed > 0 {
		elapsed := float64(result.Elapsed) / float64(time.Millisecond)
		outcome.RTTMS = &elapsed
	}
	rcode := strings.ToUpper(strings.TrimSpace(result.Rcode))
	if result.IOTimeout {
		outcome.Status = "timeout"
		return payload, outcome, observationError("dns_reply_timeout", "the DNS resolver did not respond before the query deadline", "agent", "unknown", "unattributed", "receive", "")
	}
	switch rcode {
	case "NXDOMAIN":
		outcome.Status = "nxdomain"
		return payload, outcome, nil
	case "SERVFAIL":
		outcome.Status = "servfail"
		return payload, outcome, observationError("dns_servfail", "the DNS resolver returned SERVFAIL", "external_dependency", "external_dependency", "confirmed", "target_protocol", rcode)
	case "REFUSED":
		outcome.Status = "refused"
		return payload, outcome, observationError("dns_refused", "the DNS resolver refused the query", "target_response", "target", "confirmed", "target_protocol", rcode)
	case "", "NOERROR":
		// Legacy errors below provide detail when no usable RCODE is present.
	default:
		outcome.Status = "protocol_error"
		return payload, outcome, observationError("dns_rcode_error", "the DNS resolver returned an unsuccessful RCODE", "target_response", "target", "confirmed", "target_protocol", rcode)
	}
	if result.NoSuchHost {
		outcome.Status = "name_not_resolved"
		return payload, outcome, observationError("dns_name_not_resolved", "the DNS resolver could not resolve the query name", "external_dependency", "external_dependency", "inferred", "resolution", "")
	}
	if result.ErrString != "" {
		outcome.Status = "error"
		return payload, outcome, observationError("dns_probe_error", "the agent reported a DNS query error", "agent", "unknown", "unattributed", "target_protocol", rcode)
	}
	return payload, outcome, nil
}

func (e *Executor) appendDNSResult(ctx context.Context, created task.Task, cell task.Cell, sample int64, payload task.DNSResultPayload, outcome task.Outcome, probeErr *task.Error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	payload = boundDNSPayload(payload)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal DNS result payload: %w", err)
	}
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return err
	}
	receivedAt := e.now()
	_, err = e.Store.AppendEvent(ctx, task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: "probe.dns.result.v1", OccurredAt: &payload.StartedAt, ReceivedAt: receivedAt,
		Source: &source, Target: &target, Cell: &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), ObservationSeq: 0, Final: true},
		Outcome:   &outcome, MatrixEligible: true, Payload: encoded, Error: probeErr, Warnings: []task.Error{},
	})
	return err
}

func (e *Executor) executeDNSRound(ctx context.Context, created task.Task, cell task.Cell, target task.Target, remote pinger.Pinger, sample int64, startedAt time.Time) (bool, error) {
	var result *dnsprobe.QueryResult
	var probeErr *task.Error
	seen := false
	for event := range remote.Ping(ctx) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if seen {
			result = nil
			probeErr = cellError("agent_event_invalid", "the agent returned multiple results for one DNS query", "hub", "platform", "confirmed", "hub_agent_transport", "unknown")
			continue
		}
		seen = true
		if eventErr := legacyEventError(event); eventErr != nil {
			probeErr = eventErr
			continue
		}
		decoded, err := decodeDNSResult(event)
		if err != nil {
			probeErr = cellError("agent_event_invalid", "the agent returned an invalid DNS result", "hub", "platform", "confirmed", "hub_agent_transport", "unknown")
			continue
		}
		result = &decoded
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if probeErr == nil && result == nil {
		probeErr = cellError("agent_stream_incomplete", "the agent DNS stream ended without a query result", "hub", "platform", "confirmed", "hub_agent_transport", "unknown")
	}
	if probeErr != nil {
		return true, e.appendDNSResult(ctx, created, cell, sample, dnsPayload(target, startedAt), task.Outcome{Status: "error"}, probeErr)
	}
	payload, outcome, resultErr := dnsObservation(target, *result, startedAt)
	return false, e.appendDNSResult(ctx, created, cell, sample, payload, outcome, resultErr)
}

func (e *Executor) executeDNSCell(ctx context.Context, created task.Task, cell task.Cell) error {
	source, target, registration, usable, err := e.dnsAgent(ctx, created, cell)
	if err != nil || !usable {
		return err
	}
	for round := 0; round < created.Plan.Effective.Count; round++ {
		if round > 0 {
			if err := waitBetweenRounds(ctx, time.Duration(created.Plan.Effective.IntervalMS)*time.Millisecond); err != nil {
				return err
			}
		}
		sample, err := e.Store.AllocateSampleSeq(ctx, created.TaskID, cell.CellKey)
		if err != nil {
			return err
		}
		startedAt := e.now()
		remote, connected := handler.NewRemotePinger(registration, newDNSRequest(created, source, target, cell.CellKey, sample))
		if !connected {
			probeErr := cellError("agent_transport_unavailable", "the source agent has no connected WebRTC backhaul", "hub", "platform", "confirmed", "scheduling", "unknown")
			return e.appendDNSResult(ctx, created, cell, sample, dnsPayload(target, startedAt), task.Outcome{Status: "error"}, probeErr)
		}
		stop, err := e.executeDNSRound(ctx, created, cell, target, remote, sample, startedAt)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}
	return nil
}

func boundDNSPayload(payload task.DNSResultPayload) task.DNSResultPayload {
	if len(payload.Answers) > maxDNSAnswers {
		payload.Answers = payload.Answers[:maxDNSAnswers]
		payload.AnswersTruncated = true
	}
	if payload.Answers == nil {
		payload.Answers = []string{}
	}
	if len(marshalDNSPayload(payload)) <= task.DefaultMaxEventPayload {
		return payload
	}
	payload.AnswersTruncated = true
	original := payload.Answers
	kept := []string{}
	payload.Answers = kept
	for _, answer := range original {
		candidate := append(append([]string(nil), kept...), answer)
		payload.Answers = candidate
		if len(marshalDNSPayload(payload)) <= task.DefaultMaxEventPayload {
			kept = candidate
			continue
		}
		low, high := 0, len(answer)
		best := ""
		for low <= high {
			mid := (low + high) / 2
			prefix := dnsUTF8Prefix(answer, mid)
			candidate = append(append([]string(nil), kept...), prefix)
			payload.Answers = candidate
			if len(marshalDNSPayload(payload)) <= task.DefaultMaxEventPayload {
				best = prefix
				low = mid + 1
			} else {
				high = mid - 1
			}
		}
		if best != "" {
			kept = append(kept, best)
		}
		break
	}
	payload.Answers = kept
	if len(marshalDNSPayload(payload)) > task.DefaultMaxEventPayload {
		payload.Answers = []string{}
	}
	return payload
}

func marshalDNSPayload(payload task.DNSResultPayload) []byte {
	encoded, _ := json.Marshal(payload)
	return encoded
}

func dnsUTF8Prefix(value string, size int) string {
	if size >= len(value) {
		return value
	}
	for size > 0 && !utf8.ValidString(value[:size]) {
		size--
	}
	return value[:size]
}
