package task

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	SchemaVersion          = "1.0"
	DataChannelLabel       = "cloudping.task-events.v1"
	MaxStreamMessageBytes  = 64 * 1024
	DefaultEventPageLimit  = 200
	MaxEventPageLimit      = 1000
	MaxTaskCells           = 256
	DefaultMaxEventPayload = 48 * 1024
)

type Kind string

const (
	KindPing       Kind = "ping"
	KindTraceroute Kind = "traceroute"
	KindDNS        Kind = "dns"
	KindHTTP       Kind = "http"
)

type DesiredState string

const (
	DesiredRunning   DesiredState = "running"
	DesiredPaused    DesiredState = "paused"
	DesiredCancelled DesiredState = "cancelled"
)

type Status string

const (
	StatusPending    Status = "pending"
	StatusRunning    Status = "running"
	StatusPausing    Status = "pausing"
	StatusPaused     Status = "paused"
	StatusCancelling Status = "cancelling"
	StatusCancelled  Status = "cancelled"
	StatusCompleted  Status = "completed"
	StatusFailed     Status = "failed"
)

type DeletionState string

const (
	DeletionActive   DeletionState = "active"
	DeletionDeleting DeletionState = "deleting"
)

type Owner struct {
	OwnerID string `json:"owner_id" bson:"owner_id"`
	Subject string `json:"subject" bson:"subject"`
}

type Client struct {
	Name string `json:"name" bson:"name"`
}

type SourceSpec struct {
	NodeName string `json:"node_name" bson:"node_name"`
}

type TargetSpec struct {
	Kind  string `json:"kind" bson:"kind"`
	Input string `json:"input" bson:"input"`
}

type Spec struct {
	Sources         []SourceSpec `json:"sources" bson:"sources"`
	Targets         []TargetSpec `json:"targets" bson:"targets"`
	DNS             *DNSSpec     `json:"dns,omitempty" bson:"dns,omitempty"`
	L4PacketType    string       `json:"l4_packet_type,omitempty" bson:"l4_packet_type,omitempty"`
	Count           int          `json:"count,omitempty" bson:"count,omitempty"`
	IntervalMS      int          `json:"interval_ms,omitempty" bson:"interval_ms,omitempty"`
	PacketTimeoutMS int          `json:"pkt_timeout_ms,omitempty" bson:"pkt_timeout_ms,omitempty"`
	FirstTTL        int          `json:"first_ttl,omitempty" bson:"first_ttl,omitempty"`
	MaxHops         int          `json:"max_hops,omitempty" bson:"max_hops,omitempty"`
	PreferV4        bool         `json:"prefer_v4,omitempty" bson:"prefer_v4,omitempty"`
	PreferV6        bool         `json:"prefer_v6,omitempty" bson:"prefer_v6,omitempty"`
}

type Source struct {
	SourceID        string `json:"source_id" bson:"source_id"`
	NodeName        string `json:"node_name" bson:"node_name"`
	AgentInstanceID string `json:"agent_instance_id,omitempty" bson:"agent_instance_id,omitempty"`
}

type Target struct {
	TargetID           string     `json:"target_id" bson:"target_id"`
	Kind               string     `json:"kind" bson:"kind"`
	Input              string     `json:"input" bson:"input"`
	CanonicalTargetKey string     `json:"canonical_target_key" bson:"canonical_target_key"`
	DNS                *DNSTarget `json:"dns,omitempty" bson:"dns,omitempty"`
}

type Cell struct {
	CellKey  string `json:"cell_key" bson:"cell_key"`
	SourceID string `json:"source_id" bson:"source_id"`
	TargetID string `json:"target_id" bson:"target_id"`
}

type Effective struct {
	L4PacketType    string `json:"l4_packet_type,omitempty" bson:"l4_packet_type,omitempty"`
	Count           int    `json:"count" bson:"count"`
	IntervalMS      int    `json:"interval_ms" bson:"interval_ms"`
	PacketTimeoutMS int    `json:"pkt_timeout_ms" bson:"pkt_timeout_ms"`
	FirstTTL        int    `json:"first_ttl,omitempty" bson:"first_ttl,omitempty"`
	MaxHops         int    `json:"max_hops,omitempty" bson:"max_hops,omitempty"`
}

type Plan struct {
	Sources   []Source  `json:"sources" bson:"sources"`
	Targets   []Target  `json:"targets" bson:"targets"`
	Cells     []Cell    `json:"cells" bson:"cells"`
	Effective Effective `json:"effective" bson:"effective"`
}

type Lease struct {
	ControllerID string    `json:"controller_id" bson:"controller_id"`
	ExpiresAt    time.Time `json:"expires_at" bson:"expires_at"`
}

type Task struct {
	SchemaVersion string        `json:"schema_version" bson:"schema_version"`
	TaskID        string        `json:"task_id" bson:"_id"`
	Owner         Owner         `json:"owner" bson:"owner"`
	Kind          Kind          `json:"kind" bson:"kind"`
	Spec          Spec          `json:"spec" bson:"spec"`
	Plan          Plan          `json:"plan" bson:"plan"`
	DesiredState  DesiredState  `json:"desired_state" bson:"desired_state"`
	Status        Status        `json:"status" bson:"status"`
	StatusReason  *Error        `json:"status_reason,omitempty" bson:"status_reason,omitempty"`
	Generation    int64         `json:"generation" bson:"generation"`
	Lease         *Lease        `json:"lease,omitempty" bson:"lease,omitempty"`
	Revision      int64         `json:"revision" bson:"revision"`
	LastEventSeq  int64         `json:"last_event_seq" bson:"last_event_seq"`
	LastEventAt   *time.Time    `json:"last_event_at,omitempty" bson:"last_event_at,omitempty"`
	CreatedAt     time.Time     `json:"created_at" bson:"created_at"`
	UpdatedAt     time.Time     `json:"updated_at" bson:"updated_at"`
	StartedAt     *time.Time    `json:"started_at,omitempty" bson:"started_at,omitempty"`
	FinishedAt    *time.Time    `json:"finished_at,omitempty" bson:"finished_at,omitempty"`
	DeletedAt     *time.Time    `json:"deleted_at,omitempty" bson:"deleted_at,omitempty"`
	DeletionState DeletionState `json:"deletion_state" bson:"deletion_state"`
	Client        *Client       `json:"client,omitempty" bson:"client,omitempty"`
}

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

func NewTask(id string, owner Owner, kind Kind, spec Spec, client *Client, now time.Time) (Task, error) {
	if strings.TrimSpace(id) == "" {
		return Task{}, invalid("task_id", "is required")
	}
	if strings.TrimSpace(owner.OwnerID) == "" || strings.TrimSpace(owner.Subject) == "" {
		return Task{}, invalid("owner", "stable owner_id and subject are required")
	}
	switch kind {
	case KindPing, KindTraceroute, KindDNS, KindHTTP:
	default:
		return Task{}, invalid("kind", "unsupported task kind")
	}
	if kind == KindDNS {
		var err error
		spec, err = normalizeDNSSpec(spec)
		if err != nil {
			return Task{}, err
		}
	} else if spec.DNS != nil {
		return Task{}, invalid("spec.dns", "is only valid for DNS tasks")
	}
	if len(spec.Sources) == 0 {
		return Task{}, invalid("spec.sources", "at least one source is required")
	}
	if len(spec.Targets) == 0 {
		return Task{}, invalid("spec.targets", "at least one target is required")
	}
	if len(spec.Sources) > MaxTaskCells || (kind != KindDNS && (len(spec.Targets) > MaxTaskCells || len(spec.Sources)*len(spec.Targets) > MaxTaskCells)) {
		return Task{}, invalid("spec", fmt.Sprintf("plan exceeds %d cells", MaxTaskCells))
	}
	l4PacketType := spec.L4PacketType
	if l4PacketType == "" {
		l4PacketType = "icmp"
	}
	if kind == KindPing {
		if !oneOf(l4PacketType, "icmp", "udp", "tcp") {
			return Task{}, invalid("spec.l4_packet_type", "must be icmp, udp or tcp")
		}
	} else if kind == KindTraceroute && !oneOf(l4PacketType, "icmp", "udp") {
		return Task{}, invalid("spec.l4_packet_type", "traceroute supports icmp or udp, not tcp")
	}
	tcpPing := kind == KindPing && l4PacketType == "tcp"

	plan := Plan{Sources: make([]Source, 0, len(spec.Sources)), Targets: make([]Target, 0, len(spec.Targets))}
	seenSources := make(map[string]struct{}, len(spec.Sources))
	for i, input := range spec.Sources {
		name := strings.TrimSpace(input.NodeName)
		if name == "" || len(name) > 255 {
			return Task{}, invalid(fmt.Sprintf("spec.sources[%d].node_name", i), "must contain 1 to 255 characters")
		}
		if _, ok := seenSources[name]; ok {
			return Task{}, invalid(fmt.Sprintf("spec.sources[%d].node_name", i), "duplicate source")
		}
		seenSources[name] = struct{}{}
		plan.Sources = append(plan.Sources, Source{SourceID: name, NodeName: name})
	}

	if kind == KindDNS {
		expanded, err := expandDNSTargets(spec, len(plan.Sources))
		if err != nil {
			return Task{}, err
		}
		plan.Targets = expanded
	}
	seenTargets := make(map[string]struct{}, len(spec.Targets))
	for i, input := range spec.Targets {
		if kind == KindDNS {
			break
		}
		var canonical, normalizedInput string
		var err error
		if tcpPing {
			if !strings.EqualFold(strings.TrimSpace(input.Kind), "host") {
				return Task{}, invalid(fmt.Sprintf("spec.targets[%d].kind", i), "TCP Ping targets must have kind host")
			}
			canonical, normalizedInput, err = canonicalTCPTarget(input)
			input.Kind = "host"
		} else {
			if (kind == KindPing || kind == KindTraceroute) && strings.EqualFold(strings.TrimSpace(input.Kind), "host") && hasExplicitPort(strings.TrimSpace(input.Input)) {
				return Task{}, invalid(fmt.Sprintf("spec.targets[%d].input", i), "port targets are only valid for Ping with l4_packet_type=tcp")
			}
			canonical, normalizedInput, err = CanonicalTarget(input)
		}
		if err != nil {
			return Task{}, invalid(fmt.Sprintf("spec.targets[%d]", i), err.Error())
		}
		if _, ok := seenTargets[canonical]; ok {
			continue
		}
		seenTargets[canonical] = struct{}{}
		plan.Targets = append(plan.Targets, Target{
			TargetID: fmt.Sprintf("T%06d", len(plan.Targets)+1), Kind: input.Kind,
			Input: normalizedInput, CanonicalTargetKey: canonical,
		})
	}
	if len(plan.Targets) == 0 {
		return Task{}, invalid("spec.targets", "at least one distinct target is required")
	}
	for _, source := range plan.Sources {
		for _, target := range plan.Targets {
			plan.Cells = append(plan.Cells, Cell{CellKey: MakeCellKey(source.SourceID, target.TargetID), SourceID: source.SourceID, TargetID: target.TargetID})
		}
	}

	effective := Effective{L4PacketType: spec.L4PacketType, Count: spec.Count, IntervalMS: spec.IntervalMS, PacketTimeoutMS: spec.PacketTimeoutMS, FirstTTL: spec.FirstTTL, MaxHops: spec.MaxHops}
	if kind == KindTraceroute {
		if effective.FirstTTL == 0 {
			effective.FirstTTL = 1
		}
		if effective.MaxHops == 0 {
			effective.MaxHops = 30
		}
		if effective.FirstTTL < 1 || effective.FirstTTL > 255 {
			return Task{}, invalid("spec.first_ttl", "must be between 1 and 255")
		}
		if effective.MaxHops < 1 || effective.MaxHops > 255 || effective.MaxHops < effective.FirstTTL {
			return Task{}, invalid("spec.max_hops", "must be between first_ttl and 255")
		}
	} else if effective.FirstTTL != 0 || effective.MaxHops != 0 {
		return Task{}, invalid("spec", "first_ttl and max_hops are only valid for traceroute tasks")
	}
	if effective.Count == 0 {
		effective.Count = 1
	}
	if effective.IntervalMS == 0 {
		effective.IntervalMS = 1000
	}
	if effective.PacketTimeoutMS == 0 {
		effective.PacketTimeoutMS = 3000
	}
	continuous := (kind == KindPing || kind == KindTraceroute) && effective.Count == -1
	if (!continuous && effective.Count < 1) || effective.Count > 1000 {
		return Task{}, invalid("spec.count", "must be between 1 and 1000, or -1 for continuous ping/traceroute")
	}
	if effective.IntervalMS < 1 || effective.IntervalMS > 3600000 {
		return Task{}, invalid("spec.interval_ms", "must be between 1 and 3600000")
	}
	if kind == KindDNS && (effective.PacketTimeoutMS < MinDNSPacketTimeoutMS || effective.PacketTimeoutMS > MaxDNSPacketTimeoutMS) {
		return Task{}, invalid("spec.pkt_timeout_ms", "must be between 10 and 10000 for DNS tasks")
	}
	if effective.PacketTimeoutMS < 1 || effective.PacketTimeoutMS > 600000 {
		return Task{}, invalid("spec.pkt_timeout_ms", "must be between 1 and 600000")
	}
	plan.Effective = effective
	now = now.UTC()
	return Task{
		SchemaVersion: SchemaVersion, TaskID: id, Owner: owner, Kind: kind, Spec: spec, Plan: plan,
		DesiredState: DesiredRunning, Status: StatusPending, Generation: 1, Revision: 1,
		CreatedAt: now, UpdatedAt: now, DeletionState: DeletionActive, Client: client,
	}, nil
}

func CanonicalTarget(target TargetSpec) (canonical string, normalizedInput string, err error) {
	kind := strings.ToLower(strings.TrimSpace(target.Kind))
	input := strings.TrimSpace(target.Input)
	if input == "" || len(input) > 2048 {
		return "", "", fmt.Errorf("target input must contain 1 to 2048 characters")
	}
	switch kind {
	case "host":
		if addr, parseErr := netip.ParseAddr(input); parseErr == nil {
			addr = addr.Unmap()
			return "host:ip:" + addr.String(), addr.String(), nil
		}
		name := strings.ToLower(strings.TrimSuffix(input, "."))
		if !validHostname(name) {
			return "", "", fmt.Errorf("target is neither a valid IP address nor hostname")
		}
		return "host:name:" + name, name, nil
	case "http":
		u, parseErr := url.Parse(input)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return "", "", fmt.Errorf("HTTP target must be an absolute http(s) URL without userinfo")
		}
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Fragment = ""
		normalized := u.String()
		return "http:url:" + normalized, normalized, nil
	case "dns":
		name := strings.ToLower(strings.TrimSuffix(input, "."))
		if !validHostname(name) {
			return "", "", fmt.Errorf("DNS target must be a valid hostname")
		}
		return "dns:name:" + name, name, nil
	default:
		return "", "", fmt.Errorf("unsupported target kind %q", target.Kind)
	}
}

func hasExplicitPort(input string) bool {
	_, port, err := net.SplitHostPort(input)
	if err != nil {
		return false
	}
	if port == "" {
		return true
	}
	for _, digit := range port {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func canonicalTCPTarget(target TargetSpec) (canonical string, normalizedInput string, err error) {
	input := strings.TrimSpace(target.Input)
	if input == "" || len(input) > 2048 {
		return "", "", fmt.Errorf("target input must contain 1 to 2048 characters")
	}
	host, portText, splitErr := net.SplitHostPort(input)
	if splitErr != nil {
		return "", "", fmt.Errorf("TCP target must use host:port or [IPv6]:port")
	}
	if strings.HasPrefix(input, "[") {
		addr, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !addr.Is6() {
			return "", "", fmt.Errorf("brackets are only valid around a TCP target IPv6 address")
		}
	}
	if portText == "" {
		return "", "", fmt.Errorf("TCP target port is required")
	}
	for _, digit := range portText {
		if digit < '0' || digit > '9' {
			return "", "", fmt.Errorf("TCP target port must be a decimal integer between 1 and 65535")
		}
	}
	port, parseErr := strconv.ParseUint(portText, 10, 16)
	if parseErr != nil || port == 0 {
		return "", "", fmt.Errorf("TCP target port must be between 1 and 65535")
	}
	normalizedPort := strconv.FormatUint(port, 10)
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		addr = addr.Unmap()
		normalized := net.JoinHostPort(addr.String(), normalizedPort)
		return "host:ip:" + normalized, normalized, nil
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if !validHostname(name) {
		return "", "", fmt.Errorf("TCP target host is neither a valid IP address nor hostname")
	}
	normalized := net.JoinHostPort(name, normalizedPort)
	return "host:name:" + normalized, normalized, nil
}

func validHostname(name string) bool {
	if len(name) == 0 || len(name) > 253 || strings.ContainsAny(name, "/:@[]") {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				return false
			}
		}
	}
	return true
}

func MakeCellKey(sourceID, targetID string) string {
	return encodeURIComponent(sourceID) + "/" + targetID
}

func encodeURIComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, r := range []byte(value) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-_.!~*'()", rune(r)) {
			b.WriteByte(r)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[r>>4])
			b.WriteByte(hex[r&15])
		}
	}
	return b.String()
}

func EventID(taskID string, streamSeq int64) string {
	return taskID + ":" + strconv.FormatInt(streamSeq, 10)
}

func OperationID(taskID, cellKey string, sampleSeq int64) string {
	return taskID + ":" + cellKey + ":" + strconv.FormatInt(sampleSeq, 10)
}

func (s Status) Terminal() bool {
	return s == StatusCancelled || s == StatusCompleted || s == StatusFailed
}

var allowedTransitions = map[Status]map[Status]bool{
	StatusPending:    {StatusRunning: true, StatusPausing: true, StatusCancelling: true, StatusFailed: true},
	StatusRunning:    {StatusPausing: true, StatusCancelling: true, StatusCompleted: true, StatusFailed: true},
	StatusPausing:    {StatusPaused: true, StatusPending: true, StatusCancelling: true, StatusCompleted: true, StatusFailed: true},
	StatusPaused:     {StatusPending: true, StatusCancelled: true},
	StatusCancelling: {StatusCancelled: true, StatusFailed: true},
}

func (t *Task) Transition(to Status, reason *Error, now time.Time) error {
	if t.Status == to {
		return nil
	}
	if !allowedTransitions[t.Status][to] {
		return fmt.Errorf("%w: cannot transition task from %s to %s", ErrConflict, t.Status, to)
	}
	from := t.Status
	t.Status = to
	t.StatusReason = reason
	t.Revision++
	t.UpdatedAt = now.UTC()
	if to == StatusRunning && from == StatusPending && t.StartedAt == nil {
		n := now.UTC()
		t.StartedAt = &n
	}
	if to.Terminal() {
		n := now.UTC()
		t.FinishedAt = &n
	}
	return nil
}

func (t *Task) ApplyDesiredState(desired DesiredState, now time.Time) error {
	if t.DeletionState != DeletionActive {
		return ErrGone
	}
	now = now.UTC()
	switch desired {
	case DesiredRunning:
		if t.Status.Terminal() {
			return fmt.Errorf("%w: terminal task cannot resume", ErrConflict)
		}
		if t.Status == StatusPaused {
			t.Generation++
			if err := t.Transition(StatusPending, nil, now); err != nil {
				return err
			}
		}
	case DesiredPaused:
		if t.Status.Terminal() {
			return fmt.Errorf("%w: terminal task cannot pause", ErrConflict)
		}
		if t.Status == StatusRunning || t.Status == StatusPending {
			if err := t.Transition(StatusPausing, nil, now); err != nil {
				return err
			}
		}
	case DesiredCancelled:
		if t.Status == StatusCompleted || t.Status == StatusFailed {
			return fmt.Errorf("%w: completed or failed task cannot cancel", ErrConflict)
		}
		if t.Status == StatusPaused {
			if err := t.Transition(StatusCancelled, nil, now); err != nil {
				return err
			}
		} else if t.Status != StatusCancelled {
			if err := t.Transition(StatusCancelling, nil, now); err != nil {
				return err
			}
		}
	default:
		return invalid("desired_state", "must be running, paused or cancelled")
	}
	t.DesiredState = desired
	t.UpdatedAt = now
	return nil
}

type Error struct {
	Code          string         `json:"code" bson:"code"`
	Message       string         `json:"message" bson:"message"`
	Source        string         `json:"source" bson:"source"`
	Attribution   string         `json:"attribution" bson:"attribution"`
	Confidence    string         `json:"confidence" bson:"confidence"`
	Stage         string         `json:"stage" bson:"stage"`
	Scope         string         `json:"scope" bson:"scope"`
	Terminal      bool           `json:"terminal" bson:"terminal"`
	RetryHint     string         `json:"retry_hint" bson:"retry_hint"`
	Details       map[string]any `json:"details,omitempty" bson:"details,omitempty"`
	LegacyMessage *string        `json:"legacy_message,omitempty" bson:"legacy_message,omitempty"`
}

func (e Error) Validate() error {
	if e.Code == "" || e.Message == "" {
		return invalid("error", "code and message are required")
	}
	if !oneOf(e.Source, "hub", "agent", "target_response", "intermediate_response", "external_dependency", "requester", "unknown") {
		return invalid("error.source", "invalid value")
	}
	if !oneOf(e.Attribution, "requester", "platform", "target", "network_path", "external_dependency", "unknown") {
		return invalid("error.attribution", "invalid value")
	}
	if !oneOf(e.Confidence, "confirmed", "inferred", "unattributed") {
		return invalid("error.confidence", "invalid value")
	}
	if e.Attribution == "unknown" && e.Confidence != "unattributed" {
		return invalid("error.confidence", "unknown attribution requires unattributed confidence")
	}
	if !oneOf(e.Stage, "validation", "scheduling", "lease", "hub_agent_transport", "resolution", "socket_setup", "send", "receive", "target_protocol", "enrichment", "persistence", "subscription", "internal") {
		return invalid("error.stage", "invalid value")
	}
	if !oneOf(e.Scope, "observation", "cell", "source", "task", "subscription") {
		return invalid("error.scope", "invalid value")
	}
	if !oneOf(e.RetryHint, "yes", "no", "unknown") {
		return invalid("error.retry_hint", "invalid value")
	}
	return nil
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

type EventCategory string

const (
	CategoryProbe  EventCategory = "probe"
	CategoryTask   EventCategory = "task"
	CategorySystem EventCategory = "system"
)

type CellPosition struct {
	CellKey   string `json:"cell_key" bson:"cell_key"`
	SampleSeq int64  `json:"sample_seq" bson:"sample_seq"`
}

type Operation struct {
	OperationID    string `json:"operation_id" bson:"operation_id"`
	ObservationSeq int64  `json:"observation_seq" bson:"observation_seq"`
	Final          bool   `json:"final" bson:"final"`
}

type Outcome struct {
	Status string   `json:"status" bson:"status"`
	RTTMS  *float64 `json:"rtt_ms,omitempty" bson:"rtt_ms,omitempty"`
}

type TaskEvent struct {
	SchemaVersion  string          `json:"schema_version" bson:"schema_version"`
	EventID        string          `json:"event_id" bson:"event_id"`
	TaskID         string          `json:"task_id" bson:"task_id"`
	StreamSeq      int64           `json:"stream_seq" bson:"stream_seq"`
	Generation     int64           `json:"generation" bson:"generation"`
	Category       EventCategory   `json:"category" bson:"category"`
	Type           string          `json:"type" bson:"type"`
	OccurredAt     *time.Time      `json:"occurred_at,omitempty" bson:"occurred_at,omitempty"`
	ReceivedAt     time.Time       `json:"received_at" bson:"received_at"`
	PersistedAt    time.Time       `json:"persisted_at" bson:"persisted_at"`
	AgentEventID   *string         `json:"agent_event_id,omitempty" bson:"agent_event_id,omitempty"`
	Source         *Source         `json:"source,omitempty" bson:"source,omitempty"`
	Target         *Target         `json:"target,omitempty" bson:"target,omitempty"`
	Cell           *CellPosition   `json:"cell,omitempty" bson:"cell,omitempty"`
	Operation      *Operation      `json:"operation,omitempty" bson:"operation,omitempty"`
	Outcome        *Outcome        `json:"outcome,omitempty" bson:"outcome,omitempty"`
	MatrixEligible bool            `json:"matrix_eligible,omitempty" bson:"matrix_eligible,omitempty"`
	Payload        json.RawMessage `json:"payload" bson:"payload"`
	Error          *Error          `json:"error,omitempty" bson:"error,omitempty"`
	Warnings       []Error         `json:"warnings" bson:"warnings"`
}

type ProbeEvent = TaskEvent

type StateChangePayload struct {
	FromState Status `json:"from_state" bson:"from_state"`
	ToState   Status `json:"to_state" bson:"to_state"`
	Reason    *Error `json:"reason,omitempty" bson:"reason,omitempty"`
	Revision  int64  `json:"revision" bson:"revision"`
}

func (e *TaskEvent) ValidateForAppend() error {
	if e.EventID != "" || e.StreamSeq != 0 || !e.PersistedAt.IsZero() {
		return invalid("event", "event_id, stream_seq and persisted_at are assigned by the store")
	}
	return e.validate(false)
}

func (e *TaskEvent) ValidateCommitted() error {
	if e.StreamSeq < 1 || e.EventID != EventID(e.TaskID, e.StreamSeq) || e.PersistedAt.IsZero() {
		return invalid("event", "committed identity, sequence or persistence timestamp is invalid")
	}
	return e.validate(true)
}

func (e *TaskEvent) validate(committed bool) error {
	if e.SchemaVersion != SchemaVersion || e.TaskID == "" || e.Generation < 1 {
		return invalid("event", "schema_version, task_id and positive generation are required")
	}
	if !oneOf(string(e.Category), string(CategoryProbe), string(CategoryTask), string(CategorySystem)) {
		return invalid("event.category", "invalid value")
	}
	if !strings.HasSuffix(e.Type, ".v1") {
		return invalid("event.type", "only versioned v1 event types are accepted")
	}
	if e.ReceivedAt.IsZero() || (e.OccurredAt != nil && e.OccurredAt.IsZero()) {
		return invalid("event.received_at", "timestamps must be present and non-zero")
	}
	trimmedPayload := bytes.TrimSpace(e.Payload)
	if len(trimmedPayload) == 0 || trimmedPayload[0] != '{' || !json.Valid(trimmedPayload) {
		return invalid("event.payload", "must be a valid JSON object")
	}
	if len(trimmedPayload) > DefaultMaxEventPayload {
		return invalid("event.payload", "exceeds payload size limit")
	}
	if e.AgentEventID != nil && (strings.TrimSpace(*e.AgentEventID) == "" || len(*e.AgentEventID) > 512) {
		return invalid("event.agent_event_id", "must be null or contain 1 to 512 non-blank characters")
	}
	if e.Warnings == nil {
		e.Warnings = []Error{}
	}
	if e.Error != nil {
		if err := e.Error.Validate(); err != nil {
			return err
		}
	}
	for _, warning := range e.Warnings {
		if err := warning.Validate(); err != nil {
			return err
		}
		if warning.Terminal {
			return invalid("event.warnings", "warnings must be non-terminal")
		}
	}
	if e.Category == CategoryProbe {
		if e.Source == nil || e.Source.SourceID == "" || e.Target == nil || e.Target.TargetID == "" || e.Cell == nil || e.Operation == nil || e.Outcome == nil {
			return invalid("event", "probe source, target, cell, operation and outcome are required")
		}
		if e.Cell.SampleSeq < 1 || e.Operation.ObservationSeq < 0 {
			return invalid("event.cell", "sample_seq must be positive and observation_seq non-negative")
		}
		if e.Cell.CellKey != MakeCellKey(e.Source.SourceID, e.Target.TargetID) {
			return invalid("event.cell.cell_key", "does not match source and target")
		}
		if e.Operation.OperationID != OperationID(e.TaskID, e.Cell.CellKey, e.Cell.SampleSeq) {
			return invalid("event.operation.operation_id", "does not match task, cell and sample sequence")
		}
		if !oneOf(e.Outcome.Status, "pending", "ok", "timeout", "unreachable", "refused", "name_not_resolved", "nxdomain", "servfail", "responded", "protocol_error", "cancelled", "error", "unknown") {
			return invalid("event.outcome.status", "invalid value")
		}
	} else if e.Source != nil || e.Target != nil || e.Cell != nil || e.Operation != nil || e.Outcome != nil || e.MatrixEligible {
		return invalid("event", "non-probe events cannot contain probe fields")
	}
	if committed {
		var copyEvent TaskEvent
		copyEvent = *e
		copyEvent.Warnings = e.Warnings
		encoded, err := json.Marshal(copyEvent)
		if err != nil {
			return fmt.Errorf("marshal event: %w", err)
		}
		if len(encoded) > MaxStreamMessageBytes {
			return invalid("event", "exceeds maximum stream message size")
		}
	}
	return nil
}

func CompareRank(a, b TaskEvent) (int, error) {
	if a.TaskID != b.TaskID || a.Cell == nil || b.Cell == nil || a.Cell.CellKey != b.Cell.CellKey {
		return 0, invalid("rank", "only probe events from the same task and cell can be compared")
	}
	av := []int64{a.Cell.SampleSeq, boolInt(a.Operation != nil && a.Operation.Final), operationObservation(a), a.StreamSeq}
	bv := []int64{b.Cell.SampleSeq, boolInt(b.Operation != nil && b.Operation.Final), operationObservation(b), b.StreamSeq}
	for i := range av {
		if av[i] < bv[i] {
			return -1, nil
		}
		if av[i] > bv[i] {
			return 1, nil
		}
	}
	return 0, nil
}

func boolInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func operationObservation(event TaskEvent) int64 {
	if event.Operation == nil {
		return -1
	}
	return event.Operation.ObservationSeq
}

type KeyframeCoverage struct {
	ExpectedCells int  `json:"expected_cells"`
	PresentCells  int  `json:"present_cells"`
	Complete      bool `json:"complete"`
}

type KeyframeCell struct {
	CellKey  string    `json:"cell_key"`
	SourceID string    `json:"source_id"`
	TargetID string    `json:"target_id"`
	Event    TaskEvent `json:"event"`
}

type KeyframeLinks struct {
	Task        string `json:"task"`
	EventsAfter string `json:"events_after"`
}

type Keyframe struct {
	SchemaVersion   string           `json:"schema_version"`
	KeyframeID      string           `json:"keyframe_id"`
	TaskID          string           `json:"task_id"`
	AsOfStreamSeq   int64            `json:"as_of_stream_seq"`
	GeneratedAt     time.Time        `json:"generated_at"`
	HistoryComplete bool             `json:"history_complete"`
	Coverage        KeyframeCoverage `json:"coverage"`
	Cells           []KeyframeCell   `json:"cells"`
	Links           KeyframeLinks    `json:"links"`
}

func BuildKeyframe(task Task, events []TaskEvent, asOf int64, now time.Time) (Keyframe, error) {
	if asOf < 0 || asOf > task.LastEventSeq {
		return Keyframe{}, fmt.Errorf("%w: invalid event watermark", ErrConflict)
	}
	byCell := make(map[string]TaskEvent)
	for _, event := range events {
		if event.TaskID != task.TaskID || event.StreamSeq > asOf || event.Category != CategoryProbe || !event.MatrixEligible || event.Cell == nil {
			continue
		}
		if err := event.ValidateCommitted(); err != nil {
			return Keyframe{}, fmt.Errorf("invalid keyframe candidate %s: %w", event.EventID, err)
		}
		current, ok := byCell[event.Cell.CellKey]
		if !ok {
			byCell[event.Cell.CellKey] = event
			continue
		}
		comparison, err := CompareRank(event, current)
		if err != nil {
			return Keyframe{}, err
		}
		if comparison > 0 {
			byCell[event.Cell.CellKey] = event
		}
	}
	frame := Keyframe{
		SchemaVersion: SchemaVersion, KeyframeID: task.TaskID + "@" + strconv.FormatInt(asOf, 10), TaskID: task.TaskID,
		AsOfStreamSeq: asOf, GeneratedAt: now.UTC(), HistoryComplete: true, Cells: make([]KeyframeCell, 0),
		Coverage: KeyframeCoverage{ExpectedCells: len(task.Plan.Cells)},
		Links:    KeyframeLinks{Task: "/api/v1/tasks/" + task.TaskID, EventsAfter: "/api/v1/tasks/" + task.TaskID + "/events/stream?after_stream_seq=" + strconv.FormatInt(asOf, 10) + "&follow=true"},
	}
	for _, cell := range task.Plan.Cells {
		event, ok := byCell[cell.CellKey]
		if !ok {
			continue
		}
		frame.Cells = append(frame.Cells, KeyframeCell{CellKey: cell.CellKey, SourceID: cell.SourceID, TargetID: cell.TargetID, Event: event})
	}
	frame.Coverage.PresentCells = len(frame.Cells)
	frame.Coverage.Complete = frame.Coverage.PresentCells == frame.Coverage.ExpectedCells
	return frame, nil
}

func DisplayedCell(snapshot, live *TaskEvent) (*TaskEvent, error) {
	if snapshot == nil {
		return live, nil
	}
	if live == nil {
		return snapshot, nil
	}
	comparison, err := CompareRank(*live, *snapshot)
	if err != nil {
		return nil, err
	}
	if comparison >= 0 {
		return live, nil
	}
	return snapshot, nil
}

type StreamMessage struct {
	ProtocolVersion         string     `json:"protocol_version"`
	MessageType             string     `json:"message_type"`
	TaskID                  string     `json:"task_id"`
	SubscriptionID          string     `json:"subscription_id"`
	Event                   *TaskEvent `json:"event,omitempty"`
	RequestedAfterStreamSeq *int64     `json:"requested_after_stream_seq,omitempty"`
	NextStreamSeq           *int64     `json:"next_stream_seq,omitempty"`
	LatestStreamSeq         *int64     `json:"latest_stream_seq,omitempty"`
	AckedStreamSeq          *int64     `json:"acked_stream_seq,omitempty"`
	HistoryComplete         *bool      `json:"history_complete,omitempty"`
	KeyframeURL             string     `json:"keyframe_url,omitempty"`
	ServerTime              *time.Time `json:"server_time,omitempty"`
	Code                    string     `json:"code,omitempty"`
	Message                 string     `json:"message,omitempty"`
	ResumeFromStreamSeq     *int64     `json:"resume_from_stream_seq,omitempty"`
}

func (m StreamMessage) Validate() error {
	if m.ProtocolVersion != SchemaVersion || m.TaskID == "" || m.SubscriptionID == "" {
		return invalid("stream", "protocol_version, task_id and subscription_id are required")
	}
	if !oneOf(m.MessageType, "stream.ready.v1", "event.v1", "stream.heartbeat.v1", "stream.error.v1", "stream.end.v1", "stream.ack.v1", "stream.ping.v1", "stream.pong.v1", "stream.unsubscribe.v1") {
		return invalid("stream.message_type", "invalid value")
	}
	if m.MessageType == "event.v1" {
		if m.Event == nil || m.Event.TaskID != m.TaskID {
			return invalid("stream.event", "event is required and must belong to the task")
		}
		return m.Event.ValidateCommitted()
	}
	if m.Event != nil {
		return invalid("stream.event", "only event.v1 can carry an event")
	}
	switch m.MessageType {
	case "stream.ready.v1":
		if m.RequestedAfterStreamSeq == nil || m.NextStreamSeq == nil || m.LatestStreamSeq == nil || m.HistoryComplete == nil || m.KeyframeURL == "" || *m.RequestedAfterStreamSeq < 0 || *m.NextStreamSeq != *m.RequestedAfterStreamSeq+1 || *m.LatestStreamSeq < *m.RequestedAfterStreamSeq {
			return invalid("stream.ready", "requested/next/latest cursors, history_complete and keyframe_url are inconsistent or missing")
		}
	case "stream.ack.v1":
		if m.AckedStreamSeq == nil || *m.AckedStreamSeq < 0 {
			return invalid("stream.ack", "a non-negative acked_stream_seq is required")
		}
	case "stream.heartbeat.v1":
		if m.ServerTime == nil || m.ServerTime.IsZero() || m.LatestStreamSeq == nil || *m.LatestStreamSeq < 0 {
			return invalid("stream.heartbeat", "server_time and latest_stream_seq are required")
		}
	case "stream.error.v1":
		if m.Code == "" || m.ResumeFromStreamSeq == nil || *m.ResumeFromStreamSeq < 0 {
			return invalid("stream.error", "code and a non-negative resume cursor are required")
		}
	case "stream.end.v1":
		if m.LatestStreamSeq == nil || *m.LatestStreamSeq < 0 {
			return invalid("stream.end", "latest_stream_seq is required")
		}
	}
	return nil
}

func EncodeStreamMessage(message StreamMessage) ([]byte, error) {
	if err := message.Validate(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("marshal stream message: %w", err)
	}
	if len(encoded) > MaxStreamMessageBytes {
		return nil, invalid("stream", "message exceeds 64 KiB")
	}
	return encoded, nil
}

func DecodeStreamMessage(data []byte) (StreamMessage, error) {
	if len(data) > MaxStreamMessageBytes {
		return StreamMessage{}, invalid("stream", "message exceeds 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var message StreamMessage
	if err := decoder.Decode(&message); err != nil {
		return StreamMessage{}, fmt.Errorf("decode stream message: %w", err)
	}
	if decoder.More() {
		return StreamMessage{}, invalid("stream", "multiple JSON values are not allowed")
	}
	if err := message.Validate(); err != nil {
		return StreamMessage{}, err
	}
	return message, nil
}

func ValidUTF8JSON(data []byte) bool {
	return utf8.Valid(data) && json.Valid(data)
}
