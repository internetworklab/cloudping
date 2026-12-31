// Package ipinfoprovider assembles software-defined IPInfo lookup services.
package ipinfoprovider

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
)

type Service struct {
	Adapter  ipinfo.GeneralIPInfoAdapter
	Resolver *net.Resolver
}

type adapterResult struct {
	info *ipinfo.BasicIPInfo
	err  error
}

type rdnsResult struct {
	names []string
}

func cloneInfo(info *ipinfo.BasicIPInfo) *ipinfo.BasicIPInfo {
	if info == nil {
		return nil
	}
	cloned := *info
	if info.Country != nil {
		value := *info.Country
		cloned.Country = &value
	}
	if info.Region != nil {
		value := *info.Region
		cloned.Region = &value
	}
	if info.City != nil {
		value := *info.City
		cloned.City = &value
	}
	if info.ISO3166Alpha2 != nil {
		value := *info.ISO3166Alpha2
		cloned.ISO3166Alpha2 = &value
	}
	if info.Exact != nil {
		value := *info.Exact
		cloned.Exact = &value
	}
	cloned.RDNS = append([]string(nil), info.RDNS...)
	return &cloned
}

func (service *Service) Lookup(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("invalid IPInfo query address: %w", err)
	}
	if service == nil || service.Adapter == nil {
		return nil, fmt.Errorf("IPInfo adapter is not configured")
	}
	queryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	adapterCh := make(chan adapterResult, 1)
	go func() {
		info, err := service.Adapter.GetIPInfo(queryCtx, address.String())
		adapterCh <- adapterResult{info: info, err: err}
	}()
	var rdnsCh chan rdnsResult
	if service.Resolver != nil {
		rdnsCh = make(chan rdnsResult, 1)
		go func() {
			// PTR absence and resolver failures are ordinary missing enrichment,
			// not provider execution failures.
			names, _ := service.Resolver.LookupAddr(queryCtx, address.String())
			rdnsCh <- rdnsResult{names: names}
		}()
	}
	var info *ipinfo.BasicIPInfo
	var names []string
	for adapterCh != nil || rdnsCh != nil {
		select {
		case <-queryCtx.Done():
			return nil, queryCtx.Err()
		case result := <-adapterCh:
			adapterCh = nil
			if result.err != nil {
				return nil, result.err
			}
			info = result.info
		case result := <-rdnsCh:
			rdnsCh = nil
			names = result.names
		}
	}
	if err := queryCtx.Err(); err != nil {
		return nil, err
	}
	if info == nil && len(names) == 0 {
		return nil, nil
	}
	info = cloneInfo(info)
	if info == nil {
		info = &ipinfo.BasicIPInfo{}
	}
	if service.Resolver != nil {
		info.RDNS = append([]string(nil), names...)
	}
	return info, nil
}
