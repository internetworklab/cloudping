// Package probe provides a protocol-neutral engine for request/response network probes.
package probe

import (
	"context"
	"net"
	"time"
)

// Protocol identifies the wire protocol used by a probe.
type Protocol string

const (
	ProtocolICMP   Protocol = "icmp"
	ProtocolUDP    Protocol = "udp"
	ProtocolTCPSYN Protocol = "tcp_syn"
)

// Request contains the protocol-neutral part of one probe transmission.
// Protocol-specific drivers may use DstPort and State in Prepared for their
// own addressing and framing needs.
type Request struct {
	Protocol Protocol
	Seq      int
	TTL      int
	Dst      net.IPAddr
	DstPort  int
	Data     []byte
	PMTU     *int
	MTUCap   int
	Timeout  time.Duration
}

// Prepared is a driver-specific, correlated transmission that is ready to be
// sent. Release is called exactly once when the probe resolves or is abandoned.
type Prepared struct {
	Key     string
	State   any
	Release func()
}

// Response is a driver-decoded packet that may correspond to a sent probe.
// OnMatched runs only for the first response that resolves a probe.
type Response struct {
	Key        string
	Value      any
	ReceivedAt time.Time
	Peer       string
	LastHop    bool
	PMTU       *int
	OnMatched  func(state any) error
}

// Reply records one response and its round-trip time.
type Reply struct {
	Value      any
	ReceivedAt time.Time
	RTT        time.Duration
	Peer       string
	LastHop    bool
	PMTU       *int
}

// Track is an immutable snapshot of one probe and all replies observed so far.
type Track struct {
	Key      string
	Request  Request
	State    any
	SentAt   time.Time
	Replies  []Reply
	TimedOut bool
}

// FoundLastHop reports whether any reply reached the intended destination.
func (t Track) FoundLastHop() bool {
	for _, reply := range t.Replies {
		if reply.LastHop {
			return true
		}
	}
	return false
}

// PMTU returns the last path-MTU observation, if any.
func (t Track) PMTU() *int {
	var result *int
	for _, reply := range t.Replies {
		if reply.PMTU != nil && *reply.PMTU > 0 {
			value := *reply.PMTU
			result = &value
		}
	}
	return result
}

// EventKind distinguishes a received response from a timeout.
type EventKind string

const (
	EventReceived EventKind = "received"
	EventTimeout  EventKind = "timeout"
)

// Event is emitted for every response and timeout. First is true only for the
// event that resolves a probe; later duplicate replies have First=false.
type Event struct {
	Kind  EventKind
	Track Track
	First bool
}

// Driver adapts a protocol's packet I/O to the engine. Prepare must correlate
// the request without transmitting it, so the tracker can be updated before
// Send exposes the request to the network.
type Driver interface {
	Prepare(Request) (Prepared, error)
	Send(context.Context, Prepared) (time.Time, error)
	Responses() <-chan Response
	Errors() <-chan error
	Close() error
}

// NextRequest builds the first or next request. The engine assigns Seq and
// calls NextRequest only after the first event resolving the previous probe.
type NextRequest func(previous *Track, nextSeq int) (Request, bool)
