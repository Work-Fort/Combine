package domain

import "crypto/subtle"

// AuthorizedKey is an SSH public key as in an authorized_keys file: its type and
// its base64 content, without a comment or newline. This is also how it is
// stored. Empty means no key. Make one with internal/pure/sshkey, which checks it.
type AuthorizedKey string

// Equal reports whether two public keys are equal. No key equals none.
func (k AuthorizedKey) Equal(other AuthorizedKey) bool {
	if k == "" || other == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(k), []byte(other)) == 1
}
