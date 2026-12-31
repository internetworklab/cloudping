package command

import (
	"fmt"
	"net/http"
	"os"
	"time"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	pkgtuihandler "github.com/internetworklab/cloudping/pkg/tui/handler"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

// TUICmd starts the HTTP and email adapters around the shared Task CLI.
type TUICmd struct {
	ListenAddress            string                      `name:"listen-address" help:"Address to listen on." type:"string" default:":8084"`
	Authentication           pkgcli.AuthenticationMethod `name:"authentication" help:"Specify the authentication method to use, currently supported: none, cloudflare" default:"none"`
	PingResolver             string                      `name:"ping-resolver" help:"Deprecated: DNS resolution is configured on the Hub" default:"172.20.0.53:53"`
	UpstreamJWTSecretFromEnv string                      `name:"upstream-jwt-sec-env" help:"Environment variable containing the Hub Bearer token" default:"UPSTREAM_JWT_TOKEN"`
	UpstreamAPIPrefix        string                      `name:"upstream-api-prefix" help:"Hub root URL, including /api when behind a reverse proxy" default:"https://ping2.sh/api"`
	CloudflareTeamName       string                      `name:"cloudflare-team-name" help:"Cloudflare Team name"`
	CloudflareAUDEnv         string                      `name:"cloudflare-aud-env" help:"Environment variable containing the Cloudflare Access audience tag" default:""`
	TerminalWidth            int                         `name:"terminal-width" help:"Virtual terminal columns" default:"120"`
	TerminalHeight           int                         `name:"terminal-height" help:"Virtual terminal rows retained for the final frame" default:"120"`
	MaxExecutionTime         time.Duration               `name:"max-execution-time" help:"Maximum duration of one non-streaming command" default:"45s"`
}

func (cmd *TUICmd) Run(sharedCtx *pkgutils.GlobalSharedContext) error {
	if cmd.Authentication == pkgcli.AuthenticationMethodCloudflare {
		if cmd.CloudflareTeamName == "" {
			return fmt.Errorf("Cloudflare team name is required with Cloudflare authentication")
		}
		if os.Getenv(cmd.CloudflareAUDEnv) == "" {
			return fmt.Errorf("Cloudflare audience environment variable %s is not set", cmd.CloudflareAUDEnv)
		}
	}
	runner := &pkgcli.TaskBatchRunner{
		Root:   pkgcli.TaskCLICmd{HubURL: cmd.UpstreamAPIPrefix, TokenFromEnv: cmd.UpstreamJWTSecretFromEnv},
		Limits: pkgcli.BatchLimits{MaxExecutionTime: cmd.MaxExecutionTime},
	}
	cliHTTPHandler := &pkgtuihandler.CLIHandler{
		Runner: runner, GlobalSharedContext: sharedCtx,
		TerminalWidth: cmd.TerminalWidth, TerminalHeight: cmd.TerminalHeight,
	}
	emailCLIHTTPHandler := &pkgtuihandler.WithEmailHandler{Next: cliHTTPHandler}
	mux := http.NewServeMux()
	mux.Handle("/cli", cliHTTPHandler)
	mux.Handle("/mail", emailCLIHTTPHandler)

	var handler http.Handler = mux
	handler = cmd.authenticationHandler(handler)
	fmt.Printf("Starting HTTP server on %s\n", cmd.ListenAddress)
	return http.ListenAndServe(cmd.ListenAddress, handler)
}

func (cmd *TUICmd) authenticationHandler(next http.Handler) http.Handler {
	if cmd.Authentication == pkgcli.AuthenticationMethodCloudflare {
		return &pkghandler.WithCloudflareJWTValidate{
			CloudflareTeamName: cmd.CloudflareTeamName,
			CloudflareAUD:      os.Getenv(cmd.CloudflareAUDEnv),
			Origin:             next,
			PlainTextErrors:    true,
		}
	}
	return next
}
