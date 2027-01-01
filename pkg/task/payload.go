package task

import "time"

// ProbeReply is the common reply shape used by v1 Ping and traceroute payloads.
type ProbeReply struct {
	Peer         string     `json:"peer"`
	RDNS         string     `json:"rdns,omitempty"`
	ReceivedTTL  int        `json:"received_ttl,omitempty"`
	Size         int        `json:"size,omitempty"`
	LastHop      bool       `json:"last_hop"`
	ReceivedAt   *time.Time `json:"received_at,omitempty"`
	ASN          string     `json:"asn,omitempty"`
	ISP          string     `json:"isp,omitempty"`
	Location     string     `json:"location,omitempty"`
	Region       string     `json:"region,omitempty"`
	City         string     `json:"city,omitempty"`
	Country      string     `json:"country,omitempty"`
	CountryCode  string     `json:"country_code,omitempty"`
	Latitude     *float64   `json:"latitude,omitempty"`
	Longitude    *float64   `json:"longitude,omitempty"`
	INetFamily   int        `json:"inet_family,omitempty"`
	ICMPType     *int       `json:"icmp_type,omitempty"`
	ICMPCode     *int       `json:"icmp_code,omitempty"`
	IPProto      int        `json:"ip_protocol,omitempty"`
	SetMTUTo     *int       `json:"set_mtu_to,omitempty"`
	PeerPort     int        `json:"peer_port,omitempty"`
	MSS          *int       `json:"mss,omitempty"`
	TCPHeaderLen *int       `json:"tcp_header_len,omitempty"`
	TCPSYN       bool       `json:"tcp_syn,omitempty"`
	TCPACK       bool       `json:"tcp_ack,omitempty"`
	TCPRST       bool       `json:"tcp_rst,omitempty"`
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

// DNSResultPayload is the final result of one DNS query operation. Answers is
// bounded before persistence; AnswersTruncated reports omitted or shortened data.
type DNSResultPayload struct {
	Resolver         string    `json:"resolver"`
	Query            string    `json:"query"`
	QueryType        string    `json:"query_type"`
	Transport        string    `json:"transport"`
	ServerName       string    `json:"server_name,omitempty"`
	Rcode            string    `json:"rcode,omitempty"`
	Answers          []string  `json:"answers"`
	AnswersTruncated bool      `json:"answers_truncated,omitempty"`
	ElapsedNS        int64     `json:"elapsed_ns"`
	StartedAt        time.Time `json:"started_at"`
}
