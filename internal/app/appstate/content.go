package appstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

// ObjectName is the name of a content of a user. It has the hash of the user ID,
// which can have any characters: <hash>/<SHA-256>.
func ObjectName(userID, sha string) string {
	sum := sha256.Sum256([]byte(userID))
	return hex.EncodeToString(sum[:]) + "/" + sha
}

// checkedReader reads a content, and returns a refusal at its end unless it has
// the declared size and SHA-256. It also turns an error of the source into one, to
// tell a client that broke off from a full disk.
type checkedReader struct {
	body io.Reader
	hash interface {
		io.Writer
		Sum(b []byte) []byte
	}
	sha     string
	size, n int64
}

func checked(sha string, size int64, body io.Reader) io.Reader {
	// One byte more than declared is enough to see that there is too much.
	return &checkedReader{body: io.LimitReader(body, size+1), hash: sha256.New(), sha: sha, size: size}
}

func (c *checkedReader) Read(p []byte) (int, error) {
	n, err := c.body.Read(p)
	c.n += int64(n)
	_, _ = c.hash.Write(p[:n]) // never fails
	switch {
	case err == nil:
		return n, nil
	case !errors.Is(err, io.EOF):
		return n, hashMismatch("the body was cut off after %d of %d bytes", c.n, c.size)
	case c.n != c.size:
		return n, hashMismatch("the body does not have the declared %d bytes", c.size)
	case hex.EncodeToString(c.hash.Sum(nil)) != c.sha:
		return n, hashMismatch("the body does not have the declared SHA-256")
	}
	return n, io.EOF
}

// alone waits until no other request receives the same file, so that repeated
// requests cannot fill the disk. The caller must call done.
func (m *Module) alone(ctx context.Context, key string) (done func(), err error) {
	for {
		m.mu.Lock()
		busy, ok := m.receiving[key]
		if !ok {
			mine := make(chan struct{})
			m.receiving[key] = mine
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				delete(m.receiving, key)
				close(mine)
			}, nil
		}
		m.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
