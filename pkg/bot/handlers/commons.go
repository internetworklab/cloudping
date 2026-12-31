package handlers

import (
	"log"

	"github.com/go-telegram/bot/models"
)

func LogCommand(update *models.Update, command string) {
	if update != nil && update.Message != nil {
		log.Printf("%v chat=%v, chatId=%v, from=%v, fromId=%v",
			command, update.Message.Chat.Title, update.Message.Chat.ID,
			update.Message.From.Username, update.Message.From.ID,
		)
	}
}

func getSubjectFromMessage(message *models.Message) string {
	if message.Chat.Type == models.ChatTypePrivate {
		return message.Chat.Username
	}
	if message.Chat.Type == models.ChatTypeGroup || message.Chat.Type == models.ChatTypeSupergroup {
		return message.Chat.Title
	}
	return ""
}
