package command

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	pkgbothandlers "github.com/internetworklab/cloudping/pkg/bot/handlers"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

// BotCmd starts Telegram's thin, non-streaming adapter around the Task CLI.
type BotCmd struct {
	ListenAddress            string        `help:"Address to listen on." type:"string" default:":8083"`
	PublicEndpoint           string        `help:"Public endpoint of the bot." type:"string"`
	JWTAuthSecretFromEnv     string        `name:"jwt-auth-secret-from-env" help:"Environment variable containing the JWT signing secret" default:"JWT_SECRET"`
	JWTAuthSecretFromFile    string        `name:"jwt-auth-secret-from-file" help:"Path to a file containing the JWT signing secret"`
	JWTIssuerName            string        `name:"jwt-issuer-name" help:"Issuer written to signed JWT tokens" default:"globalping-hub"`
	TelegramWebhookSecretEnv string        `name:"tg-webhook-secret-env" help:"Environment variable containing the Telegram webhook secret" default:"TG_WS_SECRET"`
	TelegramBotSecretEnv     string        `name:"tg-bot-secret-env" help:"Environment variable containing the Telegram bot token" default:"TG_BOT_TOKEN"`
	PingResolver             string        `name:"ping-resolver" help:"Deprecated: DNS resolution is configured on the Hub" default:"172.20.0.53:53"`
	UpstreamJWTSecretFromEnv string        `name:"upstream-jwt-sec-env" help:"Environment variable containing the Hub Bearer token" default:"UPSTREAM_JWT_TOKEN"`
	UpstreamAPIPrefix        string        `name:"upstream-api-prefix" help:"Hub root URL, including /api when behind a reverse proxy" default:"https://ping2.sh/api"`
	TerminalWidth            int           `name:"terminal-width" help:"Virtual terminal columns" default:"100"`
	TerminalHeight           int           `name:"terminal-height" help:"Virtual terminal rows retained for the final frame" default:"256"`
	MaxExecutionTime         time.Duration `name:"max-execution-time" help:"Maximum duration of one non-streaming command" default:"45s"`
}

func requiredEnvironment(name string) (string, error) {
	if name == "" {
		return "", errors.New("environment variable name must not be empty")
	}
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("%s is not set", name)
	}
	return value, nil
}

func (cmd *BotCmd) Run(sharedCtx *pkgutils.GlobalSharedContext) error {
	secret, err := pkgcli.GetJWTSecret(cmd.JWTAuthSecretFromEnv, cmd.JWTAuthSecretFromFile)
	if err != nil {
		return fmt.Errorf("load JWT signing secret: %w", err)
	}
	botToken, err := requiredEnvironment(cmd.TelegramBotSecretEnv)
	if err != nil {
		return fmt.Errorf("load Telegram bot token: %w", err)
	}
	webhookSecret, err := requiredEnvironment(cmd.TelegramWebhookSecretEnv)
	if err != nil {
		return fmt.Errorf("load Telegram webhook secret: %w", err)
	}
	if cmd.PublicEndpoint == "" {
		return errors.New("public endpoint is not set")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b, err := bot.New(botToken, bot.WithWebhookSecretToken(webhookSecret))
	if err != nil {
		return fmt.Errorf("create Telegram bot: %w", err)
	}
	ok, err := b.SetWebhook(ctx, &bot.SetWebhookParams{URL: cmd.PublicEndpoint, SecretToken: webhookSecret})
	if err != nil {
		return fmt.Errorf("set Telegram webhook: %w", err)
	}
	if !ok {
		return errors.New("set Telegram webhook was rejected")
	}
	// Leave the webhook registered on shutdown. During a rolling restart the
	// successor may already own it; deleting it here would disable the successor.
	runner := &pkgcli.TaskBatchRunner{
		Root:   pkgcli.TaskCLICmd{HubURL: cmd.UpstreamAPIPrefix, TokenFromEnv: cmd.UpstreamJWTSecretFromEnv},
		Limits: pkgcli.BatchLimits{MaxExecutionTime: cmd.MaxExecutionTime},
	}
	commandHandler := &pkgbothandlers.CommandHandler{
		Runner: runner, TerminalWidth: cmd.TerminalWidth, TerminalHeight: cmd.TerminalHeight,
	}
	uptimeHandler := &pkgbothandlers.UptimeHandler{StartedAt: time.Now()}
	versionHandler := &pkgbothandlers.VersionHandler{Version: sharedCtx.BuildVersion}
	tokenHandler := &pkgbothandlers.JWTHandler{Secret: secret, Issuer: cmd.JWTIssuerName}

	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/start`), pkgbothandlers.HandleStart)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/ping`), commandHandler.HandlePing)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/(trace|traceroute)`), commandHandler.HandleTraceroute)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/dns`), commandHandler.HandleDNS)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/uptime`), uptimeHandler.HandleUptime)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/token`), tokenHandler.HandleToken)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/version`), versionHandler.HandleVersion)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/probe`), pkgbothandlers.HandleUnsupportedProbe)
	b.RegisterHandlerRegexp(bot.HandlerTypeMessageText, regexp.MustCompile(`^/list`), commandHandler.HandleList)
	b.RegisterHandlerRegexp(bot.HandlerTypeCallbackQueryData, regexp.MustCompile(`^(ping_location_|trace_location_|probe_cancel$)`), pkgbothandlers.HandleLegacyCallback)

	if _, err := b.SetMyCommands(ctx, &bot.SetMyCommandsParams{Commands: []models.BotCommand{
		{Command: "/start", Description: "Start the bot"},
		{Command: "/ping", Description: "Usage: /ping " + commandHandler.GetPingUsage()},
		{Command: "/trace", Description: "Usage: /trace " + commandHandler.GetTracerouteUsage()},
		{Command: "/traceroute", Description: "Usage: /traceroute " + commandHandler.GetTracerouteUsage()},
		{Command: "/dns", Description: "Usage: /dns " + commandHandler.GetDNSUsage()},
		{Command: "/version", Description: "Show build version information"},
		{Command: "/list", Description: "List available sources"},
		{Command: "/uptime", Description: "Show bot uptime"},
	}}); err != nil {
		return fmt.Errorf("publish Telegram commands: %w", err)
	}

	listener, err := net.Listen("tcp", cmd.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cmd.ListenAddress, err)
	}
	server := &http.Server{Handler: b.WebhookHandler(), ReadHeaderTimeout: 10 * time.Second}
	serverErr := make(chan error, 1)
	go func() {
		log.Printf("Telegram webhook listening on %s", listener.Addr())
		serverErr <- server.Serve(listener)
	}()
	go b.StartWebhook(ctx)

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shut down Telegram webhook: %w", err)
		}
		return nil
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve Telegram webhook: %w", err)
		}
		return nil
	}
}
