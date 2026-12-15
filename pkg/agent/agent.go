// Package agent provides the single construction path for resident and
// short-lived software-defined agents. Lifecycle and deployment parameters
// differ; registration, signaling, data-plane and probe behavior do not.
package agent

import (
	"fmt"
	"net"
	"regexp"

	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	pkgnodereg "github.com/internetworklab/cloudping/pkg/nodereg"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
)

func BaseAttributes(nodeName string) pkgnodereg.ConnectionAttributes {
	return pkgnodereg.ConnectionAttributes{
		pkgnodereg.AttributeKeyNodeName: nodeName, pkgnodereg.AttributeKeyPingCapability: "true",
		pkgnodereg.AttributeKeyLivenessCheck: "true", pkgnodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion,
	}
}

func DefaultAttributes(nodeName string) pkgnodereg.ConnectionAttributes {
	attributes := BaseAttributes(nodeName)
	attributes[pkgnodereg.AttributeKeySupportUDP] = "true"
	attributes[pkgnodereg.AttributeKeySupportTCP] = "true"
	attributes[pkgnodereg.AttributeKeySupportPMTU] = "true"
	attributes[pkgnodereg.AttributeKeyDNSProbeCapability] = "true"
	attributes[pkgnodereg.AttributeKeyHTTPProbeCapability] = "true"
	return attributes
}

// New validates and initializes a software agent. Both CLI and `globalping
// agent` call this constructor with the same nodereg implementation.
func New(registration *pkgnodereg.NodeRegistrationAgent) (*pkgnodereg.NodeRegistrationAgent, error) {
	if registration == nil {
		return nil, fmt.Errorf("agent registration is required")
	}
	if registration.NodeAttributes == nil {
		registration.NodeAttributes = DefaultAttributes(registration.NodeName)
	} else {
		required := map[string]string{
			pkgnodereg.AttributeKeyNodeName:         registration.NodeName,
			pkgnodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion,
		}
		for key, value := range required {
			if _, present := registration.NodeAttributes[key]; !present {
				registration.NodeAttributes[key] = value
			}
		}
	}
	if err := registration.Init(); err != nil {
		return nil, err
	}
	return registration, nil
}

type LocalProbeConfig struct {
	IPInfoReg             *pkgipinfo.IPInfoProviderRegistry
	RespondRange          []net.IPNet
	DomainRespondRange    []regexp.Regexp
	HTTPProbeAdditionalCA []string
	RateLimiter           pkgratelimit.RateLimiter
	CounterStore          *pkgmyprom.CounterStore
}

func NewLocalProbeRunner(config LocalProbeConfig) backhaul.ProbeRunner {
	if config.IPInfoReg == nil {
		config.IPInfoReg = pkgipinfo.NewIPInfoProviderRegistry()
	}
	if config.CounterStore == nil {
		config.CounterStore = pkgmyprom.NewCounterStore()
	}
	return &pkghandler.PingHandler{
		IPInfoReg: config.IPInfoReg, RespondRange: config.RespondRange, DomainRespondRange: config.DomainRespondRange,
		HTTPProbeAdditionalCA: config.HTTPProbeAdditionalCA, RateLimiter: config.RateLimiter, CounterStore: config.CounterStore,
	}
}
