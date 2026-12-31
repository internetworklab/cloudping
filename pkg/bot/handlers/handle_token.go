package handlers

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type JWTHandler struct {
	Secret []byte
	Issuer string
}

func (handler *JWTHandler) HandleToken(ctx context.Context, b *bot.Bot, update *models.Update) {
	secret := handler.Secret
	if secret == nil {
		panic("JWT secret is not set in the context")
	}

	issuer := handler.Issuer

	if update.Message != nil {

		LogCommand(update, update.Message.Text)

		if update.Message.Chat.Type == models.ChatTypePrivate {
			subject := getSubjectFromMessage(update.Message)
			if subject == "" {
				sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, "Error: Failed to get subject from message")
				return
			}
			subject = fmt.Sprintf("telegram:@%s", subject)

			tokenId := uuid.New().String()

			tokenObject := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
				Issuer:   issuer,
				Subject:  subject,
				IssuedAt: jwt.NewNumericDate(time.Now()),
				ID:       tokenId,
			})

			tokenString, err := tokenObject.SignedString(secret)
			if err != nil {
				sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, fmt.Sprintf("Error: Failed to sign token: %v", err.Error()))
				return
			}

			sendPlainText(ctx, b, update.Message.Chat.ID, update.Message.ID, fmt.Sprintf("Token: %s", tokenString))
			defer log.Printf("issued token for %s, token id: %s", subject, tokenId)
		}
	}
}
