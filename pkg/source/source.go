// Package source exposes the schedulable vantage-point view consumed by v1 clients.
package source

import (
	"context"
	"sort"
	"time"

	"github.com/internetworklab/cloudping/pkg/nodereg"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type Info struct {
	SourceID      string     `json:"source_id"`
	NodeName      string     `json:"node_name"`
	CountryCode   string     `json:"country_code,omitempty"`
	City          string     `json:"city,omitempty"`
	ASN           string     `json:"asn,omitempty"`
	ISP           string     `json:"isp,omitempty"`
	Capabilities  []string   `json:"capabilities"`
	ConnectedAt   *time.Time `json:"connected_at,omitempty"`
	RegisteredAt  *time.Time `json:"registered_at,omitempty"`
	LastHeartbeat *time.Time `json:"last_heartbeat,omitempty"`
}

type Page struct {
	Items []Info `json:"items"`
}

type Provider interface {
	List(ctx context.Context) ([]Info, error)
}

type StaticProvider []Info

func (p StaticProvider) List(ctx context.Context) ([]Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items := append([]Info(nil), p...)
	sort.Slice(items, func(i, j int) bool { return items[i].NodeName < items[j].NodeName })
	return items, nil
}

type RegistryProvider struct {
	Registry             *nodereg.ConnRegistry
	RequireLivenessCheck bool
}

func unixTime(seconds uint64) *time.Time {
	if seconds == 0 {
		return nil
	}
	value := time.Unix(int64(seconds), 0).UTC()
	return &value
}

func optionalUnixTime(seconds *uint64) *time.Time {
	if seconds == nil {
		return nil
	}
	return unixTime(*seconds)
}

var capabilityChecks = []struct {
	attribute string
	name      string
}{
	{nodereg.AttributeKeyPingCapability, "ping"},
	{nodereg.AttributeKeyDNSProbeCapability, "dns"},
	{nodereg.AttributeKeyHTTPProbeCapability, "http"},
	{nodereg.AttributeKeySupportUDP, "udp"},
	{nodereg.AttributeKeySupportTCP, "tcp"},
	{nodereg.AttributeKeySupportPMTU, "pmtu"},
}

func capabilities(attributes nodereg.ConnectionAttributes) []string {
	result := make([]string, 0, len(capabilityChecks))
	for _, check := range capabilityChecks {
		if attributes[check.attribute] == "true" {
			result = append(result, check.name)
		}
	}
	return result
}

func mergeCapabilities(current, additional []string) []string {
	present := make(map[string]bool, len(current)+len(additional))
	for _, capability := range current {
		present[capability] = true
	}
	for _, capability := range additional {
		present[capability] = true
	}
	merged := make([]string, 0, len(present))
	for _, check := range capabilityChecks {
		if present[check.name] {
			merged = append(merged, check.name)
		}
	}
	return merged
}

func (p *RegistryProvider) List(ctx context.Context) ([]Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p == nil || p.Registry == nil {
		return []Info{}, nil
	}
	var nodes map[string]*nodereg.ConnRegistryData
	if p.RequireLivenessCheck {
		nodes = p.Registry.DumpLive()
	} else {
		nodes = p.Registry.Dump()
	}
	subject, _ := ctx.Value(pkgutils.CtxKeySubjectId).(string)
	keys := make([]string, 0, len(nodes))
	for key := range nodes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	items := make([]Info, 0, len(nodes))
	indexes := make(map[string]int, len(nodes))
	for _, key := range keys {
		node := nodes[key]
		if node == nil || !node.VisibleTo(subject) || node.NodeName == nil || *node.NodeName == "" {
			continue
		}
		name := *node.NodeName
		attributes := node.Attributes
		if index, ok := indexes[name]; ok {
			items[index].Capabilities = mergeCapabilities(items[index].Capabilities, capabilities(attributes))
			continue
		}
		indexes[name] = len(items)
		items = append(items, Info{
			SourceID: name, NodeName: name,
			CountryCode: attributes[nodereg.AttributeKeyCountryCode], City: attributes[nodereg.AttributeKeyCityName],
			ASN: attributes[nodereg.AttributeKeyASN], ISP: attributes[nodereg.AttributeKeyISP],
			Capabilities: capabilities(attributes), ConnectedAt: unixTime(node.ConnectedAt),
			RegisteredAt: optionalUnixTime(node.RegisteredAt), LastHeartbeat: optionalUnixTime(node.LastHeartbeat),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].NodeName < items[j].NodeName })
	return items, nil
}
