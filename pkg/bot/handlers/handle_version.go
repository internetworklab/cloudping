package handlers

import (
	"context"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type VersionHandler struct {
	Version *pkgutils.BuildVersion
}

func formatBuildVersion(version *pkgutils.BuildVersion) string {
	if version == nil {
		return "Build version: unavailable"
	}
	lines := make([]string, 0, 4)
	if version.HEAD != nil {
		lines = append(lines, "HEAD: "+*version.HEAD)
	}
	if len(version.Tags) > 0 {
		lines = append(lines, "tags: "+strings.Join(version.Tags, " "))
	}
	if version.Branch != nil {
		lines = append(lines, "branch: "+*version.Branch)
	}
	if version.BuildDate != nil {
		lines = append(lines, "buildDate: "+version.BuildDate.UTC().Format(time.RFC3339))
	}
	if len(lines) == 0 {
		if raw := strings.TrimSpace(string(version.Raw())); raw != "" {
			return raw
		}
		return "Build version: unavailable"
	}
	return strings.Join(lines, "\n")
}

func (handler *VersionHandler) HandleVersion(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update == nil || update.Message == nil {
		return
	}
	sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, formatBuildVersion(handler.Version))
}
