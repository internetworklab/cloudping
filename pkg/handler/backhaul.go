package handler

import (
	"context"
	"log"
	"net"
	"strings"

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

// GetConnWithCapabilityForSubject finds a connected Agent backhaul visible to
// the Task owner. It is shared by the persistent Task executor and tests.
func GetConnWithCapabilityForSubject(connRegistry *pkgnodereg.ConnRegistry, from string, capability string, subject string) *pkgnodereg.ConnRegistryData {
	return GetConnWithCapabilitiesForSubject(connRegistry, from, subject, capability)
}

// GetConnWithCapabilitiesForSubject atomically matches every required
// capability before selecting a connected Agent visible to the Task owner.
func GetConnWithCapabilitiesForSubject(connRegistry *pkgnodereg.ConnRegistry, from string, subject string, capabilities ...string) *pkgnodereg.ConnRegistryData {
	if connRegistry == nil {
		return nil
	}
	expected := pkgnodereg.ConnectionAttributes{
		pkgnodereg.AttributeKeyNodeName:         from,
		pkgnodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion,
	}
	for _, capability := range capabilities {
		expected[capability] = "true"
	}
	regData, err := connRegistry.SearchConnectedByAttributesForSubject(expected, subject)
	if err != nil {
		log.Printf("Failed to search by attributes: %v", err)
		return nil
	}
	if regData == nil || regData.Backhaul == nil || !regData.Backhaul.Connected() {
		return nil
	}
	return regData
}

func NewRemotePinger(registration *pkgnodereg.ConnRegistryData, request pkgpinger.SimplePingRequest) (pkgpinger.Pinger, bool) {
	if registration == nil || registration.Backhaul == nil || !registration.Backhaul.Connected() {
		return nil, false
	}
	return &backhaul.RemotePinger{Peer: registration.Backhaul, Request: request}, true
}

// CheckRemotePingerPolicy applies the Agent's advertised response ranges before
// dispatching a persistent Task probe.
func CheckRemotePingerPolicy(ctx context.Context, regData *pkgnodereg.ConnRegistryData, target string, resolver *net.Resolver, outOfRangePolicy OutOfRespondRangePolicy) bool {
	if outOfRangePolicy == ORPolicyDeny && regData.Attributes[pkgnodereg.AttributeKeyRespondRange] != "" {
		respondRange := strings.Split(regData.Attributes[pkgnodereg.AttributeKeyRespondRange], ",")
		rangeCIDRs := make([]net.IPNet, 0)
		for _, rangeStr := range respondRange {
			rangeStr = strings.TrimSpace(rangeStr)
			if rangeStr == "" {
				continue
			}
			if _, network, err := net.ParseCIDR(rangeStr); err == nil && network != nil {
				rangeCIDRs = append(rangeCIDRs, *network)
			}
		}

		var destinations []net.IP
		var err error
		destinations, err = resolver.LookupIP(ctx, "ip", target)
		if err != nil {
			log.Printf("Failed to lookup IP for target %s: %v", target, err)
			destinations = make([]net.IP, 0)
		}
		if len(rangeCIDRs) > 0 && !pkgutils.CheckIntersect(destinations, rangeCIDRs) {
			log.Printf("Target %s is not in the respond range of node %+v which is %s", target, regData.NodeName, strings.Join(respondRange, ", "))
			log.Printf("Out of range target %s will not be assigned to a remote pinger because of the policy", target)
			return false
		}
	}
	return true
}
