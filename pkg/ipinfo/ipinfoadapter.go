package ipinfo

import (
	"context"
	"errors"
	"log"
	"math/rand"
)

var ErrUnavailable = errors.New("IPInfo provider is unavailable")

// ProviderError is returned only when a provider explicitly reports that its
// own lookup failed. Transport, deadline and not-found outcomes use other types.
type ProviderError struct{}

func (ProviderError) Error() string { return "IPInfo provider lookup failed" }

func IsProviderError(err error) bool {
	var providerErr ProviderError
	return errors.As(err, &providerErr)
}

type IPInfoProviderRegistry struct {
	registeredAdapters map[string]GeneralIPInfoAdapter
}

func NewIPInfoProviderRegistry() *IPInfoProviderRegistry {
	return &IPInfoProviderRegistry{
		registeredAdapters: make(map[string]GeneralIPInfoAdapter),
	}
}

func (reg *IPInfoProviderRegistry) RegisterAdapter(adapter GeneralIPInfoAdapter) {
	name := adapter.GetName()
	log.Printf("Registering IPInfoProvidier %s", name)
	reg.registeredAdapters[name] = adapter
}

func (reg *IPInfoProviderRegistry) GetAdapter(name string) (GeneralIPInfoAdapter, error) {
	if adapter, ok := reg.registeredAdapters[name]; ok {
		return adapter, nil
	}
	return nil, nil
}

func (reg *IPInfoProviderRegistry) GetRegisteredAdapterNames() []string {
	names := make([]string, 0)
	for name := range reg.registeredAdapters {
		names = append(names, name)
	}
	return names
}

type ExactLocation struct {
	Longitude, Latitude float64
}

func RandomLocation() *ExactLocation {
	randomLatitude := rand.Float64()*180 - 90
	randomLongitude := rand.Float64()*360 - 180

	return &ExactLocation{
		Longitude: randomLongitude,
		Latitude:  randomLatitude,
	}
}

type BasicIPInfo struct {
	ASN      string
	Location string
	ISP      string

	// country is optional,
	// note, this 'Country' field always means the country name, not the code
	Country *string

	// region is optional
	Region *string
	// city is optional
	City *string
	// exact location is optional
	Exact *ExactLocation

	// iso3166 alpha2 country code is optional
	ISO3166Alpha2 *string

	// RDNS is optional and is populated by the software Provider, never by agents.
	RDNS []string `json:"RDNS,omitempty"`
}

type GeneralIPInfoAdapter interface {
	// return ipinfo for the querying ip address
	GetIPInfo(ctx context.Context, ip string) (*BasicIPInfo, error)

	// return the name of the ipinfo adapter, although mostly there's only one adapter for each ipinfo provider
	GetName() string
}
