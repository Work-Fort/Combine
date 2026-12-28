// Package sshkey translates between the SSH library's public keys and those of
// the domain.
package sshkey

import (
	"bytes"

	"golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Parse parses an authorized key string into a public key and its comment.
func Parse(ak string) (domain.AuthorizedKey, string, error) {
	pk, c, _, _, err := ssh.ParseAuthorizedKey([]byte(ak))
	if err != nil {
		return "", "", err
	}
	return From(pk), c, nil
}

// From returns the domain's form of a key of the SSH library. That of nil is
// empty.
func From(pk ssh.PublicKey) domain.AuthorizedKey {
	if pk == nil {
		return ""
	}
	return domain.AuthorizedKey(bytes.TrimSuffix(ssh.MarshalAuthorizedKey(pk), []byte("\n")))
}

// Fingerprint returns the SHA-256 fingerprint of a key, as OpenSSH shows it.
func Fingerprint(k domain.AuthorizedKey) (string, error) {
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k))
	if err != nil {
		return "", err
	}
	return ssh.FingerprintSHA256(pk), nil
}
