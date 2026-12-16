package main

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"strings"

	"embed"

	"github.com/alecthomas/kong"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/joho/godotenv"
)

//go:embed all:*
var buildVersionFiles embed.FS

func embeddedBuildVersionText() []byte {
	raw, err := buildVersionFiles.ReadFile(".version.txt")
	if err != nil {
		return nil
	}
	return raw
}

var CLI struct {
	Agent  pkgcli.AgentCmd        `cmd:"agent"`
	Hub    pkgcli.HubCmd          `cmd:"hub"`
	IPInfo pkgcli.IPInfoCmd       `cmd:"ipinfo" name:"ipinfo" help:"Register or query software IPInfo providers"`
	Config pkgcli.ConfigCmd       `cmd:"config" help:"Manage MongoDB-backed hub configuration"`
	CLI    pkgcli.TaskCLICmd      `cmd:"cli" help:"Run familiar network tools backed by persistent CloudPing tasks"`
	Bot    pkgcli.BotCmd          `cmd:"bot" help:"Serve as a Telegram bot to respond user's requests"`
	Jwt    pkgcli.JWTCommand      `cmd:"jwt" help:"Manage JWT tokens"`
	Tui    pkgcli.TUICmd          `cmd:"tui" help:"Text-based UI HTTP Handler"`
	MCP    pkgcli.MCPServerCmd    `cmd:"mcp" help:"Serve as an MCP server"`
	Web    pkgcli.WebAuthProxyCmd `cmd:"web" help:"Serve as an HTTP auth proxy that transparently pass the request to the upstream or redirect the user back to the login page"`
}

func main() {
	envLoaded := false
	var envErr error
	if _, err := os.Stat(".env"); err == nil {
		envLoaded = true
		envErr = godotenv.Load()
	}

	buildVersion, err := pkgutils.NewBuildVersion(embeddedBuildVersionText())
	if err != nil && buildVersion == nil {
		log.Fatalf("failed to parse build version: %v", err)
	}
	versionJ, _ := json.Marshal(buildVersion)

	ctx := kong.Parse(&CLI)
	if strings.HasPrefix(ctx.Command(), "cli") && !CLI.CLI.Debug {
		log.SetOutput(io.Discard)
	}
	ctx.FatalIfErrorf(envErr, "Error loading .env file")
	if envLoaded {
		log.Println("Loading .env file")
	}
	log.Printf("version: %s", string(versionJ))

	sharedCtx := &pkgutils.GlobalSharedContext{
		BuildVersion: buildVersion,
	}
	err = ctx.Run(sharedCtx, &CLI.CLI)
	ctx.FatalIfErrorf(err)
}
