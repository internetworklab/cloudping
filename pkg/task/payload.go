package task

import "time"

// ProbeReply is the common reply shape used by v1 ICMP/UDP and traceroute payloads.
type ProbeReply struct {
	Peer        string     `json:"peer"`
	RDNS        string     `json:"rdns,omitempty"`
	ReceivedTTL int        `json:"received_ttl,omitempty"`
	Size        int        `json:"size,omitempty"`
	LastHop     bool       `json:"last_hop"`
	ReceivedAt  *time.Time `json:"received_at,omitempty"`
	ASN         string     `json:"asn,omitempty"`
	ISP         string     `json:"isp,omitempty"`
	City        string     `json:"city,omitempty"`
	CountryCode string     `json:"country_code,omitempty"`
	INetFamily  int        `json:"inet_family,omitempty"`
	ICMPType    *int       `json:"icmp_type,omitempty"`
	ICMPCode    *int       `json:"icmp_code,omitempty"`
	IPProto     int        `json:"ip_protocol,omitempty"`
	SetMTUTo    *int       `json:"set_mtu_to,omitempty"`
}

// ProbePayload carries protocol-local sequence, RTT observations and replies.
// Hop is set for probe.traceroute.hop.v1 and omitted for Ping results.
type ProbePayload struct {
	ProtocolSeq int64        `json:"protocol_seq"`
	Hop         int          `json:"hop,omitempty"`
	SentTTL     int          `json:"sent_ttl,omitempty"`
	SentAt      *time.Time   `json:"sent_at,omitempty"`
	ResolvedIP  string       `json:"resolved_ip,omitempty"`
	Duplicate   bool         `json:"duplicate,omitempty"`
	RTTNS       []int64      `json:"rtt_ns"`
	Replies     []ProbeReply `json:"replies"`
}
