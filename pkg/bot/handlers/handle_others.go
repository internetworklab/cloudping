package handlers

import (
	"context"
	"log"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func HandleStart(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message != nil {
		if update.Message.Chat.Type == models.ChatTypePrivate {
			sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, "Already started!")
		}
	}
}

// HandleLegacyCallback explains old location/cancel buttons instead of leaving
// them apparently unresponsive after the non-streaming rewrite.
func HandleLegacyCallback(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update == nil || update.CallbackQuery == nil {
		return
	}
	if _, err := b.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{
		CallbackQueryID: update.CallbackQuery.ID,
		Text:            "This button is from an older command. Please send a new /ping, /traceroute or /dns command.",
	}); err != nil {
		log.Printf("failed to answer legacy callback: %v", err)
	}
}
