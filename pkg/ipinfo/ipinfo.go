package ipinfo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

type IPInfoLiteResponse struct {
	ASN         *string `json:"asn,omitempty"`
	ASName      *string `json:"as_name,omitempty"`
	Country     *string `json:"country,omitempty"`
	CountryCode *string `json:"country_code,omitempty"`
}

type IPInfoAdapter struct {
	Token     *string
	APIPrefix string
	Name      string
}

func NewIPInfoAdapter(token *string, apiPrefix string, name string) (GeneralIPInfoAdapter, error) {
	return &IPInfoAdapter{Token: token, APIPrefix: apiPrefix, Name: name}, nil
}

func (adapter *IPInfoAdapter) getAPIPrefix() string {
	if adapter.APIPrefix != "" {
		return adapter.APIPrefix
	}
	return "https://api.ipinfo.io/lite"
}

func (adapter *IPInfoAdapter) GetIPInfo(ctx context.Context, ip string) (*BasicIPInfo, error) {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("invalid IPInfo query address: %w", err)
	}
	urlObj, err := url.Parse(strings.TrimRight(adapter.getAPIPrefix(), "/") + "/" + address.String())
	if err != nil {
		return nil, fmt.Errorf("invalid IPInfo API prefix")
	}
	if adapter.Token != nil && *adapter.Token != "" {
		values := url.Values{}
		values.Set("token", *adapter.Token)
		urlObj.RawQuery = values.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, urlObj.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create IPInfo request")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		// The URL may contain an API token; do not expose the transport error.
		return nil, fmt.Errorf("failed to invoke IPInfo query")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("IPInfo returned HTTP %d", response.StatusCode)
	}
	responseObject := new(IPInfoLiteResponse)
	if err := json.NewDecoder(io.LimitReader(response.Body, 1024*1024)).Decode(responseObject); err != nil {
		return nil, fmt.Errorf("failed to decode IPInfo response: %w", err)
	}
	basicInfo := new(BasicIPInfo)
	if responseObject.ASN != nil {
		basicInfo.ASN = *responseObject.ASN
	}
	if responseObject.ASName != nil {
		basicInfo.ISP = *responseObject.ASName
	}
	if responseObject.Country != nil && *responseObject.Country != "" {
		basicInfo.Location = *responseObject.Country
		basicInfo.Country = new(string)
		*basicInfo.Country = *responseObject.Country
	}
	if responseObject.CountryCode != nil && *responseObject.CountryCode != "" {
		basicInfo.ISO3166Alpha2 = new(string)
		*basicInfo.ISO3166Alpha2 = *responseObject.CountryCode
	}
	return basicInfo, nil
}

func (adapter *IPInfoAdapter) GetName() string {
	if adapter.Name != "" {
		return adapter.Name
	}
	return "ipinfo"
}
