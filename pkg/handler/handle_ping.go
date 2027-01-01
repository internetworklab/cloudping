package handler

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	pkghttpprobe "github.com/internetworklab/cloudping/pkg/httpprobe"
	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	pkgpinger "github.com/internetworklab/cloudping/pkg/pinger"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgraw "github.com/internetworklab/cloudping/pkg/raw"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/prometheus/client_golang/prometheus"
)

// PingHandler is the local probe runner shared by resident and dynamic agents.
// Despite the historical name, it no longer implements http.Handler.
type PingHandler struct {
	RespondRange       []net.IPNet
	DomainRespondRange []regexp.Regexp
	RateLimiter        pkgratelimit.RateLimiter
	CounterStore       *pkgmyprom.CounterStore
	counterOnce        sync.Once
}

func (handler *PingHandler) Probe(ctx context.Context, request *pkgpinger.SimplePingRequest) <-chan pkgpinger.PingEvent {
	output := make(chan pkgpinger.PingEvent)
	go func() {
		defer close(output)
		handler.probe(ctx, request, output)
	}()
	return output
}

func (handler *PingHandler) probe(ctx context.Context, pingRequest *pkgpinger.SimplePingRequest, output chan<- pkgpinger.PingEvent) {
	emit := func(event pkgpinger.PingEvent) bool {
		select {
		case output <- event:
			return true
		case <-ctx.Done():
			return false
		}
	}
	emitError := func(err error) {
		message := err.Error()
		emit(pkgpinger.PingEvent{Error: err, Err: &message})
	}
	if pingRequest == nil {
		emitError(fmt.Errorf("probe request is required"))
		return
	}
	handler.counterOnce.Do(func() {
		if handler.CounterStore == nil {
			handler.CounterStore = pkgmyprom.NewCounterStore()
		}
	})
	counterStore := handler.CounterStore
	commonLabels := prometheus.Labels{
		pkgmyprom.PromLabelFrom: strings.Join(pingRequest.From, ","), pkgmyprom.PromLabelTarget: strings.Join(pingRequest.Targets, ","),
		pkgmyprom.PromLabelClient: "backhaul",
	}
	ctx = context.WithValue(ctx, pkgutils.CtxKeyPrometheusCounterStore, counterStore)
	ctx = context.WithValue(ctx, pkgutils.CtxKeyPromCommonLabels, commonLabels)
	startedAt := time.Now()
	defer func() {
		counterStore.NumRequestsServed.With(commonLabels).Add(1.0)
		counterStore.ServedDurationMs.With(commonLabels).Add(float64(time.Since(startedAt).Milliseconds()))
	}()

	if err := handler.checkDomainRespondRange(pingRequest); err != nil {
		emitError(err)
		return
	}

	ipPreference := "ip"
	if pingRequest.PreferV6 != nil && *pingRequest.PreferV6 {
		ipPreference = "ip6"
	} else if pingRequest.PreferV4 != nil && *pingRequest.PreferV4 {
		ipPreference = "ip4"
	}
	lookupIP := func(host string, resolverEndpoint *string, family *pkghttpprobe.InetFamilyPreference) ([]net.IP, error) {
		preference := ipPreference
		if family != nil && *family != "" {
			preference = string(*family)
		}
		resolver := net.DefaultResolver
		if pingRequest.Resolver != nil && *pingRequest.Resolver != "" {
			resolver = pkgutils.NewCustomResolver(pingRequest.Resolver, 10*time.Second)
		}
		if resolverEndpoint != nil && *resolverEndpoint != "" {
			resolver = pkgutils.NewCustomResolver(resolverEndpoint, 10*time.Second)
		}
		return resolver.LookupIP(ctx, preference, host)
	}

	var probePinger pkgpinger.Pinger
	if pingRequest.L7PacketType != nil {
		switch *pingRequest.L7PacketType {
		case pkgpinger.L7ProtoDNS:
			dnsServers := make([]string, 0, len(pingRequest.DNSTargets))
			for _, target := range pingRequest.DNSTargets {
				dnsServerIP, err := pkgutils.GetHost(target.AddrPort)
				if err != nil {
					emitError(fmt.Errorf("failed to parse DNS server address: %w", err))
					return
				}
				if len(handler.RespondRange) > 0 && !pkgutils.CheckIntersectIP(dnsServerIP, handler.RespondRange) {
					emitError(fmt.Errorf("DNS server IP %s is not in the respond range", dnsServerIP.String()))
					return
				}
				dnsServers = append(dnsServers, target.AddrPort)
			}
			commonLabels[pkgmyprom.PromLabelTarget] = strings.Join(dnsServers, ",")
			probePinger = &pkgpinger.DNSPinger{Requests: pingRequest.DNSTargets, RateLimiter: handler.RateLimiter}
		case pkgpinger.L7ProtoHTTP:
			httpURLs := make([]string, 0, len(pingRequest.HTTPTargets))
			httpPinger := &pkgpinger.HTTPPinger{Requests: make([]pkghttpprobe.HTTPProbe, 0), RateLimiter: handler.RateLimiter}
			for _, target := range pingRequest.HTTPTargets {
				urlObject, err := url.Parse(target.URL)
				if err != nil {
					emitError(fmt.Errorf("failed to parse HTTP target: %w", err))
					return
				}
				host := urlObject.Hostname()
				if len(handler.DomainRespondRange) > 0 && net.ParseIP(host) == nil && !pkgutils.CheckDomainInRange(host, handler.DomainRespondRange) {
					emitError(fmt.Errorf("HTTP host does not match the domain respond range"))
					return
				}
				resolverEndpoint := pingRequest.Resolver
				if target.Resolver != nil && *target.Resolver != "" {
					resolverEndpoint = target.Resolver
				}
				if target.Resolver == nil || *target.Resolver == "" {
					target.Resolver = resolverEndpoint
				}
				if len(handler.RespondRange) > 0 {
					if target.Resolver != nil && *target.Resolver != "" {
						resolverIP := net.ParseIP(*target.Resolver)
						if resolverIP == nil {
							emitError(fmt.Errorf("resolver must be an IP address when respond range is enforced"))
							return
						}
						if !pkgutils.CheckIntersectIP(resolverIP, handler.RespondRange) {
							emitError(fmt.Errorf("resolver IP is not in the respond range"))
							return
						}
					}
					if target.IPPref == nil || *target.IPPref == "" {
						preference := pkghttpprobe.InetFamilyPreference(ipPreference)
						target.IPPref = &preference
					}
					ips, err := lookupIP(host, resolverEndpoint, target.IPPref)
					if err != nil {
						emitError(fmt.Errorf("failed to resolve HTTP target: %w", err))
						return
					}
					if !pkgutils.CheckIntersect(ips, handler.RespondRange) {
						emitError(fmt.Errorf("resolved HTTP target is not in the respond range"))
						return
					}
				}
				if target.ExtraHeaders == nil {
					target.ExtraHeaders = make(http.Header)
				}
				if target.ExtraHeaders.Get("User-Agent") == "" {
					target.ExtraHeaders.Set("User-Agent", "cloudping/1.0")
				}
				httpPinger.Requests = append(httpPinger.Requests, target)
				httpURLs = append(httpURLs, target.URL)
			}
			commonLabels[pkgmyprom.PromLabelTarget] = strings.Join(httpURLs, ",")
			probePinger = httpPinger
		default:
			emitError(fmt.Errorf("unsupported L7 probe type"))
			return
		}
	} else if pingRequest.L4PacketType != nil && *pingRequest.L4PacketType == pkgpinger.L4ProtoTCP {
		probePinger = &pkgpinger.TCPSYNPinger{
			PingRequest: pingRequest, RespondRange: handler.RespondRange,
			OnSent: func(ctx context.Context, srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, bytes int) {
				counterStore.NumBytesSent.With(commonLabels).Add(float64(bytes))
			},
			OnReceived: func(ctx context.Context, srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, bytes int) {
				counterStore.NumBytesReceived.With(commonLabels).Add(float64(bytes))
			},
			RateLimiter: handler.RateLimiter,
		}
	} else {
		onSent := func(ctx context.Context, request *pkgraw.ICMPSendRequest, reply *pkgraw.ICMPReceiveReply, peer string, bytes int) error {
			counterStore.NumBytesSent.With(commonLabels).Add(float64(bytes))
			return nil
		}
		onReceived := func(ctx context.Context, request *pkgraw.ICMPSendRequest, reply *pkgraw.ICMPReceiveReply, peer string, bytes int) error {
			counterStore.NumBytesReceived.With(commonLabels).Add(float64(bytes))
			return nil
		}
		firstTarget := ""
		if len(pingRequest.Targets) > 0 {
			firstTarget = pingRequest.Targets[0]
		}
		if _, _, err := net.ParseCIDR(firstTarget); err == nil {
			probePinger = &pkgpinger.SimpleBlockScanner{
				PingRequest: pingRequest, RespondRange: handler.RespondRange, OnSent: onSent, OnReceived: onReceived,
				RateLimiter: handler.RateLimiter, CommonLabels: &commonLabels, CounterStore: counterStore,
			}
		} else {
			probePinger = &pkgpinger.SimplePinger{
				PingRequest: pingRequest, RespondRange: handler.RespondRange,
				OnSent: onSent, OnReceived: onReceived, RateLimiter: handler.RateLimiter,
				CommonLabels: &commonLabels, CounterStore: counterStore,
			}
		}
	}
	if probePinger == nil {
		emitError(fmt.Errorf("no probe implementation was selected"))
		return
	}
	for event := range probePinger.Ping(ctx) {
		if event.Error != nil && event.Err == nil {
			message := event.Error.Error()
			event.Err = &message
		}
		if !emit(event) {
			return
		}
	}
}

func tcpRespondRangeHost(destination string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(destination))
	if err != nil || host == "" {
		return "", fmt.Errorf("invalid TCP destination %q: host:port is required", destination)
	}
	if port == "" {
		return "", fmt.Errorf("invalid TCP destination %q: port is required", destination)
	}
	for _, digit := range port {
		if digit < '0' || digit > '9' {
			return "", fmt.Errorf("invalid TCP destination %q: port must be numeric", destination)
		}
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return "", fmt.Errorf("invalid TCP destination %q: port must be between 1 and 65535", destination)
	}
	return host, nil
}

func (handler *PingHandler) checkDomainRespondRange(pingRequest *pkgpinger.SimplePingRequest) error {
	destinations := pingRequest.Targets
	if pingRequest.L4PacketType != nil && *pingRequest.L4PacketType == pkgpinger.L4ProtoTCP {
		destinations = make([]string, len(pingRequest.Targets))
		for index, destination := range pingRequest.Targets {
			host, err := tcpRespondRangeHost(destination)
			if err != nil {
				return err
			}
			destinations[index] = host
		}
	}
	if len(handler.DomainRespondRange) > 0 {
		for _, destination := range destinations {
			if net.ParseIP(destination) != nil {
				continue
			}
			if !slices.ContainsFunc(handler.DomainRespondRange, func(pattern regexp.Regexp) bool { return pattern.MatchString(destination) }) {
				return fmt.Errorf("domain %s does not match any pattern in the domain respond range", destination)
			}
		}
	}
	return nil
}
