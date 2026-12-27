package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// APIKeyPrefix is the required prefix for Combine scoped API keys.
const APIKeyPrefix = "cbk_"

// GenerateAPIKey creates a random cbk_ API key, returning the plaintext key
// (displayed once to the caller), a 12-char non-secret prefix, and the SHA-256 hex digest.
func GenerateAPIKey() (plaintext, prefix, hashHex string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate api key: %w", err)
	}
	plaintext = APIKeyPrefix + base64.RawURLEncoding.EncodeToString(buf)
	prefix = plaintext[:12]
	hashHex = HashAPIKey(plaintext)
	return plaintext, prefix, hashHex, nil
}

// HashAPIKey returns the lowercase SHA-256 hex digest of a plaintext API key.
func HashAPIKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// IsAPIKey reports whether token has the cbk_ API key prefix.
func IsAPIKey(token string) bool {
	return strings.HasPrefix(token, APIKeyPrefix)
}
