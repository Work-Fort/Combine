package domain

import (
	"bytes"
	"crypto/subtle"

	"golang.org/x/crypto/ssh"
)

// ParseAuthorizedKey parses an authorized key string into a public key and its
// comment.
func ParseAuthorizedKey(ak string) (ssh.PublicKey, string, error) {
	pk, c, _, _, err := ssh.ParseAuthorizedKey([]byte(ak))
	return pk, c, err
}

// MarshalAuthorizedKey is the inverse of ParseAuthorizedKey, without a trailing
// newline. It returns an empty string if pk is nil.
func MarshalAuthorizedKey(pk ssh.PublicKey) string {
	if pk == nil {
		return ""
	}
	return string(bytes.TrimSuffix(ssh.MarshalAuthorizedKey(pk), []byte("\n")))
}

// PublicKeysEqual reports whether two public keys are equal. A nil key equals
// none.
func PublicKeysEqual(a, b ssh.PublicKey) bool {
	if a == nil || b == nil {
		return false
	}
	return subtle.ConstantTimeCompare(a.Marshal(), b.Marshal()) == 1
}
