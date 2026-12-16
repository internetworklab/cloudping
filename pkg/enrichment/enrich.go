// Package enrichment applies best-effort IP information at the Hub boundary.
package enrichment

import (
	"context"
	"encoding/json"
	"log"
	"net/netip"
	"time"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/tcping"
)

const DefaultTimeout = time.Second

type Enricher struct {
	Provider ipinfo.GeneralIPInfoAdapter
	Timeout  time.Duration
	Logf     func(format string, args ...any)
}

func (enricher *Enricher) timeout() time.Duration {
	if enricher.Timeout > 0 {
		return enricher.Timeout
	}
	return DefaultTimeout
}

func (enricher *Enricher) logf() func(string, ...any) {
	if enricher.Logf != nil {
		return enricher.Logf
	}
	return log.Printf
}

func clearReply(reply *raw.ICMPReceiveReply) {
	reply.PeerRDNS = nil
	reply.PeerASN = nil
	reply.PeerISP = nil
	reply.PeerLocation = nil
	reply.PeerExactLocation = nil
	reply.PeerIPInfo = nil
}

func clearPacket(packet *tcping.PacketInfo) {
	packet.PeerRDNS = nil
	packet.PeerASN = nil
	packet.PeerISP = nil
	packet.PeerLocation = nil
	packet.PeerExactLocation = nil
	packet.PeerIPInfo = nil
}

func applyReply(reply *raw.ICMPReceiveReply, info *ipinfo.BasicIPInfo) {
	if info == nil {
		return
	}
	reply.PeerIPInfo = info
	reply.PeerRDNS = append([]string(nil), info.RDNS...)
	if info.ASN != "" {
		value := info.ASN
		reply.PeerASN = &value
	}
	if info.ISP != "" {
		value := info.ISP
		reply.PeerISP = &value
	}
	if info.Location != "" {
		value := info.Location
		reply.PeerLocation = &value
	}
	if info.Exact != nil {
		reply.PeerExactLocation = info.Exact
	}
}

func applyPacket(packet *tcping.PacketInfo, info *ipinfo.BasicIPInfo) {
	if info == nil {
		return
	}
	packet.PeerIPInfo = info
	packet.PeerRDNS = append([]string(nil), info.RDNS...)
	if info.ASN != "" {
		value := info.ASN
		packet.PeerASN = &value
	}
	if info.ISP != "" {
		value := info.ISP
		packet.PeerISP = &value
	}
	if info.Location != "" {
		value := info.Location
		packet.PeerLocation = &value
	}
	if info.Exact != nil {
		packet.PeerExactLocation = info.Exact
	}
}

func decodeICMP(event pinger.PingEvent) (*raw.ICMPTrackerEntry, bool) {
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		return nil, false
	}
	var entry raw.ICMPTrackerEntry
	if err := json.Unmarshal(encoded, &entry); err != nil || (entry.Seq == 0 && entry.Raw == nil) {
		return nil, false
	}
	for index := range entry.Raw {
		clearReply(&entry.Raw[index])
	}
	return &entry, true
}

func decodeTCP(event pinger.PingEvent) (*tcping.TrackerEvent, bool) {
	encoded, err := json.Marshal(event.Data)
	if err != nil {
		return nil, false
	}
	var trackerEvent tcping.TrackerEvent
	if err := json.Unmarshal(encoded, &trackerEvent); err != nil || trackerEvent.Details == nil || trackerEvent.Details.ReceivedPkt == nil {
		return nil, false
	}
	clearPacket(trackerEvent.Details.ReceivedPkt)
	return &trackerEvent, true
}

func validPeer(peer string) bool {
	_, err := netip.ParseAddr(peer)
	return err == nil
}

// Enrich returns a sanitized event even when lookup fails. Any information
// supplied by an Agent is cleared first, so only the Hub can enrich replies.
func (enricher *Enricher) Enrich(ctx context.Context, event pinger.PingEvent) pinger.PingEvent {
	if entry, ok := decodeICMP(event); ok {
		base := event
		base.Data = entry
		if enricher.Provider == nil {
			return base
		}
		enriched := *entry
		enriched.Raw = append([]raw.ICMPReceiveReply(nil), entry.Raw...)
		queryCtx, cancel := context.WithTimeout(ctx, enricher.timeout())
		defer cancel()
		providerErrorLogged := false
		for index := range enriched.Raw {
			peer := enriched.Raw[index].Peer
			if !validPeer(peer) {
				continue
			}
			info, err := enricher.Provider.GetIPInfo(queryCtx, peer)
			if err != nil {
				if ipinfo.IsProviderError(err) && !providerErrorLogged {
					enricher.logf()("IPInfo provider %q reported a lookup error", enricher.Provider.GetName())
					providerErrorLogged = true
				}
				if queryCtx.Err() != nil {
					return base
				}
				continue
			}
			if queryCtx.Err() != nil {
				return base
			}
			applyReply(&enriched.Raw[index], info)
		}
		base.Data = &enriched
		return base
	}
	if trackerEvent, ok := decodeTCP(event); ok {
		base := event
		base.Data = trackerEvent
		if enricher.Provider == nil {
			return base
		}
		packet := trackerEvent.Details.ReceivedPkt
		if !validPeer(packet.SrcIP.String()) {
			return base
		}
		queryCtx, cancel := context.WithTimeout(ctx, enricher.timeout())
		defer cancel()
		info, err := enricher.Provider.GetIPInfo(queryCtx, packet.SrcIP.String())
		if err != nil {
			if ipinfo.IsProviderError(err) {
				enricher.logf()("IPInfo provider %q reported a lookup error", enricher.Provider.GetName())
			}
			return base
		}
		if queryCtx.Err() != nil {
			return base
		}
		applyPacket(packet, info)
		return base
	}
	return event
}
