package raw

import (
	"net"
	"time"
)

// ICMPTrackerEntry is the established public result shape emitted by ICMP and
// UDP pingers. Request tracking itself lives in the protocol-neutral probe
// package; this type remains only as the compatibility presentation model.
type ICMPTrackerEntry struct {
	Seq           int
	TTL           int
	OriginDstAddr *net.IPAddr
	RTTNanoSecs   []int64
	RTTMilliSecs  []int64
	SentAt        time.Time
	ReceivedAt    []time.Time
	Timer         *time.Timer `json:"-"`
	Raw           []ICMPReceiveReply
}

func (itEnt *ICMPTrackerEntry) FoundLastHop() bool {
	if itEnt == nil {
		return false
	}
	for _, reply := range itEnt.Raw {
		if reply.LastHop {
			return true
		}
	}
	return false
}

func (itEnt *ICMPTrackerEntry) GetPMTU() *int {
	if itEnt == nil {
		return nil
	}
	var pmtu *int
	for _, reply := range itEnt.Raw {
		if reply.SetMTUTo != nil && *reply.SetMTUTo > 0 {
			pmtu = new(int)
			*pmtu = *reply.SetMTUTo
		}
	}
	return pmtu
}

func (itEnt *ICMPTrackerEntry) ReadonlyClone() *ICMPTrackerEntry {
	if itEnt == nil {
		return nil
	}
	clone := new(ICMPTrackerEntry)
	*clone = *itEnt
	clone.Timer = nil
	clone.ReceivedAt = append([]time.Time(nil), itEnt.ReceivedAt...)
	clone.Raw = append([]ICMPReceiveReply(nil), itEnt.Raw...)
	return clone
}

func (itEnt *ICMPTrackerEntry) HasReceived() bool {
	return itEnt != nil && len(itEnt.ReceivedAt) > 0
}

func (itEnt *ICMPTrackerEntry) HasDup() bool {
	return itEnt != nil && len(itEnt.ReceivedAt) > 1
}
