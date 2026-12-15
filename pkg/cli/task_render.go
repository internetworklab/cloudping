package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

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
		for _, source := range r.created.Plan.Sources {
			r.printf("PING %s from %s\n", r.created.Plan.Targets[0].Input, source.SourceID)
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
	payload, err := decodeProbePayload(event, "probe.icmp.result.v1", "probe.udp.result.v1")
	if err != nil {
		return err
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
		r.printf("%sRequest timeout for icmp_seq=%d\n", prefix, payload.ProtocolSeq)
		return nil
	}
	if event.Outcome.Status != "ok" {
		if event.Error != nil {
			r.printf("%sProbe %s: %s\n", prefix, event.Outcome.Status, event.Error.Message)
		} else {
			r.printf("%sProbe %s for icmp_seq=%d\n", prefix, event.Outcome.Status, payload.ProtocolSeq)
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

type routeRecord struct {
	sourceID string
	sample   int64
	hop      int
	event    task.TaskEvent
	payload  task.ProbePayload
}

type traceRenderer struct {
	renderBase
	multiSource bool
	lastSamples map[string]int64
	startOnce   sync.Once
}

func newTraceRenderer(out io.Writer, created task.Task) *traceRenderer {
	return &traceRenderer{renderBase: renderBase{created: created, out: out}, multiSource: len(created.Plan.Sources) > 1, lastSamples: make(map[string]int64)}
}

func (r *traceRenderer) Start() {
	r.startOnce.Do(func() {
		for sourceIndex, source := range r.created.Plan.Sources {
			if sourceIndex > 0 {
				r.printf("\n")
			}
			r.printf("traceroute to %s from %s, %d hops max\n", r.created.Plan.Targets[0].Input, source.SourceID, r.created.Plan.Effective.MaxHops)
		}
	})
}

func routeRecordFromEvent(event task.TaskEvent) (routeRecord, error) {
	payload, err := decodeProbePayload(event, "probe.traceroute.hop.v1")
	if err != nil {
		return routeRecord{}, err
	}
	if event.Source == nil || event.Cell == nil || event.Outcome == nil || payload.Hop < 1 {
		return routeRecord{}, fmt.Errorf("route event is missing source, cell, outcome or valid hop")
	}
	if event.Outcome.Status == "ok" && (len(payload.RTTNS) == 0 || len(payload.Replies) == 0) {
		return routeRecord{}, fmt.Errorf("successful route event is missing RTT or reply")
	}
	return routeRecord{sourceID: event.Source.SourceID, sample: event.Cell.SampleSeq, hop: payload.Hop, event: event, payload: payload}, nil
}

func (r *traceRenderer) printRecord(record routeRecord) {
	prefix := ""
	if r.multiSource {
		prefix = record.sourceID + ": "
	}
	if r.created.Plan.Effective.Count > 1 && r.lastSamples[record.sourceID] != record.sample {
		r.printf("%sRound %d\n", prefix, record.sample)
		r.lastSamples[record.sourceID] = record.sample
	}
	if record.event.Outcome.Status == "timeout" {
		r.printf("%s%2d  *\n", prefix, record.hop)
		return
	}
	if record.event.Outcome.Status != "ok" {
		r.printf("%s%2d  !%s\n", prefix, record.hop, record.event.Outcome.Status)
		return
	}
	for index, reply := range record.payload.Replies {
		rttMS := 0.0
		if index < len(record.payload.RTTNS) {
			rttMS = float64(record.payload.RTTNS[index]) / 1e6
		} else {
			rttMS = float64(record.payload.RTTNS[0]) / 1e6
		}
		peer := reply.Peer
		if reply.RDNS != "" {
			peer = fmt.Sprintf("%s (%s)", reply.RDNS, reply.Peer)
		}
		r.printf("%s%2d  %s  %.3f ms\n", prefix, record.hop, peer, rttMS)
	}
}

func (r *traceRenderer) Handle(message task.StreamMessage) error {
	r.Start()
	if message.Event == nil {
		return fmt.Errorf("renderer received no event")
	}
	event := *message.Event
	if handled, err := r.handleTaskEvent(event); handled || err != nil {
		return err
	}
	record, err := routeRecordFromEvent(event)
	if err != nil {
		return err
	}
	r.printRecord(record)
	return r.writeErr
}

func (r *traceRenderer) Finish() error {
	return r.finishTask()
}

type mtrStats struct {
	peer, rdns string
	sent       int
	received   int
	last       float64
	total      float64
	best       float64
	worst      float64
}

type mtrKey struct {
	sourceID string
	hop      int
}

type mtrRenderer struct {
	renderBase
	stats       map[mtrKey]*mtrStats
	issues      []string
	interactive bool
	started     bool
	lastRedraw  time.Time
}

func newMTRRenderer(out io.Writer, created task.Task) *mtrRenderer {
	interactive := false
	if file, ok := out.(*os.File); ok {
		if info, err := file.Stat(); err == nil {
			interactive = info.Mode()&os.ModeCharDevice != 0
		}
	}
	return &mtrRenderer{renderBase: renderBase{created: created, out: out}, stats: make(map[mtrKey]*mtrStats), interactive: interactive}
}

func (r *mtrRenderer) Handle(message task.StreamMessage) error {
	if message.Event == nil {
		return fmt.Errorf("renderer received no event")
	}
	event := *message.Event
	if handled, err := r.handleTaskEvent(event); handled || err != nil {
		return err
	}
	record, err := routeRecordFromEvent(event)
	if err != nil {
		return err
	}
	if record.payload.Duplicate {
		return nil
	}
	if status := record.event.Outcome.Status; status != "ok" && status != "timeout" {
		message := status
		if record.event.Error != nil {
			message = record.event.Error.Message
		}
		r.issues = append(r.issues, fmt.Sprintf("%s: %s", record.sourceID, message))
		if r.interactive {
			r.redraw(false)
		}
		return r.writeErr
	}
	stats := r.stats[mtrKey{sourceID: record.sourceID, hop: record.hop}]
	if stats == nil {
		stats = &mtrStats{}
		r.stats[mtrKey{sourceID: record.sourceID, hop: record.hop}] = stats
	}
	stats.sent++
	if record.event.Outcome.Status == "ok" {
		rttMS := float64(record.payload.RTTNS[0]) / 1e6
		reply := record.payload.Replies[0]
		stats.peer, stats.rdns = reply.Peer, reply.RDNS
		stats.received++
		stats.last = rttMS
		stats.total += rttMS
		if stats.received == 1 || rttMS < stats.best {
			stats.best = rttMS
		}
		stats.worst = max(stats.worst, rttMS)
	}
	if r.interactive {
		r.redraw(false)
	}
	return r.writeErr
}

func (r *mtrRenderer) redraw(force bool) {
	if r.interactive && !force && time.Since(r.lastRedraw) < 50*time.Millisecond {
		return
	}
	var buffer bytes.Buffer
	for _, source := range r.created.Plan.Sources {
		fmt.Fprintf(&buffer, "HOST: %s  TARGET: %s\n", source.SourceID, r.created.Plan.Targets[0].Input)
		fmt.Fprintf(&buffer, "  Hop                         Loss%%   Snt    Last     Avg    Best    Wrst\n")
		hops := make([]int, 0)
		for key := range r.stats {
			if key.sourceID == source.SourceID {
				hops = append(hops, key.hop)
			}
		}
		sort.Ints(hops)
		for _, hop := range hops {
			stats := r.stats[mtrKey{sourceID: source.SourceID, hop: hop}]
			if stats == nil || stats.sent == 0 {
				continue
			}
			peer := stats.peer
			if peer == "" {
				peer = "*"
			}
			if stats.rdns != "" {
				peer = stats.rdns + " (" + stats.peer + ")"
			}
			loss := float64(stats.sent-stats.received) * 100 / float64(stats.sent)
			average, last, best := 0.0, 0.0, 0.0
			if stats.received > 0 {
				average, last, best = stats.total/float64(stats.received), stats.last, stats.best
			}
			fmt.Fprintf(&buffer, "%4d.|-- %-20s %6.1f%% %5d %7.3f %7.3f %7.3f %7.3f\n", hop, peer, loss, stats.sent, last, average, best, stats.worst)
		}
	}
	for _, issue := range r.issues {
		fmt.Fprintf(&buffer, "%s\n", issue)
	}
	if r.interactive {
		if r.started {
			r.printf("\x1b8\x1b[0J")
		} else {
			r.printf("\x1b7\x1b[?25l")
			r.started = true
		}
		r.lastRedraw = time.Now()
	}
	r.printf("%s", buffer.String())
}

func (r *mtrRenderer) restoreCursor() {
	if r.interactive && r.started {
		r.printf("\x1b[?25h")
		r.started = false
	}
}

func (r *mtrRenderer) Finish() error {
	r.redraw(true)
	r.restoreCursor()
	return r.finishTask()
}
