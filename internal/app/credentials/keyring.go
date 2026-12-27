package credentials

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

const keySize = 32 // AES-256

// errDecrypt never says why: the value, its record or the key is wrong.
var errDecrypt = errors.New("the stored value can't be decrypted")

// Keyring holds the keys of a key file by version.
type Keyring struct {
	keys map[int64]cipher.AEAD
}

// ReadKeyring reads a key file. Each line is VERSION:KEY, with a version from 1
// and 32 random bytes in base64. Empty lines and lines that start with # are
// skipped. Errors never show the content.
func ReadKeyring(path string) (*Keyring, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k := &Keyring{keys: map[int64]cipher.AEAD{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		v, enc, ok := strings.Cut(line, ":")
		version, verr := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		key, kerr := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
		if !ok || verr != nil || version < 1 || kerr != nil || len(key) != keySize {
			return nil, fmt.Errorf("line %d of the key file is not VERSION:KEY with a base64 key of %d bytes", n, keySize)
		}
		if _, dup := k.keys[version]; dup {
			return nil, fmt.Errorf("the key file has version %d twice", version)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if k.keys[version], err = cipher.NewGCM(block); err != nil {
			return nil, err
		}
	}
	if sc.Err() != nil {
		return nil, errors.New("the key file can't be parsed")
	}
	if len(k.keys) == 0 {
		return nil, errors.New("the key file has no key")
	}
	return k, nil
}

// CreateKeyFile writes a new key file with one random key. It never replaces a
// file.
func CreateKeyFile(path string, version int64) error {
	if version < 1 {
		return errors.New("the key version must be 1 or more")
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%d:%s\n", version, base64.StdEncoding.EncodeToString(key))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return syncDir(filepath.Dir(path))
}

// Versions lists the versions, lowest first.
func (k *Keyring) Versions() []int64 {
	out := make([]int64, 0, len(k.keys))
	for v := range k.keys {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func (k *Keyring) has(version int64) bool { return k.keys[version] != nil }

func (k *Keyring) seal(version int64, plain, aad []byte) (domain.SealedSecret, error) {
	aead := k.keys[version]
	if aead == nil {
		return domain.SealedSecret{}, fmt.Errorf("the key file lacks key version %d", version)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return domain.SealedSecret{}, err
	}
	return domain.SealedSecret{KeyVersion: version, Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plain, aad)}, nil
}

func (k *Keyring) open(s domain.SealedSecret, aad []byte) ([]byte, error) {
	aead := k.keys[s.KeyVersion]
	if aead == nil {
		return nil, fmt.Errorf("the key file lacks key version %d", s.KeyVersion)
	}
	if len(s.Nonce) != aead.NonceSize() {
		return nil, errDecrypt
	}
	plain, err := aead.Open(nil, s.Nonce, s.Ciphertext, aad)
	if err != nil {
		return nil, errDecrypt
	}
	return plain, nil
}

// credentialAAD binds a token to its record. JSON keeps the parts apart.
func credentialAAD(c *domain.ForgeCredential) []byte {
	b, _ := json.Marshal([]string{ //nolint:errchkjson // strings only
		"combine forge credential", c.ID, c.Owner.Issuer, c.Owner.Subject, c.Provider, string(c.Purpose),
	})
	return b
}

const keyCheckValue = "combine key check"

var keyCheckAAD = []byte(`["combine key check"]`)
