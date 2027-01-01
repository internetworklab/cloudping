package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSources           = 4
	maxTargets           = 4
	maxPingCount         = 5
	maxTracerouteCount   = 2
	maxIntervalMS        = 1000
	maxPacketTimeoutMS   = 1000
	maxTracerouteHops    = 30
	maxMeasurementEvents = 512
	maxMeasurementBytes  = 4 * 1024 * 1024
	measurementMaxWait   = 45 * time.Second
	cancellationDeadline = 5 * time.Second
)

type PingArgs struct {
	Destinations    []string `json:"destinations" jsonschema:"Up to four destinations. ICMP/UDP use hostnames or IP addresses without ports; TCP uses host:port or [IPv6]:port."`
	From            []string `json:"from,omitempty" jsonschema:"Source node names. Required when multiple sources are visible; at most four."`
	Count           int      `json:"count,omitempty" jsonschema:"Packets per destination, from 1 to 5. Defaults to 1."`
	IntervalMS      int      `json:"interval_ms,omitempty" jsonschema:"Packet interval in milliseconds, from 1 to 1000. Defaults to 1000."`
	PacketTimeoutMS int      `json:"pkt_timeout_ms,omitempty" jsonschema:"Per-packet timeout in milliseconds, from 1 to 1000. Defaults to 1000."`
	L4PacketType    string   `json:"l4_packet_type,omitempty" jsonschema:"Transport protocol: icmp, udp, or tcp. Defaults to icmp. TCP requires explicit destination ports and sources with ping and tcp capabilities."`
	PreferV4        bool     `json:"prefer-ipv4,omitempty" jsonschema:"Prefer IPv4 when resolving a hostname. Mutually exclusive with prefer-ipv6."`
	PreferV6        bool     `json:"prefer-ipv6,omitempty" jsonschema:"Prefer IPv6 when resolving a hostname. Mutually exclusive with prefer-ipv4."`
}

type TracerouteArgs struct {
	IP              string   `json:"ip" jsonschema:"Destination hostname or IP address to trace."`
	From            []string `json:"from,omitempty" jsonschema:"Source node names. Required when multiple sources are visible; at most four."`
	Count           int      `json:"count,omitempty" jsonschema:"Traceroute rounds, from 1 to 2. Defaults to 1."`
	IntervalMS      int      `json:"interval_ms,omitempty" jsonschema:"Packet interval in milliseconds, from 1 to 1000. Defaults to 1000."`
	PacketTimeoutMS int      `json:"pkt_timeout_ms,omitempty" jsonschema:"Per-packet timeout in milliseconds, from 1 to 1000. Defaults to 1000."`
	L4PacketType    string   `json:"l4_packet_type,omitempty" jsonschema:"Transport protocol: icmp or udp. Defaults to icmp."`
	FirstTTL        int      `json:"first_ttl,omitempty" jsonschema:"First TTL to probe. Defaults to 1."`
	MaxHops         int      `json:"max_hops,omitempty" jsonschema:"Maximum hops, from 1 to 30. Defaults to 30."`
	PreferV4        bool     `json:"prefer-ipv4,omitempty" jsonschema:"Prefer IPv4 when resolving a hostname. Mutually exclusive with prefer-ipv6."`
	PreferV6        bool     `json:"prefer-ipv6,omitempty" jsonschema:"Prefer IPv6 when resolving a hostname. Mutually exclusive with prefer-ipv4."`
}

type TaskArgs struct {
	TaskID         string `json:"task_id" jsonschema:"The durable Task identifier returned by ping, traceroute, or dns."`
	AfterStreamSeq int64  `json:"after_stream_seq,omitempty" jsonschema:"Exclusive committed event cursor for pagination. Defaults to 0."`
	Limit          int    `json:"limit,omitempty" jsonschema:"Maximum events in this page, from 1 to 512. Defaults to 512."`
}

// MeasurementResult preserves the v1 Task model instead of translating it back
// into the removed legacy PingEvent representation.
type MeasurementResult struct {
	Task          task.Task        `json:"task"`
	Events        []map[string]any `json:"events"`
	NextStreamSeq int64            `json:"next_stream_seq"`
	Terminal      bool             `json:"terminal"`
	HasMore       bool             `json:"has_more"`
	// NextAfterStreamSeq is the exclusive cursor for the next task-get page.
	NextAfterStreamSeq *int64 `json:"next_after_stream_seq,omitempty"`
}

// MeasurementError preserves the durable Task handle when a created
// measurement cannot be collected successfully.
type MeasurementError struct {
	TaskID string
	Err    error
}

func (e *MeasurementError) Error() string {
	return fmt.Sprintf("Task %s: %v", e.TaskID, e.Err)
}

func (e *MeasurementError) Unwrap() error { return e.Err }

type IPQueryArgs struct {
	IP              string   `json:"ip" jsonschema:"IPv4 or IPv6 address to query."`
	IPInfoProviders []string `json:"ipinfo_providers,omitempty" jsonschema:"Optional provider names from cloudping://ipinfo-providers. Uses all providers when omitted."`
}

type IPQueryResultEntry struct {
	Provider string `json:"provider"`
	IP       string `json:"ip"`
	Result   any    `json:"result,omitempty"`
	Error    string `json:"error,omitempty"`
}

type IPQueryResult struct {
	IP      string               `json:"ip"`
	Results []IPQueryResultEntry `json:"results"`
}

func (s *server) ping(ctx context.Context, _ *mcp.CallToolRequest, args PingArgs) (*mcp.CallToolResult, MeasurementResult, error) {
	if len(args.Destinations) == 0 || len(args.Destinations) > maxTargets {
		return nil, MeasurementResult{}, fmt.Errorf("destinations must contain 1 to %d targets", maxTargets)
	}
	count, err := boundedCount(args.Count, maxPingCount)
	if err != nil {
		return nil, MeasurementResult{}, err
	}
	spec, err := s.probeSpec(ctx, task.KindPing, args.From, args.Destinations, task.Spec{
		Count: count, L4PacketType: args.L4PacketType,
		IntervalMS: args.IntervalMS, PacketTimeoutMS: args.PacketTimeoutMS,
		PreferV4: args.PreferV4, PreferV6: args.PreferV6,
	})
	if err != nil {
		return nil, MeasurementResult{}, err
	}
	result, err := s.runMeasurement(ctx, task.KindPing, spec)
	return nil, result, err
}

func (s *server) traceroute(ctx context.Context, _ *mcp.CallToolRequest, args TracerouteArgs) (*mcp.CallToolResult, MeasurementResult, error) {
	if strings.TrimSpace(args.IP) == "" {
		return nil, MeasurementResult{}, fmt.Errorf("ip is required")
	}
	count, err := boundedCount(args.Count, maxTracerouteCount)
	if err != nil {
		return nil, MeasurementResult{}, err
	}
	firstTTL, maxHops := args.FirstTTL, args.MaxHops
	if firstTTL == 0 {
		firstTTL = 1
	}
	if maxHops == 0 {
		maxHops = maxTracerouteHops
	}
	if firstTTL < 1 || firstTTL > maxTracerouteHops || maxHops < firstTTL || maxHops > maxTracerouteHops {
		return nil, MeasurementResult{}, fmt.Errorf("first_ttl and max_hops must satisfy 1 <= first_ttl <= max_hops <= %d", maxTracerouteHops)
	}
	spec, err := s.probeSpec(ctx, task.KindTraceroute, args.From, []string{args.IP}, task.Spec{
		Count: count, L4PacketType: args.L4PacketType,
		IntervalMS: args.IntervalMS, PacketTimeoutMS: args.PacketTimeoutMS,
		FirstTTL: firstTTL, MaxHops: maxHops, PreferV4: args.PreferV4, PreferV6: args.PreferV6,
	})
	if err != nil {
		return nil, MeasurementResult{}, err
	}
	result, err := s.runMeasurement(ctx, task.KindTraceroute, spec)
	return nil, result, err
}

func (s *server) taskGet(ctx context.Context, _ *mcp.CallToolRequest, args TaskArgs) (*mcp.CallToolResult, MeasurementResult, error) {
	result, err := s.readMeasurement(ctx, args.TaskID, args.AfterStreamSeq, args.Limit)
	return nil, result, err
}

func (s *server) taskCancel(ctx context.Context, _ *mcp.CallToolRequest, args TaskArgs) (*mcp.CallToolResult, MeasurementResult, error) {
	if strings.TrimSpace(args.TaskID) == "" {
		return nil, MeasurementResult{}, fmt.Errorf("task_id is required")
	}
	if _, err := s.tasks.CancelTask(ctx, args.TaskID); err != nil {
		return nil, MeasurementResult{}, err
	}
	result, err := s.readMeasurement(ctx, args.TaskID, 0, maxMeasurementEvents)
	return nil, result, err
}

func (s *server) ipQuery(ctx context.Context, _ *mcp.CallToolRequest, args IPQueryArgs) (*mcp.CallToolResult, IPQueryResult, error) {
	if _, err := taskapi.OwnerFromContext(ctx); err != nil {
		return nil, IPQueryResult{}, err
	}
	ip, err := netip.ParseAddr(args.IP)
	if err != nil {
		return nil, IPQueryResult{}, fmt.Errorf("invalid IP address: %w", err)
	}
	providers, err := s.providerNames(args.IPInfoProviders)
	if err != nil {
		return nil, IPQueryResult{}, err
	}
	result := IPQueryResult{IP: ip.String(), Results: make([]IPQueryResultEntry, 0, len(providers))}
	for _, name := range providers {
		entry := IPQueryResultEntry{Provider: name, IP: result.IP}
		adapter, err := s.ipinfo.GetAdapter(name)
		if err != nil {
			entry.Error = err.Error()
			result.Results = append(result.Results, entry)
			continue
		}
		if adapter == nil {
			entry.Error = "IPInfo provider is unavailable"
			result.Results = append(result.Results, entry)
			continue
		}
		info, err := adapter.GetIPInfo(ctx, result.IP)
		if err != nil {
			entry.Error = err.Error()
		} else {
			entry.Result = info
		}
		result.Results = append(result.Results, entry)
	}
	return nil, result, nil
}

func (s *server) providerNames(requested []string) ([]string, error) {
	registered := s.ipinfo.GetRegisteredAdapterNames()
	slices.Sort(registered)
	if len(requested) == 0 {
		if len(registered) == 0 {
			return nil, fmt.Errorf("no IPInfo providers are available")
		}
		return registered, nil
	}
	available := make(map[string]struct{}, len(registered))
	for _, name := range registered {
		available[name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(requested))
	providers := make([]string, 0, len(requested))
	for _, name := range requested {
		name = strings.TrimSpace(name)
		if _, ok := available[name]; !ok {
			return nil, fmt.Errorf("unknown IPInfo provider %q", name)
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		providers = append(providers, name)
	}
	slices.Sort(providers)
	return providers, nil
}

func boundedCount(value, maximum int) (int, error) {
	if value == 0 {
		return 1, nil
	}
	if value < 1 || value > maximum {
		return 0, fmt.Errorf("count must be between 1 and %d", maximum)
	}
	return value, nil
}

func boundedMilliseconds(value, maximum int, field string) (int, error) {
	if value == 0 {
		return 1000, nil
	}
	if value < 1 || value > maxIntervalMS {
		return 0, fmt.Errorf("%s must be between 1 and %d", field, maximum)
	}
	return value, nil
}

func (s *server) probeSpec(ctx context.Context, kind task.Kind, from, targets []string, spec task.Spec) (task.Spec, error) {
	if spec.L4PacketType == "" {
		spec.L4PacketType = "icmp"
	}
	switch spec.L4PacketType {
	case "icmp", "udp":
	case "tcp":
		if kind != task.KindPing {
			return task.Spec{}, fmt.Errorf("l4_packet_type must be icmp or udp for traceroute")
		}
	default:
		if kind == task.KindPing {
			return task.Spec{}, fmt.Errorf("l4_packet_type must be icmp, udp, or tcp")
		}
		return task.Spec{}, fmt.Errorf("l4_packet_type must be icmp or udp")
	}
	if spec.PreferV4 && spec.PreferV6 {
		return task.Spec{}, fmt.Errorf("prefer-ipv4 and prefer-ipv6 are mutually exclusive")
	}
	sources, err := s.selectSources(ctx, from, spec.L4PacketType)
	if err != nil {
		return task.Spec{}, err
	}
	if spec.IntervalMS, err = boundedMilliseconds(spec.IntervalMS, maxIntervalMS, "interval_ms"); err != nil {
		return task.Spec{}, err
	}
	if spec.PacketTimeoutMS, err = boundedMilliseconds(spec.PacketTimeoutMS, maxPacketTimeoutMS, "pkt_timeout_ms"); err != nil {
		return task.Spec{}, err
	}
	spec.Sources = sources
	spec.Targets = make([]task.TargetSpec, 0, len(targets))
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		target = strings.TrimSpace(target)
		if target == "" {
			return task.Spec{}, fmt.Errorf("targets cannot be empty")
		}
		if err := validatePingDestination(target, spec.L4PacketType); err != nil {
			return task.Spec{}, err
		}
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		spec.Targets = append(spec.Targets, task.TargetSpec{Kind: "host", Input: target})
	}
	if len(spec.Targets) == 0 || len(spec.Targets) > maxTargets || len(spec.Sources)*len(spec.Targets) > maxSources*maxTargets {
		return task.Spec{}, fmt.Errorf("Task plan exceeds %d cells", maxSources*maxTargets)
	}
	return spec, nil
}

func validatePingDestination(target, protocol string) error {
	if protocol != "tcp" {
		if _, _, err := net.SplitHostPort(target); err == nil {
			return fmt.Errorf("destination %q must not include a port unless l4_packet_type is tcp", target)
		}
		return nil
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" || host != strings.TrimSpace(host) {
		return fmt.Errorf("TCP destination %q must use host:port or [IPv6]:port", target)
	}
	if strings.HasPrefix(target, "[") {
		address, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !address.Is6() {
			return fmt.Errorf("TCP destination %q must use host:port or [IPv6]:port", target)
		}
	}
	if _, _, err := task.CanonicalTarget(task.TargetSpec{Kind: "host", Input: host}); err != nil {
		return fmt.Errorf("invalid TCP destination %q: %w", target, err)
	}
	if port == "" || strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return fmt.Errorf("TCP destination %q port must be an integer from 1 to 65535", target)
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return fmt.Errorf("TCP destination %q port must be an integer from 1 to 65535", target)
	}
	return nil
}

func (s *server) selectSources(ctx context.Context, requested []string, protocol string) ([]task.SourceSpec, error) {
	page, err := s.tasks.ListSources(ctx)
	if err != nil {
		return nil, err
	}
	requiredCapabilities := []string{"ping"}
	if protocol == string(task.KindDNS) {
		requiredCapabilities = []string{string(task.KindDNS)}
	} else if protocol != "icmp" {
		requiredCapabilities = append(requiredCapabilities, protocol)
	}
	available := make(map[string]struct{}, len(page.Items))
	for _, info := range page.Items {
		capable := true
		for _, capability := range requiredCapabilities {
			if !slices.Contains(info.Capabilities, capability) {
				capable = false
				break
			}
		}
		if !capable {
			continue
		}
		available[info.NodeName] = struct{}{}
	}
	if len(requested) == 0 {
		switch len(available) {
		case 0:
			return nil, fmt.Errorf("no sources with the required capabilities are available")
		case 1:
			for name := range available {
				return []task.SourceSpec{{NodeName: name}}, nil
			}
		default:
			return nil, fmt.Errorf("from is required when multiple sources are available")
		}
	}
	if len(requested) > maxSources {
		return nil, fmt.Errorf("at most %d sources are allowed", maxSources)
	}
	seen := make(map[string]struct{}, len(requested))
	sources := make([]task.SourceSpec, 0, len(requested))
	for _, name := range requested {
		name = strings.TrimSpace(name)
		if _, ok := available[name]; !ok {
			return nil, fmt.Errorf("source %q is unavailable or lacks the capabilities required for %s", name, protocol)
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		sources = append(sources, task.SourceSpec{NodeName: name})
	}
	slices.SortFunc(sources, func(a, b task.SourceSpec) int { return strings.Compare(a.NodeName, b.NodeName) })
	return sources, nil
}

func (s *server) runMeasurement(ctx context.Context, kind task.Kind, spec task.Spec) (result MeasurementResult, err error) {
	runCtx, cancel := context.WithTimeout(ctx, measurementMaxWait)
	defer cancel()
	created, err := s.tasks.CreateTask(runCtx, taskapi.CreateTaskRequest{
		Kind: kind, Spec: spec, Client: &task.Client{Name: "mcp"},
	}, uuid.NewString())
	if err != nil {
		return MeasurementResult{}, err
	}
	result = MeasurementResult{Task: created.Task, Events: []map[string]any{}, NextStreamSeq: created.Task.LastEventSeq + 1}
	completed := false
	defer func() {
		if !completed {
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancellationDeadline)
			defer cancel()
			if _, cancelErr := s.tasks.CancelTask(cancelCtx, created.Task.TaskID); cancelErr != nil {
				err = errors.Join(err, fmt.Errorf("cancel Task %s: %w", created.Task.TaskID, cancelErr))
			}
		}
		if err != nil {
			err = &MeasurementError{TaskID: created.Task.TaskID, Err: err}
		}
	}()

	events := []task.TaskEvent{}
	payloadBytes := 0
	streamErr := s.tasks.StreamEvents(runCtx, created.Task.TaskID, "", 0, true, func(message task.StreamMessage) error {
		switch message.MessageType {
		case "event.v1":
			if message.Event != nil {
				if len(events) >= maxMeasurementEvents {
					return fmt.Errorf("Task event count exceeds %d", maxMeasurementEvents)
				}
				payloadBytes += len(message.Event.Payload)
				if payloadBytes > maxMeasurementBytes {
					return fmt.Errorf("Task event payload exceeds %d bytes", maxMeasurementBytes)
				}
				events = append(events, *message.Event)
			}
		case "stream.error.v1":
			return fmt.Errorf("Task event subscription failed: %s", message.Code)
		}
		return nil
	})
	if streamErr != nil {
		err = errors.Join(err, streamErr)
	}
	finalCtx, finalCancel := context.WithTimeout(context.WithoutCancel(runCtx), cancellationDeadline)
	defer finalCancel()
	final, getErr := s.tasks.GetTask(finalCtx, created.Task.TaskID)
	if getErr != nil {
		err = errors.Join(err, getErr)
	} else {
		result.Task = final
		result.Terminal = final.Status.Terminal()
		result.NextStreamSeq = final.LastEventSeq + 1
	}
	objects, objectErr := eventObjects(events)
	if objectErr != nil {
		err = errors.Join(err, objectErr)
	} else {
		result.Events = objects
		if len(events) > 0 && events[len(events)-1].StreamSeq >= result.NextStreamSeq {
			result.NextStreamSeq = events[len(events)-1].StreamSeq + 1
		}
	}
	if err == nil && !result.Terminal {
		if runCtx.Err() != nil {
			err = runCtx.Err()
		} else {
			err = fmt.Errorf("Task event stream ended before a terminal state")
		}
	}
	completed = err == nil
	return result, err
}

func (s *server) readMeasurement(ctx context.Context, taskID string, after int64, limit int) (MeasurementResult, error) {
	if strings.TrimSpace(taskID) == "" {
		return MeasurementResult{}, fmt.Errorf("task_id is required")
	}
	created, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return MeasurementResult{}, &MeasurementError{TaskID: taskID, Err: err}
	}
	result := MeasurementResult{Task: created, Events: []map[string]any{}, NextStreamSeq: created.LastEventSeq + 1, Terminal: created.Status.Terminal()}
	if limit == 0 {
		limit = maxMeasurementEvents
	}
	if limit < 1 || limit > maxMeasurementEvents {
		return result, &MeasurementError{TaskID: taskID, Err: fmt.Errorf("limit must be between 1 and %d", maxMeasurementEvents)}
	}
	page, err := s.tasks.ReadEventPage(ctx, taskID, after, created.LastEventSeq, limit)
	if err != nil {
		return result, &MeasurementError{TaskID: taskID, Err: err}
	}
	objects, err := eventObjects(page.Items)
	if err != nil {
		return result, &MeasurementError{TaskID: taskID, Err: err}
	}
	result.Events = objects
	result.HasMore = page.Page.HasMore
	if page.Page.HasMore {
		cursor := page.Page.NextAfterStreamSeq
		result.NextAfterStreamSeq = &cursor
	}
	return result, nil
}

// eventObjects keeps the exact v1 event JSON while presenting the SDK with an
// object schema. A raw json.RawMessage is otherwise inferred as an array.
func eventObjects(events []task.TaskEvent) ([]map[string]any, error) {
	objects := make([]map[string]any, 0, len(events))
	totalBytes := 0
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return nil, fmt.Errorf("marshal Task event: %w", err)
		}
		totalBytes += len(data)
		if totalBytes > maxMeasurementBytes {
			return nil, fmt.Errorf("Task event result exceeds %d bytes", maxMeasurementBytes)
		}
		var object map[string]any
		if err := json.Unmarshal(data, &object); err != nil {
			return nil, fmt.Errorf("decode Task event object: %w", err)
		}
		objects = append(objects, object)
	}
	return objects, nil
}
