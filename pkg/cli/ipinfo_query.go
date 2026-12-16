package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

type IPInfoQueryCmd struct {
	HubURL       string        `name:"hub-url" env:"CLOUDPING_HUB_URL" help:"Hub HTTP(S) root URL"`
	TokenFromEnv string        `name:"token-from-env" help:"Environment variable containing the Hub JWT" default:"JWT_TOKEN"`
	Provider     string        `name:"provider" help:"Logical IPInfo provider group" default:"auto"`
	Timeout      time.Duration `name:"timeout" default:"5s" help:"Whole manual query timeout"`
	IPs          []string      `arg:"" name:"ip" help:"IP address to query; repeat for multiple addresses"`
	httpClient   *http.Client
}

func (cmd *IPInfoQueryCmd) resolvedHubURL() string {
	if cmd.HubURL != "" {
		return cmd.HubURL
	}
	if hubURL := os.Getenv("CLOUDPING_HUB_URL"); hubURL != "" {
		return hubURL
	}
	return "http://127.0.0.1:8082"
}

func (cmd *IPInfoQueryCmd) Run() error {
	return runWithSignals(func(ctx context.Context) error {
		return cmd.RunWithClient(ctx, cmd.httpClient, os.Stdout)
	})
}

func (cmd *IPInfoQueryCmd) RunWithClient(ctx context.Context, client *http.Client, out io.Writer) error {
	if len(cmd.IPs) == 0 {
		return fmt.Errorf("at least one IP address is required")
	}
	if cmd.Timeout < 0 {
		return fmt.Errorf("query timeout cannot be negative")
	}
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}
	provider := cmd.Provider
	if provider == "" {
		provider = autoProviderName
	}
	endpoint, err := url.Parse(cmd.resolvedHubURL())
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" {
		return fmt.Errorf("hub URL must be an absolute http(s) URL")
	}
	if endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.User != nil {
		return fmt.Errorf("hub URL cannot contain query, fragment or userinfo")
	}
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/ip-query/query"
	query := endpoint.Query()
	query.Set("provider", provider)
	for _, value := range cmd.IPs {
		address, err := netip.ParseAddr(value)
		if err != nil {
			return fmt.Errorf("invalid query IP %q: %w", value, err)
		}
		query.Add("ip", address.String())
	}
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return err
	}
	tokenEnv := cmd.TokenFromEnv
	if tokenEnv == "" {
		tokenEnv = "JWT_TOKEN"
	}
	if token := os.Getenv(tokenEnv); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("query Hub IPInfo API: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if message := strings.TrimSpace(string(body)); message != "" {
			return fmt.Errorf("hub returned HTTP %d: %s", response.StatusCode, message)
		}
		return fmt.Errorf("hub returned HTTP %d", response.StatusCode)
	}
	decoder := json.NewDecoder(response.Body)
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("decode Hub IPInfo response: %w", err)
		}
		if _, err := out.Write(append(raw, '\n')); err != nil {
			return err
		}
	}
}
