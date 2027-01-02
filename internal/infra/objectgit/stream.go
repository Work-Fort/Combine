package objectgit

import (
	"context"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"

	"github.com/pjbgf/sha1cd"

	"github.com/Work-Fort/Combine/internal/domain"
)

// streamBuffer is how much of a received pack is read at a time.
const streamBuffer = 64 << 10

// packStream reads a pack that is being received, and passes on to out what was read. It
// is an io.ByteReader so that inflating an object doesn't read into the next.
type packStream struct {
	in  io.Reader
	out io.Writer
	// accept is called with the length so far before any of it is passed on.
	accept func(total int64) error

	buf              []byte
	pos, end         int   // of what is left in buf
	sent, crcFrom    int   // where the parts start that out and crc don't have yet
	offset, received int64 // in the pack: of pos, and of end
	sum              hash.Hash
	crc              uint32
}

func newPackStream(in io.Reader, out io.Writer, accept func(int64) error) *packStream {
	return &packStream{in: in, out: out, accept: accept, buf: make([]byte, streamBuffer), sum: sha1cd.New()}
}

// flush passes on what was read.
func (s *packStream) flush() error {
	p := s.buf[s.sent:s.pos]
	s.sent = s.pos
	s.sum.Write(p)
	_, err := s.out.Write(p)
	return err
}

func (s *packStream) updateCRC() {
	s.crc = crc32.Update(s.crc, crc32.IEEETable, s.buf[s.crcFrom:s.pos])
	s.crcFrom = s.pos
}

func (s *packStream) fill() error {
	if s.pos < s.end {
		return nil
	}
	s.updateCRC()
	if err := s.flush(); err != nil {
		return err
	}
	s.pos, s.end, s.sent, s.crcFrom = 0, 0, 0, 0
	for s.end == 0 {
		n, err := s.in.Read(s.buf)
		s.end = n
		if n == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				return invalid("the pack breaks off")
			}
			return fmt.Errorf("receive git pack: %w", err)
		}
	}
	s.received += int64(s.end)
	return s.accept(s.received)
}

func (s *packStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := s.fill(); err != nil {
		return 0, err
	}
	n := copy(p, s.buf[s.pos:s.end])
	s.pos += n
	s.offset += int64(n)
	return n, nil
}

func (s *packStream) ReadByte() (byte, error) {
	if err := s.fill(); err != nil {
		return 0, err
	}
	b := s.buf[s.pos]
	s.pos++
	s.offset++
	return b, nil
}

func (s *packStream) startEntry() {
	s.crc, s.crcFrom = 0, s.pos
}

func (s *packStream) endEntry() uint32 {
	s.updateCRC()
	return s.crc
}

// finish reads the checksum at the end of the pack and compares it. It doesn't wait for
// the end of the input, because a client may keep it open to read the answer.
func (s *packStream) finish() (sum [checksumSize]byte, err error) {
	if err := s.flush(); err != nil {
		return sum, err
	}
	want, err := checkedSum(s.sum)
	if err != nil {
		return sum, err
	}
	if _, err := io.ReadFull(s, sum[:]); err != nil {
		return sum, err
	}
	if sum != want {
		return sum, invalid("wrong checksum")
	}
	if s.pos != s.end {
		return sum, invalid("data after the end of the pack")
	}
	return sum, s.flush()
}

// quotaMeter reserves quota in steps, ahead of what is stored.
type quotaMeter struct {
	e        *Engine
	id       string
	reserved int64
}

// ensure reserves at least total bytes.
func (q *quotaMeter) ensure(ctx context.Context, total int64) error {
	if total <= q.reserved {
		return nil
	}
	ahead := max(total, q.reserved+q.e.limits.QuotaStepBytes)
	err := q.e.quota.Reserve(ctx, q.id, ahead)
	if errors.Is(err, domain.ErrQuotaExceeded) && ahead > total {
		ahead = total // the last bytes may fit without a whole step
		err = q.e.quota.Reserve(ctx, q.id, ahead)
	}
	if err != nil {
		return fmt.Errorf("reserve quota for git pack: %w", err)
	}
	q.reserved = ahead
	return nil
}

// upload stores what write writes, as one object. Nothing is stored if write fails.
func (e *Engine) upload(ctx context.Context, key string, write func(io.Writer) error) (domain.ObjectInfo, error) {
	r, w := io.Pipe()
	var info domain.ObjectInfo
	var putErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		info, putErr = e.store.PutObject(ctx, key, r, -1, domain.PutObjectOptions{ContentType: "application/x-git-packed-objects"})
		if putErr == nil {
			putErr = r.Close()
		} else {
			r.CloseWithError(putErr) // write stops with this error
		}
	}()
	err := write(w)
	w.CloseWithError(err) // a nil error is the normal end
	<-done
	if err != nil {
		return info, err
	}
	return info, putErr
}
