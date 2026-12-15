package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	pkgpinger "github.com/internetworklab/cloudping/pkg/pinger"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type OutOfRespondRangePolicy string

const (
	ORPolicyAllow = "allow"
	ORPolicyDeny  = "deny"
)

type PingTaskHandler struct {
	ConnRegistry            *pkgnodereg.ConnRegistry
	Resolver                *net.Resolver
	OutOfRespondRangePolicy OutOfRespondRangePolicy
	MinPktInterval          *time.Duration
	MaxPktTimeout           *time.Duration
	PktCountClamp           *int
	HTTPResponseBodyClamp   *int
}

func GetConnWithCapabilityForSubject(connRegistry *pkgnodereg.ConnRegistry, from string, capability string, subject string) *pkgnodereg.ConnRegistryData {
	if connRegistry == nil {
		return nil
	}
	regData, err := connRegistry.SearchByAttributesForSubject(pkgnodereg.ConnectionAttributes{
		capability: "true", pkgnodereg.AttributeKeyNodeName: from,
		pkgnodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion,
	}, subject)
	if err != nil {
		log.Printf("Failed to search by attributes: %v", err)
		return nil
	}
	if regData == nil || regData.Backhaul == nil || !regData.Backhaul.Connected() {
		return nil
	}
	return regData
}

func GetConnWithCapability(connRegistry *pkgnodereg.ConnRegistry, from string, capability string) *pkgnodereg.ConnRegistryData {
	return GetConnWithCapabilityForSubject(connRegistry, from, capability, "")
}

func getConnWithCapability(connRegistry *pkgnodereg.ConnRegistry, from string, capability string, subject string) *pkgnodereg.ConnRegistryData {
	return GetConnWithCapabilityForSubject(connRegistry, from, capability, subject)
}

func NewRemotePinger(registration *pkgnodereg.ConnRegistryData, request pkgpinger.SimplePingRequest) (pkgpinger.Pinger, bool) {
	if registration == nil || registration.Backhaul == nil || !registration.Backhaul.Connected() {
		return nil, false
	}
	return &backhaul.RemotePinger{Peer: registration.Backhaul, Request: request}, true
}

func tryStripPort(addrport string) string {
	host, _, err := net.SplitHostPort(addrport)
	if err == nil {
		return host
	}
	return addrport
}

func CheckRemotePingerPolicy(ctx context.Context, regData *pkgnodereg.ConnRegistryData, target string, resolver *net.Resolver, outOfRangePolicy OutOfRespondRangePolicy) bool {
	// When OutOfRange policy is 'deny', the hub will carefully consider the RespondRange attribute announced by the agent,
	// and make sure the ping request won't be distributed to whom that are not desired.
	if outOfRangePolicy == ORPolicyDeny && regData.Attributes[pkgnodereg.AttributeKeyRespondRange] != "" {
		respondRange := strings.Split(regData.Attributes[pkgnodereg.AttributeKeyRespondRange], ",")
		rangeCIDRs := make([]net.IPNet, 0)
		for _, rangeStr := range respondRange {
			rangeStr = strings.TrimSpace(rangeStr)
			if rangeStr == "" {
				continue
			}
			if _, nw, err := net.ParseCIDR(rangeStr); err == nil && nw != nil {
				rangeCIDRs = append(rangeCIDRs, *nw)
			}
		}

		var dsts []net.IP
		var err error
		dsts, err = resolver.LookupIP(ctx, "ip", target)
		if err != nil {
			log.Printf("Failed to lookup IP for target %s: %v", target, err)
			dsts = make([]net.IP, 0)
		}
		if len(rangeCIDRs) > 0 && !pkgutils.CheckIntersect(dsts, rangeCIDRs) {
			log.Printf("Target %s is not in the respond range of node %+v which is %s", target, regData.NodeName, strings.Join(respondRange, ", "))
			log.Printf("Out of range target %s will not be assigned to a remote pinger because of the policy", target)
			return false
		}
	}
	return true
}

func checkRemotePingerPolicy(ctx context.Context, regData *pkgnodereg.ConnRegistryData, target string, resolver *net.Resolver, outOfRangePolicy OutOfRespondRangePolicy) bool {
	return CheckRemotePingerPolicy(ctx, regData, target, resolver, outOfRangePolicy)
}

func RespondError(w http.ResponseWriter, err error, status int) {
	respbytes, err := json.Marshal(pkgutils.ErrorResponse{Error: err.Error()})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	http.Error(w, string(respbytes), status)
}

type withMetadataPinger struct {
	origin   pkgpinger.Pinger
	metadata map[string]string
}

func (wmp *withMetadataPinger) Ping(ctx context.Context) <-chan pkgpinger.PingEvent {
	if wmp.metadata == nil {
		return wmp.origin.Ping(ctx)
	}
	wrappedCh := make(chan pkgpinger.PingEvent)
	go func() {
		defer close(wrappedCh)

		for ev := range wmp.origin.Ping(ctx) {
			wrappedEv := new(pkgpinger.PingEvent)
			*wrappedEv = ev
			if wrappedEv.Metadata == nil {
				wrappedEv.Metadata = make(map[string]string)
			}
			for k, v := range wmp.metadata {
				wrappedEv.Metadata[k] = v
			}
			wrappedCh <- *wrappedEv
		}
	}()
	return wrappedCh
}

func WithMetadata(pinger pkgpinger.Pinger, metadata map[string]string) pkgpinger.Pinger {
	return &withMetadataPinger{
		origin:   pinger,
		metadata: metadata,
	}
}

func getRealPktTimeout(req *http.Request, pingReq *pkgpinger.SimplePingRequest, maxPktTimeout *time.Duration) time.Duration {
	if maxPktTimeout == nil {
		return time.Duration(pingReq.PktTimeoutMilliseconds) * time.Millisecond
	}

	pktTimeoutMs := int64(pingReq.PktTimeoutMilliseconds)
	if pktTimeoutMs > maxPktTimeout.Milliseconds() {
		log.Printf("Request from %s has a too big pkt timeout %dms, clamping to %dms", pkgutils.GetRemoteAddr(req), pktTimeoutMs, maxPktTimeout.Milliseconds())
		pktTimeoutMs = maxPktTimeout.Milliseconds()
	}
	return time.Duration(pktTimeoutMs) * time.Millisecond
}

func getRealPktIntv(req *http.Request, pingReq *pkgpinger.SimplePingRequest, minPktInterval *time.Duration) time.Duration {
	if minPktInterval == nil {
		return time.Duration(pingReq.IntvMilliseconds) * time.Millisecond
	}

	intvMs := int64(pingReq.IntvMilliseconds)
	if intvMs < minPktInterval.Milliseconds() {
		log.Printf("Request from %s has a too small pkt interval %dms, clamping to %dms", pkgutils.GetRemoteAddr(req), intvMs, minPktInterval.Milliseconds())
		intvMs = minPktInterval.Milliseconds()
	}
	return time.Duration(intvMs) * time.Millisecond
}

func (handler *PingTaskHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Set headers for streaming response
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	form, err := pkgpinger.ParseSimplePingRequest(r)
	if err != nil {
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: err.Error()})
		return
	}

	form.IntvMilliseconds = int(getRealPktIntv(r, form, handler.MinPktInterval).Milliseconds())
	form.PktTimeoutMilliseconds = int(getRealPktTimeout(r, form, handler.MaxPktTimeout).Milliseconds())
	if handler.PktCountClamp != nil {
		if form.TotalPkts == nil {
			form.TotalPkts = new(int)
			*form.TotalPkts = *handler.PktCountClamp
			log.Printf("Request from %s has no pkt count specified, clamping to %d", pkgutils.GetRemoteAddr(r), *handler.PktCountClamp)
		} else if *form.TotalPkts > *handler.PktCountClamp {
			log.Printf("Request from %s has a too big pkt count %d, clamping to %d", pkgutils.GetRemoteAddr(r), *form.TotalPkts, *handler.PktCountClamp)
			*form.TotalPkts = *handler.PktCountClamp
		}
	}

	pingers := make(map[string]map[string]pkgpinger.Pinger, 0)
	ctx := r.Context()

	if form.From == nil {
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "you must specify at least one from node"})
		return
	}
	if form.Targets == nil && form.L7PacketType == nil {
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "you must specify at least one target"})
		return
	}

	subject, _ := ctx.Value(pkgutils.CtxKeySubjectId).(string)
	pingersFlat := make([]pkgpinger.Pinger, 0)
	for _, from := range form.From {
		if dnsProbeable := getConnWithCapability(handler.ConnRegistry, from, pkgnodereg.AttributeKeyDNSProbeCapability, subject); dnsProbeable != nil && form.L7PacketType != nil && *form.L7PacketType == pkgpinger.L7ProtoDNS {
			for _, dnsTarget := range form.DNSTargets {
				corrId := dnsTarget.CorrelationID
				if corrId == "" {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("invalid dns target from %s: correlation id is empty", pkgutils.GetRemoteAddr(r)).Error()})
					continue
				}
				if dnsTarget.AddrPort == "" {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("invalid dns target from %s: addrport is empty", pkgutils.GetRemoteAddr(r)).Error()})
					continue
				}

				if !checkRemotePingerPolicy(ctx, dnsProbeable, tryStripPort(dnsTarget.AddrPort), handler.Resolver, handler.OutOfRespondRangePolicy) {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("failed to check remote pinger policy for dns target: %v", err).Error()})
					continue
				}

				remotePinger, usable := NewRemotePinger(dnsProbeable, *form.DeriveAsDNSProbeRequest(from, dnsTarget))
				if !usable {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "agent backhaul is unavailable"})
					continue
				}

				if _, ok := pingers[from]; !ok {
					pingers[from] = make(map[string]pkgpinger.Pinger, 0)
				}
				pingers[from][corrId] = remotePinger
			}
		} else if httpProbeable := getConnWithCapability(handler.ConnRegistry, from, pkgnodereg.AttributeKeyHTTPProbeCapability, subject); httpProbeable != nil && form.L7PacketType != nil && *form.L7PacketType == pkgpinger.L7ProtoHTTP {
			for _, tgt := range form.HTTPTargets {
				urlObj, err := url.Parse(tgt.URL)
				if err != nil {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("failed to parse http target: %v", err).Error()})
					continue
				}

				if !checkRemotePingerPolicy(ctx, httpProbeable, urlObj.Hostname(), handler.Resolver, handler.OutOfRespondRangePolicy) {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("failed to check remote pinger policy for http target: %v", err).Error()})
					continue
				}

			}

			remotePinger, usable := NewRemotePinger(httpProbeable, *form.DeriveAdHTTPProbeRequest(from, handler.HTTPResponseBodyClamp))
			if !usable {
				json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "agent backhaul is unavailable"})
				continue
			}

			pingersFlat = append(pingersFlat, WithMetadata(remotePinger, map[string]string{
				pkgpinger.MetadataKeyFrom: from,
			}))
		} else if remotePingable := getConnWithCapability(handler.ConnRegistry, from, pkgnodereg.AttributeKeyPingCapability, subject); remotePingable != nil {
			for _, target := range form.Targets {
				if !checkRemotePingerPolicy(ctx, remotePingable, target, handler.Resolver, handler.OutOfRespondRangePolicy) {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("failed to check remote pinger policy for ping target: %v", err).Error()})
					continue
				}

				remotePinger, usable := NewRemotePinger(remotePingable, *form.DeriveAsPingRequest(from, target))
				if !usable {
					json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "agent backhaul is unavailable"})
					continue
				}
				if _, ok := pingers[from]; !ok {
					pingers[from] = make(map[string]pkgpinger.Pinger, 0)
				}
				pingers[from][target] = remotePinger
			}
		}
	}

	for from, submap := range pingers {
		for target, remotePinger := range submap {

			pingersFlat = append(pingersFlat, WithMetadata(remotePinger, map[string]string{
				pkgpinger.MetadataKeyFrom:   from,
				pkgpinger.MetadataKeyTarget: target,
			}))
		}
	}

	if len(pingersFlat) == 0 {
		json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: "no pingers to start"})
		return
	}

	// Start multiple pings in parallel, and stream events as line-delimited JSON
	encoder := json.NewEncoder(w)
	for ev := range pkgpinger.StartMultiplePings(ctx, pingersFlat) {
		if ev.Err != nil {
			log.Printf("Agent reported a probe error")
		}
		if err := ev.Error; err != nil {
			evStr := err.Error()
			if ev.Err == nil {
				ev.Err = &evStr
			}
			log.Printf("Agent probe stream failed")
		}
		if err := encoder.Encode(ev); err != nil {
			log.Printf("Failed to encode event: %v", err)
			encoder.Encode(pkgutils.ErrorResponse{Error: fmt.Errorf("failed to encode event: %w", err).Error()})
			pkgutils.TryFlush(w)
			return
		}

		pkgutils.TryFlush(w)
	}
}
