package sso

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

const testKeyHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func testConfigCipher(t *testing.T) *ConfigCipher {
	t.Helper()
	cipher, err := NewConfigCipher(testKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func TestParseEncryptionKeyEncodings(t *testing.T) {
	key, err := hex.DecodeString(testKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	for _, encoded := range []string{testKeyHex, base64.StdEncoding.EncodeToString(key), base64.RawStdEncoding.EncodeToString(key), base64.URLEncoding.EncodeToString(key)} {
		parsed, err := ParseEncryptionKey(encoded)
		if err != nil || len(parsed) != 32 {
			t.Fatalf("valid encoded key rejected: %v", err)
		}
	}
	for _, invalid := range []string{"", "abcd", base64.StdEncoding.EncodeToString(make([]byte, 31)), "not-base64"} {
		if _, err := NewConfigCipher(invalid); err == nil {
			t.Errorf("invalid key accepted")
		}
	}
}

func TestConfigCipherRoundTripAndAAD(t *testing.T) {
	cipher := testConfigCipher(t)
	plaintext := "test-only-secret"
	encrypted, err := cipher.encrypt("provider", ProviderTypeGitHub, "client_secret", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encrypted, encryptedSecretPrefix) || strings.Contains(encrypted, plaintext) {
		t.Fatal("secret was not versioned and encrypted")
	}
	second, err := cipher.encrypt("provider", ProviderTypeGitHub, "client_secret", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if encrypted == second {
		t.Fatal("encryption reused a nonce")
	}
	decrypted, err := cipher.decrypt("provider", ProviderTypeGitHub, "client_secret", encrypted)
	if err != nil || decrypted != plaintext {
		t.Fatalf("round trip failed: %v", err)
	}
	wrongAAD := []struct {
		id    string
		typ   ProviderType
		field string
	}{
		{"other", ProviderTypeGitHub, "client_secret"},
		{"provider", ProviderTypeGoogle, "client_secret"},
		{"provider", ProviderTypeGitHub, "other_field"},
	}
	for _, aad := range wrongAAD {
		if _, err := cipher.decrypt(aad.id, aad.typ, aad.field, encrypted); err == nil {
			t.Error("ciphertext accepted with wrong AAD")
		} else if strings.Contains(err.Error(), plaintext) {
			t.Fatal("decryption error contained secret")
		}
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encrypted, encryptedSecretPrefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	tampered := encryptedSecretPrefix + base64.RawStdEncoding.EncodeToString(raw)
	if _, err := cipher.decrypt("provider", ProviderTypeGitHub, "client_secret", tampered); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
}

func TestStoredPlaintextSecretRejected(t *testing.T) {
	cipher := testConfigCipher(t)
	p := testProvider(ProviderTypeGitHub)
	plaintext := p.Config["client_secret"].(string)
	store := NewStore(nil, "unused", cipher)
	_, err := store.decodeSnapshot([]Provider{p})
	if err == nil {
		t.Fatal("enabled plaintext secret accepted as stored ciphertext")
	}
	if strings.Contains(err.Error(), plaintext) {
		t.Fatal("stored-secret error contained plaintext")
	}
	p.Config["client_secret"] = "enc:v1:invalid"
	if _, err := store.decodeSnapshot([]Provider{p}); err == nil {
		t.Fatal("malformed encrypted secret accepted")
	}
}

func TestConfigCipherRequiredForNonemptySecret(t *testing.T) {
	p := testProvider(ProviderTypeGitHub)
	if _, err := encryptProviderSecret(nil, p); err == nil {
		t.Fatal("missing cipher accepted for a nonempty secret")
	}
	p.Config["client_secret"] = ""
	p.Enabled = false
	normalized, err := NormalizeProvider(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := encryptProviderSecret(nil, normalized); err != nil {
		t.Fatalf("empty disabled template secret required cipher: %v", err)
	}
}
