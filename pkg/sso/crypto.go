package sso

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const encryptedSecretPrefix = "enc:v1:"

// ConfigCipher encrypts provider credentials for the MongoDB representation.
type ConfigCipher struct {
	aead cipher.AEAD
}

// NewConfigCipher parses a base64 or 64-digit hexadecimal 32-byte key.
func NewConfigCipher(raw string) (*ConfigCipher, error) {
	key, err := ParseEncryptionKey(raw)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize SSO secret encryption: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize SSO secret encryption: %w", err)
	}
	return &ConfigCipher{aead: aead}, nil
}

// ParseEncryptionKey parses standard/raw base64, URL-safe base64, or hexadecimal.
func ParseEncryptionKey(keyText string) ([]byte, error) {
	keyText = strings.TrimSpace(keyText)
	if len(keyText) == 64 {
		if key, err := hex.DecodeString(keyText); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, encoding := range encodings {
		key, err := encoding.DecodeString(keyText)
		if err == nil && len(key) == 32 {
			return key, nil
		}
	}
	return nil, fmt.Errorf("SSO encryption key must decode to exactly 32 bytes using base64 or 64 hexadecimal digits")
}

func secretAAD(providerID string, providerType ProviderType, field string) []byte {
	return []byte(providerID + "\x00" + string(providerType) + "\x00" + field)
}

func (c *ConfigCipher) encrypt(providerID string, providerType ProviderType, field, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if c == nil || c.aead == nil {
		return "", fmt.Errorf("SSO config cipher is required for client secrets")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate SSO secret nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), secretAAD(providerID, providerType, field))
	return encryptedSecretPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (c *ConfigCipher) decrypt(providerID string, providerType ProviderType, field, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if c == nil || c.aead == nil {
		return "", fmt.Errorf("SSO config cipher is required for client secrets")
	}
	if !strings.HasPrefix(encoded, encryptedSecretPrefix) {
		return "", fmt.Errorf("provider %q config.%s is not an encrypted secret", providerID, field)
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, encryptedSecretPrefix))
	if err != nil {
		return "", fmt.Errorf("provider %q config.%s has invalid encrypted-secret encoding", providerID, field)
	}
	if len(raw) < c.aead.NonceSize()+c.aead.Overhead() {
		return "", fmt.Errorf("provider %q config.%s has an invalid encrypted secret", providerID, field)
	}
	nonce := raw[:c.aead.NonceSize()]
	plaintext, err := c.aead.Open(nil, nonce, raw[c.aead.NonceSize():], secretAAD(providerID, providerType, field))
	if err != nil {
		return "", fmt.Errorf("provider %q config.%s failed authenticated decryption", providerID, field)
	}
	return string(plaintext), nil
}

func encryptProviderSecret(c *ConfigCipher, p Provider) (Provider, error) {
	if p.Type == ProviderTypeVisitor {
		return p, nil
	}
	secret, _ := p.Config["client_secret"].(string)
	encrypted, err := c.encrypt(p.ID, p.Type, "client_secret", secret)
	if err != nil {
		return Provider{}, err
	}
	p.Config["client_secret"] = encrypted
	return p, nil
}

func decryptProviderSecret(c *ConfigCipher, p Provider) (Provider, error) {
	if p.Type == ProviderTypeVisitor {
		return p, nil
	}
	secret, _ := p.Config["client_secret"].(string)
	decrypted, err := c.decrypt(p.ID, p.Type, "client_secret", secret)
	if err != nil {
		return Provider{}, err
	}
	p.Config["client_secret"] = decrypted
	return p, nil
}
