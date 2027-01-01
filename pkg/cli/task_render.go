package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
)

func renderSources(out io.Writer, items []source.Info) error {
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "SOURCE\tCOUNTRY\tCITY\tASN\tCAPABILITIES"); err != nil {
		return err
	}
	for _, item := range items {
		capabilities := strings.Join(item.Capabilities, ",")
		if capabilities == "" {
			capabilities = "-"
		}
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", item.NodeName, displayOrDash(item.CountryCode), displayOrDash(item.City), displayOrDash(item.ASN), capabilities); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func displayOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

type renderBase struct {
	created     task.Task
	out         io.Writer
	terminalErr error
	writeErr    error
}

func (r *renderBase) printf(format string, args ...any) {
	if r.writeErr != nil {
		return
	}
	_, r.writeErr = fmt.Fprintf(r.out, format, args...)
}

func (r *renderBase) handleTaskEvent(event task.TaskEvent) (bool, error) {
	if event.Category == task.CategorySystem {
		return true, nil
	}
	if event.Category != task.CategoryTask {
		return false, nil
	}
	if event.Type != "task.state_changed.v1" {
		return false, fmt.Errorf("unsupported task event type %q", event.Type)
	}
	var change task.StateChangePayload
	if err := json.Unmarshal(event.Payload, &change); err != nil {
		return false, fmt.Errorf("decode task state change: %w", err)
	}
	if change.ToState == task.StatusFailed || change.ToState == task.StatusCancelled {
		if change.Reason != nil {
			r.terminalErr = fmt.Errorf("task %s: %s", change.ToState, change.Reason.Message)
		} else {
			r.terminalErr = fmt.Errorf("task %s", change.ToState)
		}
	}
	return true, nil
}

func (r *renderBase) finishTask() error {
	if r.writeErr != nil {
		return r.writeErr
	}
	return r.terminalErr
}

func (r *renderBase) ignoreCancellation() {
	r.terminalErr = nil
}

func decodeProbePayload(event task.TaskEvent, expectedType ...string) (task.ProbePayload, error) {
	validType := false
	for _, candidate := range expectedType {
		validType = validType || event.Type == candidate
	}
	if !validType {
		return task.ProbePayload{}, fmt.Errorf("unsupported probe event type %q", event.Type)
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return payload, fmt.Errorf("decode %s payload: %w", event.Type, err)
	}
	return payload, nil
}

type pingStats struct {
	transmitted int
	received    int
	rtts        []float64
}

type pingRenderer struct {
	renderBase
	multiSource bool
	stats       map[string]*pingStats
	startOnce   sync.Once
}

func newPingRenderer(out io.Writer, created task.Task) *pingRenderer {
	r := &pingRenderer{renderBase: renderBase{created: created, out: out}, multiSource: len(created.Plan.Sources) > 1, stats: make(map[string]*pingStats)}
	for _, source := range created.Plan.Sources {
		r.stats[source.SourceID] = &pingStats{}
	}
	return r
}

func (r *pingRenderer) Start() {
	r.startOnce.Do(func() {
		title := "PING"
		if r.created.Plan.Effective.L4PacketType == "tcp" {
			title = "TCP PING"
		}
		for _, source := range r.created.Plan.Sources {
			r.printf("%s %s from %s\n", title, r.created.Plan.Targets[0].Input, source.SourceID)
		}
	})
}

func (r *pingRenderer) prefix(sourceID string) string {
	if r.multiSource {
		return sourceID + ": "
	}
	return ""
}

func (r *pingRenderer) Handle(message task.StreamMessage) error {
	r.Start()
	if message.Event == nil {
		return fmt.Errorf("renderer received no event")
	}
	event := *message.Event
	if handled, err := r.handleTaskEvent(event); handled || err != nil {
		return err
	}
	payload, err := decodeProbePayload(event, "probe.icmp.result.v1", "probe.udp.result.v1", "probe.tcp.result.v1")
	if err != nil {
		return err
	}
	tcp := event.Type == "probe.tcp.result.v1"
	sequenceLabel := "icmp_seq"
	if tcp {
		sequenceLabel = "tcp_seq"
	}
	if event.Operation == nil || !event.Operation.Final || event.Source == nil || event.Outcome == nil {
		return nil
	}
	if payload.ProtocolSeq < 1 {
		return fmt.Errorf("Ping payload has invalid protocol_seq")
	}
	stats := r.stats[event.Source.SourceID]
	if stats == nil {
		return fmt.Errorf("Ping event refers to unknown source %q", event.Source.SourceID)
	}
	stats.transmitted++
	prefix := r.prefix(event.Source.SourceID)
	if event.Outcome.Status == "timeout" {
		r.printf("%sRequest timeout for %s=%d\n", prefix, sequenceLabel, payload.ProtocolSeq)
		return nil
	}
	if event.Outcome.Status != "ok" {
		if event.Error != nil {
			r.printf("%sProbe %s: %s\n", prefix, event.Outcome.Status, event.Error.Message)
		} else {
			r.printf("%sProbe %s for %s=%d\n", prefix, event.Outcome.Status, sequenceLabel, payload.ProtocolSeq)
		}
		return nil
	}
	if len(payload.RTTNS) == 0 || payload.RTTNS[0] <= 0 || len(payload.Replies) == 0 {
		return fmt.Errorf("successful Ping event is missing RTT or reply")
	}
	rttMS := float64(payload.RTTNS[0]) / 1e6
	reply := payload.Replies[0]
	peer := reply.Peer
	if reply.RDNS != "" {
		peer = fmt.Sprintf("%s (%s)", reply.RDNS, reply.Peer)
	}
	stats.received++
	stats.rtts = append(stats.rtts, rttMS)
	if tcp {
		if reply.PeerPort < 1 || reply.PeerPort > 65535 {
			return fmt.Errorf("successful TCP Ping event has invalid peer_port")
		}
		details := []string{fmt.Sprintf("tcp_seq=%d", payload.ProtocolSeq), fmt.Sprintf("port=%d", reply.PeerPort)}
		if reply.ReceivedTTL > 0 {
			details = append(details, fmt.Sprintf("ttl=%d", reply.ReceivedTTL))
		}
		if reply.MSS != nil {
			details = append(details, fmt.Sprintf("mss=%d", *reply.MSS))
		}
		if reply.TCPHeaderLen != nil {
			details = append(details, fmt.Sprintf("tcp_header_len=%d", *reply.TCPHeaderLen))
		}
		r.printf("%s%d bytes from %s: %s time=%.3f ms\n", prefix, reply.Size, peer, strings.Join(details, " "), rttMS)
		return nil
	}
	r.printf("%s%d bytes from %s: icmp_seq=%d ttl=%d time=%.3f ms\n", prefix, reply.Size, peer, payload.ProtocolSeq, reply.ReceivedTTL, rttMS)
	return nil
}

func (r *pingRenderer) Finish() error {
	for _, source := range r.created.Plan.Sources {
		stats := r.stats[source.SourceID]
		if stats == nil || stats.transmitted == 0 {
			continue
		}
		loss := float64(stats.transmitted-stats.received) * 100 / float64(stats.transmitted)
		r.printf("\n--- %s ping statistics from %s ---\n", r.created.Plan.Targets[0].Input, source.SourceID)
		r.printf("%d packets transmitted, %d received, %.1f%% packet loss\n", stats.transmitted, stats.received, loss)
		if len(stats.rtts) > 0 {
			minRTT, maxRTT, total := stats.rtts[0], stats.rtts[0], 0.0
			for _, value := range stats.rtts {
				minRTT, maxRTT = min(minRTT, value), max(maxRTT, value)
				total += value
			}
			average := total / float64(len(stats.rtts))
			variance := 0.0
			for _, value := range stats.rtts {
				variance += (value - average) * (value - average)
			}
			variance /= float64(len(stats.rtts))
			r.printf("round-trip min/avg/max/stddev = %.3f/%.3f/%.3f/%.3f ms\n", minRTT, average, maxRTT, math.Sqrt(variance))
		}
	}
	return r.finishTask()
}
