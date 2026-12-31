package handlers

import (
	"context"
	"fmt"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

type UptimeHandler struct {
	StartedAt time.Time
}

func (handler *UptimeHandler) HandleUptime(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message != nil {
		startedAt := handler.StartedAt
		uptime := time.Since(startedAt)
		txt := fmt.Sprintf("Started at: %s\nUptime: %s", startedAt.Format(time.RFC3339), uptime.String())
		sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, txt)
	}
}
