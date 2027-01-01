package handlers

import (
	"context"
	"log"
	"strings"
	"unicode/utf16"

	telegram "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

const (
	telegramMaxMessageRunes = 4096
	defaultTerminalWidth    = 100
	defaultTerminalHeight   = 256
)

// CommandHandler is the complete Telegram measurement adapter: Telegram text
// in, one final plain-text terminal frame out.
type CommandHandler struct {
	Runner         *pkgcli.TaskBatchRunner
	TerminalWidth  int
	TerminalHeight int
}

func (handler *CommandHandler) terminal() (*pkgcli.VirtualTerminal, error) {
	width, height := handler.TerminalWidth, handler.TerminalHeight
	if width <= 0 {
		width = defaultTerminalWidth
	}
	if height <= 0 {
		height = defaultTerminalHeight
	}
	return pkgcli.NewVirtualTerminal(width, height)
}

func commandArgs(message *models.Message) []string {
	if message == nil {
		return nil
	}
	parts := strings.Fields(message.Text)
	if len(parts) < 2 {
		return nil
	}
	return parts[1:]
}

func (handler *CommandHandler) execute(ctx context.Context, message *models.Message, command pkgcli.BatchCommand) string {
	if handler.Runner == nil {
		return "Error: Task CLI runner is not configured"
	}
	terminal, err := handler.terminal()
	if err != nil {
		return "Error: " + err.Error()
	}
	runErr := handler.Runner.Run(ctx, command, commandArgs(message), terminal)
	frame := terminal.LatestFrame()
	if runErr != nil {
		if frame != "" {
			frame += "\n\n"
		}
		frame += "Error: " + runErr.Error()
	}
	if frame == "" {
		return "(no output)"
	}
	return frame
}

func truncateTelegramText(text string, maximum int) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	runes := []rune(text)
	if maximum <= 0 {
		return ""
	}
	if len(runes) <= maximum && telegramUTF16Length(text) <= maximum {
		return text
	}
	suffix := []rune("\n... [output truncated]")
	if maximum <= len(suffix) {
		return string(suffix[:maximum])
	}
	suffixText := string(suffix)
	budget := maximum - len(suffix)
	end := 0
	utf16Units := 0
	for index, r := range runes {
		if index >= budget {
			break
		}
		units := 1
		if r > 0xFFFF {
			units = 2
		}
		if utf16Units+units > budget {
			break
		}
		utf16Units += units
		end = index + 1
	}
	return string(runes[:end]) + suffixText
}

func prepareTelegramText(text string) string {
	text = pkgutils.SanitizePlainText(text)
	if strings.TrimSpace(text) == "" {
		text = "(no output)"
	}
	return truncateTelegramText(text, telegramMaxMessageRunes)
}

func telegramUTF16Length(text string) int {
	return len(utf16.Encode([]rune(text)))
}

func plainTextMessageParams(chatID int64, replyToMessageID int, text string) *telegram.SendMessageParams {
	text = prepareTelegramText(text)
	params := &telegram.SendMessageParams{
		ChatID: chatID,
		Text:   text,
		Entities: []models.MessageEntity{{
			Type: models.MessageEntityTypePre, Offset: 0, Length: telegramUTF16Length(text),
		}},
	}
	if replyToMessageID > 0 {
		params.ReplyParameters = &models.ReplyParameters{ChatID: chatID, MessageID: replyToMessageID}
	}
	return params
}

func sendPlainText(ctx context.Context, b *telegram.Bot, chatID int64, replyToMessageID int, text string) {
	params := plainTextMessageParams(chatID, replyToMessageID, text)
	if _, err := b.SendMessage(ctx, params); err != nil {
		log.Printf("failed to send Telegram message: %v", err)
	}
}

func (handler *CommandHandler) handle(ctx context.Context, b *telegram.Bot, update *models.Update, command pkgcli.BatchCommand) {
	if update == nil || update.Message == nil {
		return
	}
	LogCommand(update, update.Message.Text)
	text := handler.execute(ctx, update.Message, command)
	sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, text)
}

func (handler *CommandHandler) HandlePing(ctx context.Context, b *telegram.Bot, update *models.Update) {
	handler.handle(ctx, b, update, pkgcli.BatchCommandPing)
}

func (handler *CommandHandler) HandleTraceroute(ctx context.Context, b *telegram.Bot, update *models.Update) {
	handler.handle(ctx, b, update, pkgcli.BatchCommandTraceroute)
}

func (handler *CommandHandler) HandleDNS(ctx context.Context, b *telegram.Bot, update *models.Update) {
	handler.handle(ctx, b, update, pkgcli.BatchCommandDNS)
}

func (handler *CommandHandler) HandleList(ctx context.Context, b *telegram.Bot, update *models.Update) {
	handler.handle(ctx, b, update, pkgcli.BatchCommandSources)
}

func HandleUnsupportedProbe(ctx context.Context, b *telegram.Bot, update *models.Update) {
	if update == nil || update.Message == nil {
		return
	}
	text := "The /probe command is no longer supported. Use /ping, /traceroute or /dns."
	sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, text)
}

func (handler *CommandHandler) GetPingUsage() string {
	return "[--source NODE] [-4|-6] [--icmp|--udp|--tcp] [-c COUNT] TARGET (TCP uses HOST:PORT; count is bounded)"
}

func (handler *CommandHandler) GetTracerouteUsage() string {
	return "[--source NODE] [-4|-6] [-c ROUNDS] [--max-hops N] TARGET"
}

func (handler *CommandHandler) GetDNSUsage() string {
	return "[--source NODE] [--query-type TYPE] [--dns-transport TRANSPORT] --resolver RESOLVER [--server-name RESOLVER=NAME] [-c COUNT] TARGET (bounded)"
}
