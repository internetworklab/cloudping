package task

// ProbeReply is the common reply shape used by v1 ICMP/UDP and traceroute payloads.
type ProbeReply struct {
	Peer        string `json:"peer"`
	RDNS        string `json:"rdns,omitempty"`
	ReceivedTTL int    `json:"received_ttl,omitempty"`
	Size        int    `json:"size,omitempty"`
	LastHop     bool   `json:"last_hop"`
}

// ProbePayload carries protocol-local sequence, RTT observations and replies.
// Hop is set for probe.traceroute.hop.v1 and omitted for Ping results.
type ProbePayload struct {
	ProtocolSeq int64        `json:"protocol_seq"`
	Hop         int          `json:"hop,omitempty"`
	RTTNS       []int64      `json:"rtt_ns"`
	Replies     []ProbeReply `json:"replies"`
}
