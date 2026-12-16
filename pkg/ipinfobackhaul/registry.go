package ipinfobackhaul

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"sort"
	"sync"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
)

type registration struct {
	connectionKey string
	instanceName  string
	providerName  string
	peer          *Peer
}

type Registry struct {
	mu      sync.RWMutex
	entries map[string]*registration
}

func NewRegistry() *Registry {
	return &Registry{entries: make(map[string]*registration)}
}

func (registry *Registry) Register(connectionKey, instanceName, providerName string) error {
	if connectionKey == "" || instanceName == "" || providerName == "" {
		return fmt.Errorf("IPInfo instance and provider names are required")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if existing := registry.entries[connectionKey]; existing != nil {
		existing.instanceName = instanceName
		existing.providerName = providerName
		return nil
	}
	registry.entries[connectionKey] = &registration{
		connectionKey: connectionKey, instanceName: instanceName, providerName: providerName,
	}
	return nil
}

func (registry *Registry) Registered(connectionKey string) bool {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	return registry.entries[connectionKey] != nil
}

func (registry *Registry) Peer(connectionKey string) *Peer {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	if entry := registry.entries[connectionKey]; entry != nil {
		return entry.peer
	}
	return nil
}

func (registry *Registry) Attach(connectionKey string, peer *Peer) error {
	if peer == nil {
		return fmt.Errorf("IPInfo peer is required")
	}
	registry.mu.Lock()
	entry := registry.entries[connectionKey]
	if entry == nil {
		registry.mu.Unlock()
		return fmt.Errorf("IPInfo provider is not registered")
	}
	previous := entry.peer
	entry.peer = peer
	registry.mu.Unlock()
	if previous != nil && previous != peer {
		previous.Close()
	}
	return nil
}

func (registry *Registry) CloseConnection(connectionKey string) {
	registry.mu.Lock()
	entry := registry.entries[connectionKey]
	delete(registry.entries, connectionKey)
	registry.mu.Unlock()
	if entry != nil && entry.peer != nil {
		entry.peer.Close()
	}
}

func (registry *Registry) Shutdown() {
	registry.mu.Lock()
	entries := make([]*registration, 0, len(registry.entries))
	for key, entry := range registry.entries {
		entries = append(entries, entry)
		delete(registry.entries, key)
	}
	registry.mu.Unlock()
	for _, entry := range entries {
		if entry.peer != nil {
			entry.peer.Close()
		}
	}
}

func (registry *Registry) GetRegisteredAdapterNames() []string {
	registry.mu.RLock()
	unique := make(map[string]struct{})
	for _, entry := range registry.entries {
		unique[entry.providerName] = struct{}{}
	}
	registry.mu.RUnlock()
	names := make([]string, 0, len(unique))
	for name := range unique {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (registry *Registry) Count() int {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	return len(registry.entries)
}

func (registry *Registry) GetAdapter(name string) (ipinfo.GeneralIPInfoAdapter, error) {
	if name == "" {
		name = "auto"
	}
	return &balancedAdapter{registry: registry, name: name}, nil
}

type candidate struct {
	identity string
	peer     *Peer
}

func (registry *Registry) candidates(providerName string) []candidate {
	registry.mu.RLock()
	candidates := make([]candidate, 0)
	for _, entry := range registry.entries {
		if entry.providerName == providerName && entry.peer != nil && entry.peer.Connected() {
			candidates = append(candidates, candidate{
				identity: entry.connectionKey + "\x00" + entry.instanceName,
				peer:     entry.peer,
			})
		}
	}
	registry.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].identity < candidates[j].identity })
	return candidates
}

type balancedAdapter struct {
	registry *Registry
	name     string
}

func (adapter *balancedAdapter) GetName() string { return adapter.name }

func (adapter *balancedAdapter) GetIPInfo(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("invalid IPInfo query address: %w", err)
	}
	candidates := adapter.registry.candidates(adapter.name)
	if len(candidates) == 0 {
		return nil, ipinfo.ErrUnavailable
	}
	canonicalIP := address.String()
	best := 0
	bestScore := sha256.Sum256([]byte(adapter.name + "\x00" + canonicalIP + "\x00" + candidates[0].identity))
	for index := 1; index < len(candidates); index++ {
		score := sha256.Sum256([]byte(adapter.name + "\x00" + canonicalIP + "\x00" + candidates[index].identity))
		if bytes.Compare(score[:], bestScore[:]) > 0 {
			best = index
			bestScore = score
		}
	}
	// A failed call is deliberately not retried on another instance.
	return candidates[best].peer.Query(ctx, canonicalIP)
}
