package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const maxCLICommandBytes = 64 * 1024

// CLICtx carries only the request-scoped values needed by the version adapter.
type CLICtx struct {
	ResponseWriter      http.ResponseWriter
	Request             *http.Request
	GlobalSharedContext *pkgutils.GlobalSharedContext
}

// CLIHandler adapts HTTP commands to the shared Task CLI batch runner.
type CLIHandler struct {
	Runner              *pkgcli.TaskBatchRunner
	GlobalSharedContext *pkgutils.GlobalSharedContext
	TerminalWidth       int
	TerminalHeight      int
}

func (handler *CLIHandler) getCLIArgsFromRawBody(w http.ResponseWriter, r *http.Request) ([]string, error) {
	defer r.Body.Close()
	body := http.MaxBytesReader(w, r.Body, maxCLICommandBytes)
	rawBody, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(rawBody)), nil
}

func (handler *CLIHandler) getCLIArgsAnyway(w http.ResponseWriter, r *http.Request) ([]string, error) {
	ctx := r.Context()
	parsedMailAny := ctx.Value(CtxKeyWithEmailParsedEmail)
	if parsedMailAny != nil {
		parsedMail := parsedMailAny.(*ParsedEmail)
		return parsedMail.Args, nil
	}
	parsedCLIArgs, err := handler.getCLIArgsFromRawBody(w, r)
	if err != nil {
		return nil, err
	}
	if len(parsedCLIArgs) > 0 {
		return parsedCLIArgs, nil
	}
	return nil, errors.New("no cli args were parsed")
}

func batchCommand(args []string) (pkgcli.BatchCommand, []string, error) {
	if len(args) == 0 {
		return "", nil, errors.New("command is required")
	}
	switch args[0] {
	case "ping":
		return pkgcli.BatchCommandPing, args[1:], nil
	case "traceroute", "trace", "mtr":
		return pkgcli.BatchCommandTraceroute, args[1:], nil
	case "dns":
		return pkgcli.BatchCommandDNS, args[1:], nil
	case "list":
		return pkgcli.BatchCommandSources, args[1:], nil
	case "sources":
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			return pkgcli.BatchCommandSources, []string{"--help"}, nil
		}
		if len(args) < 2 || (args[1] != "ls" && args[1] != "list") {
			return "", nil, errors.New("sources requires the ls subcommand")
		}
		return pkgcli.BatchCommandSources, args[2:], nil
	default:
		return "", nil, fmt.Errorf("unsupported command %q; use ping, traceroute, dns, list or version", args[0])
	}
}

func (handler *CLIHandler) terminal() (*pkgcli.VirtualTerminal, error) {
	width, height := handler.TerminalWidth, handler.TerminalHeight
	if width <= 0 {
		width = 120
	}
	if height <= 0 {
		height = 120
	}
	return pkgcli.NewVirtualTerminal(width, height)
}

func writeFrame(w http.ResponseWriter, status int, frame string, runErr error) {
	if runErr != nil {
		if frame != "" {
			frame += "\n\n"
		}
		frame += "Error: " + runErr.Error()
	}
	if frame == "" {
		frame = "(no output)"
	}
	frame = pkgutils.SanitizePlainText(frame)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, frame)
}

// ServeHTTP buffers all terminal output in memory and writes at most one HTTP
// response after the shared CLI execution has completely finished.
func (handler *CLIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cliArgs, err := handler.getCLIArgsAnyway(w, r)
	if err != nil {
		writeErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	if cliArgs[0] == "version" {
		if len(cliArgs) > 1 {
			if len(cliArgs) == 2 && (cliArgs[1] == "--help" || cliArgs[1] == "-h") {
				writeFrame(w, http.StatusOK, "Usage: version", nil)
				return
			}
			writeErrorResponse(w, "version takes no arguments", http.StatusBadRequest)
			return
		}
		cmd := &VersionCMD{}
		globalCtx := &CLICtx{ResponseWriter: w, Request: r, GlobalSharedContext: handler.GlobalSharedContext}
		if err := cmd.Run(globalCtx); err != nil {
			log.Printf("tui version error: %v", err)
		}
		return
	}
	if cliArgs[0] == "help" || cliArgs[0] == "--help" || cliArgs[0] == "-h" {
		writeFrame(w, http.StatusOK, "Usage:\n  ping [flags] TARGET (use --tcp with HOST:PORT)\n  traceroute [flags] TARGET\n  dns [flags] --resolver RESOLVER TARGET\n  list\n  sources ls\n  version", nil)
		return
	}
	command, args, err := batchCommand(cliArgs)
	if err != nil {
		writeErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	if handler.Runner == nil {
		writeErrorResponse(w, "Task CLI runner is not configured", http.StatusInternalServerError)
		return
	}
	terminal, err := handler.terminal()
	if err != nil {
		writeErrorResponse(w, err.Error(), http.StatusInternalServerError)
		return
	}
	runErr := handler.Runner.Run(r.Context(), command, args, terminal)
	if runErr != nil {
		var usageErr *pkgcli.BatchUsageError
		if errors.As(runErr, &usageErr) {
			writeErrorResponse(w, runErr.Error(), http.StatusBadRequest)
			return
		}
		status := http.StatusBadGateway
		if errors.Is(runErr, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeFrame(w, status, terminal.LatestFrame(), runErr)
		return
	}
	writeFrame(w, http.StatusOK, terminal.LatestFrame(), nil)
}
