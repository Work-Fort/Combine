package storageusage

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

// tokens signs page tokens, so that one works only for the caller and the kind of
// bucket that it was made for.
type tokens struct{ key []byte }

// newTokens makes a new key. Tokens end when the server restarts, and their holder
// then starts again at the first page.
func newTokens() tokens {
	key := make([]byte, sha256.Size)
	_, _ = rand.Read(key) // never fails
	return tokens{key}
}

func (t tokens) sign(data []byte, viewer, kind string) []byte {
	mac := hmac.New(sha256.New, t.key)
	// JSON keeps the parts apart.
	bound, _ := json.Marshal([][]byte{[]byte(viewer), []byte(kind), data})
	mac.Write(bound)
	return mac.Sum(nil)
}

func (t tokens) seal(p position, viewer, kind string) string {
	data, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(append(t.sign(data, viewer, kind), data...))
}

func (t tokens) open(token, viewer, kind string) (p position, ok bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) < sha256.Size {
		return p, false
	}
	mac, data := raw[:sha256.Size], raw[sha256.Size:]
	if !hmac.Equal(mac, t.sign(data, viewer, kind)) {
		return p, false
	}
	return p, json.Unmarshal(data, &p) == nil
}
