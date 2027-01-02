package objectstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const testPart = 5 << 20 // the least that S3 accepts

func TestMemory(t *testing.T) { contract(t, NewMemory(), "t/") }

func TestS3(t *testing.T) {
	s := newFakeS3(t)
	contract(t, s.open(t), "t/")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.uploads) != 0 {
		t.Errorf("%d uploads in parts were neither completed nor aborted", len(s.uploads))
	}
	if s.parts == 0 {
		t.Error("nothing was uploaded in parts")
	}
}

// TestS3Server runs against a real service, if one is given: COMBINE_TEST_S3_ENDPOINT,
// _BUCKET, _ACCESS_KEY and _SECRET_KEY. The bucket is addressed by path.
func TestS3Server(t *testing.T) {
	env := func(name string) string { return os.Getenv("COMBINE_TEST_S3_" + name) }
	if env("ENDPOINT") == "" {
		t.Skip("COMBINE_TEST_S3_ENDPOINT not set")
	}
	s, err := NewS3(S3Config{
		Endpoint: env("ENDPOINT"), Region: env("REGION"), Bucket: env("BUCKET"), AccessKeyID: env("ACCESS_KEY"), SecretAccessKey: env("SECRET_KEY"),
		PathStyle: true, PartSize: testPart,
	})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "combine-test-" + rand.Text() + "/"
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		if err := s.ListPrefix(ctx, prefix, func(o domain.ObjectInfo) error { return s.DeleteObject(ctx, o.Key) }); err != nil {
			t.Error(err)
		}
	})
	contract(t, s, prefix)
	presignedRequests(t, s, prefix)
}

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s = %v; want %v", what, got, want)
	}
}

// contract checks what every domain.ObjectStore must do. Keys start with prefix.
func contract(t *testing.T, s domain.ObjectStore, prefix string) {
	t.Helper()
	ctx := t.Context()
	put := func(key, data string, size int64, opts domain.PutObjectOptions) (domain.ObjectInfo, error) {
		return s.PutObject(ctx, prefix+key, iotest.HalfReader(strings.NewReader(data)), size, opts)
	}
	read := func(o *domain.StoredObject, err error) string {
		t.Helper()
		if err != nil {
			t.Error(err)
			return ""
		}
		defer o.Body.Close()
		data, err := io.ReadAll(o.Body)
		if err != nil {
			t.Error(err)
		}
		return string(data)
	}
	const a = "a+b c/ü" // has what must be escaped
	info, err := put(a, "0123456789", 10, domain.PutObjectOptions{ContentType: "text/plain"})
	if err != nil || info.Key != prefix+a || info.Size != 10 || info.ETag == "" {
		t.Fatalf("put = %+v, %v", info, err)
	}
	if got := read(s.GetObject(ctx, prefix+a)); got != "0123456789" {
		t.Errorf("get = %q", got)
	}
	head, err := s.HeadObject(ctx, prefix+a)
	if err != nil || head.Size != 10 || head.ETag != info.ETag || head.ModifiedAt.IsZero() {
		t.Errorf("head = %+v, %v; want the ETag %s", head, err, info.ETag)
	}
	for _, c := range []struct {
		offset, length int64
		want           string
	}{{0, 3, "012"}, {7, 3, "789"}, {7, 100, "789"}} {
		o, err := s.GetObjectRange(ctx, prefix+a, c.offset, c.length)
		if err == nil && o.Size != 10 {
			t.Errorf("size with a range = %d", o.Size)
		}
		if got := read(o, err); got != c.want {
			t.Errorf("range %d+%d = %q; want %q", c.offset, c.length, got, c.want)
		}
	}
	_, err = s.GetObjectRange(ctx, prefix+a, 10, 1)
	wantErr(t, "range after the end", err, domain.ErrObjectRange)
	_, err = s.GetObjectRange(ctx, prefix+a, 0, 0)
	wantErr(t, "empty range", err, domain.ErrObjectRange)
	_, err = s.GetObject(ctx, prefix+"none")
	wantErr(t, "get of nothing", err, domain.ErrObjectNotFound)
	_, err = s.HeadObject(ctx, prefix+"none")
	wantErr(t, "head of nothing", err, domain.ErrObjectNotFound)

	// Create only, and replace.
	_, err = put(a, "x", 1, domain.PutObjectOptions{CreateOnly: true})
	wantErr(t, "second creation", err, domain.ErrObjectPrecondition)
	if _, err := put("new", "x", 1, domain.PutObjectOptions{CreateOnly: true}); err != nil {
		t.Error(err)
	}
	second, err := put("new", "yy", -1, domain.PutObjectOptions{})
	if err != nil || second.Size != 2 || read(s.GetObject(ctx, prefix+"new")) != "yy" {
		t.Errorf("replacement = %+v, %v", second, err)
	}

	// A body that fails, or has another length, leaves nothing.
	for name, c := range map[string]struct {
		data string
		size int64
	}{
		"longer": {"abc", 2}, "shorter": {"abc", 4}, "not empty": {"a", 0}, "much shorter": {"abc", testPart * 2},
		"longer parts": {strings.Repeat("x", testPart+2), testPart + 1}, "shorter parts": {strings.Repeat("x", testPart+1), testPart + 2},
	} {
		_, err := put("wrong", c.data, c.size, domain.PutObjectOptions{})
		wantErr(t, name, err, domain.ErrObjectSize)
	}
	broken := errors.New("broken")
	for _, n := range []int{3, testPart + 3} {
		_, err := s.PutObject(ctx, prefix+"wrong", io.MultiReader(strings.NewReader(strings.Repeat("x", n)), iotest.ErrReader(broken)), -1, domain.PutObjectOptions{})
		wantErr(t, "broken body", err, broken)
	}
	_, err = s.HeadObject(ctx, prefix+"wrong")
	wantErr(t, "what broken bodies left", err, domain.ErrObjectNotFound)

	// Every length around the size of a part, known and not.
	large := make([]byte, 2*testPart+1)
	_, _ = rand.Read(large)
	var wg sync.WaitGroup
	for _, n := range []int{0, testPart - 1, testPart, testPart + 1, 2 * testPart, 2*testPart + 1} {
		for _, size := range []int64{int64(n), -1} {
			wg.Go(func() {
				key := fmt.Sprint(prefix, "large/", n, size)
				info, err := s.PutObject(ctx, key, bytes.NewReader(large[:n]), size, domain.PutObjectOptions{CreateOnly: true})
				if err != nil || info.Size != int64(n) {
					t.Errorf("put %d as %d = %+v, %v", n, size, info, err)
					return
				}
				o, err := s.GetObject(ctx, key)
				if err != nil {
					t.Error(err)
					return
				}
				defer o.Body.Close()
				if got, err := io.ReadAll(o.Body); err != nil || !bytes.Equal(got, large[:n]) || o.ETag != info.ETag {
					t.Errorf("%d bytes come back as %d, %v", n, len(got), err)
				}
			})
		}
	}
	wg.Wait()

	// Copies.
	if _, err := s.CopyObject(ctx, prefix+a, prefix+"copy of "+a, domain.CopyObjectOptions{SourceIfMatch: info.ETag}); err != nil {
		t.Error(err)
	}
	if got := read(s.GetObject(ctx, prefix+"copy of "+a)); got != "0123456789" {
		t.Errorf("copy = %q", got)
	}
	_, err = s.CopyObject(ctx, prefix+"new", prefix+"bad copy", domain.CopyObjectOptions{SourceIfMatch: info.ETag})
	wantErr(t, "copy of another object", err, domain.ErrObjectPrecondition)
	_, err = s.CopyObject(ctx, prefix+"none", prefix+"bad copy", domain.CopyObjectOptions{})
	wantErr(t, "copy of nothing", err, domain.ErrObjectNotFound)
	_, err = s.HeadObject(ctx, prefix+"bad copy")
	wantErr(t, "what bad copies left", err, domain.ErrObjectNotFound)

	// Lists, which the fake answers in short pages.
	for _, key := range []string{"list/b", "list/a", "list/c/d", "list2"} {
		if _, err := put(key, key, -1, domain.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	if err := s.ListPrefix(ctx, prefix+"list/", func(o domain.ObjectInfo) error {
		keys = append(keys, fmt.Sprint(strings.TrimPrefix(o.Key, prefix), " ", o.Size))
		return nil
	}); err != nil || !reflect.DeepEqual(keys, []string{"list/a 6", "list/b 6", "list/c/d 8"}) {
		t.Errorf("list = %q, %v", keys, err)
	}
	calls := 0
	wantErr(t, "stopped list", s.ListPrefix(ctx, prefix, func(domain.ObjectInfo) error { calls++; return broken }), broken)
	if calls != 1 {
		t.Errorf("went on after an error: %d calls", calls)
	}

	for range 2 {
		if err := s.DeleteObject(ctx, prefix+a); err != nil {
			t.Error(err)
		}
	}
	_, err = s.HeadObject(ctx, prefix+a)
	wantErr(t, "deleted object", err, domain.ErrObjectNotFound)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.HeadObject(canceled, prefix+a)
	wantErr(t, "canceled request", err, context.Canceled)
}

// presignedRequests sends presigned requests to a real service.
func presignedRequests(t *testing.T, s domain.ObjectStore, prefix string) {
	t.Helper()
	ctx := t.Context()
	send := func(p *domain.PresignedRequest, body string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, p.Method, p.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range p.Headers {
			req.Header.Set(name, value)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, string(data)
	}
	sum := sha256.Sum256([]byte("hello"))
	p, err := s.PresignPut(ctx, prefix+"direct", domain.PresignPutOptions{Expires: time.Minute, Size: 5, SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream", CreateOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if status, _, body := send(p, "hello!"); status < 400 {
		t.Errorf("another length = %d %s", status, body)
	}
	if status, _, body := send(p, "jello"); status < 400 {
		t.Errorf("another content = %d %s", status, body)
	}
	if status, _, body := send(p, "hello"); status != http.StatusOK {
		t.Errorf("put = %d %s", status, body)
	}
	if status, _, _ := send(p, "hello"); status != http.StatusPreconditionFailed {
		t.Errorf("second put = %d", status)
	}
	p, err = s.PresignGet(ctx, prefix+"direct", domain.PresignGetOptions{Expires: time.Minute, ContentDisposition: "attachment"})
	if err != nil {
		t.Fatal(err)
	}
	if status, header, body := send(p, ""); status != http.StatusOK || body != "hello" || header.Get("Content-Disposition") != "attachment" {
		t.Errorf("get = %d %v %s", status, header, body)
	}
}

func TestPresign(t *testing.T) {
	s, err := NewS3(S3Config{Endpoint: "https://store.example.com", Bucket: "b", AccessKeyID: "id", SecretAccessKey: "secret", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.PresignPut(t.Context(), "pending/x", domain.PresignPutOptions{
		Expires: time.Minute, Size: 5, ContentType: "application/octet-stream", CreateOnly: true, SHA256: strings.Repeat("ab", 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	// These are signed, so a client can't leave them out or change them.
	if p.Method != http.MethodPut || p.Headers["Content-Length"] != "5" || p.Headers["If-None-Match"] != "*" || p.Headers["Content-Type"] != "application/octet-stream" {
		t.Errorf("put = %+v", p)
	}
	if !strings.HasPrefix(p.URL, "https://store.example.com/b/pending/x?") || !strings.Contains(p.URL, "X-Amz-Expires=60") || strings.Contains(p.URL, "secret") ||
		!strings.Contains(strings.ToLower(p.URL+fmt.Sprint(p.Headers)), "x-amz-checksum-sha256") {
		t.Errorf("put = %+v", p)
	}
	if left := time.Until(p.ExpiresAt); left <= 0 || left > time.Minute {
		t.Errorf("expires in %v", left)
	}
	if _, err := s.PresignPut(t.Context(), "x", domain.PresignPutOptions{Expires: time.Minute, SHA256: "ab"}); err == nil {
		t.Error("accepted a bad checksum")
	}
	p, err = s.PresignGet(t.Context(), "x", domain.PresignGetOptions{Expires: time.Minute, ContentType: "text/plain", ContentDisposition: "attachment"})
	if err != nil || p.Method != http.MethodGet || !strings.Contains(p.URL, "response-content-type=text%2Fplain") || !strings.Contains(p.URL, "response-content-disposition=attachment") {
		t.Errorf("get = %+v, %v", p, err)
	}
}

func TestS3Errors(t *testing.T) {
	for _, cfg := range []S3Config{{AccessKeyID: "a", SecretAccessKey: "b"}, {Bucket: "b"}} {
		if _, err := NewS3(cfg); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
	f := newFakeS3(t)
	s := f.open(t)
	f.status = http.StatusForbidden
	_, err := s.HeadObject(t.Context(), "x")
	if err == nil || errors.Is(err, domain.ErrObjectNotFound) || errors.Is(err, domain.ErrObjectStoreUnavailable) {
		t.Errorf("no permission = %v", err)
	}
	f.status = http.StatusServiceUnavailable
	_, err = s.HeadObject(t.Context(), "x")
	wantErr(t, "no service", err, domain.ErrObjectStoreUnavailable)
}

func TestMemoryFaults(t *testing.T) {
	ctx := t.Context()
	m := NewMemory()
	var fault Fault
	m.OnRequest = func(op Op, key string) Fault {
		if op != OpPut || key != "k" {
			return Fault{}
		}
		return fault
	}
	put := func() error {
		_, err := m.PutObject(ctx, "k", strings.NewReader("x"), 1, domain.PutObjectOptions{CreateOnly: true})
		return err
	}
	lost := errors.New("lost")
	fault = Fault{Before: lost}
	wantErr(t, "failed put", put(), lost)
	_, err := m.HeadObject(ctx, "k")
	wantErr(t, "object of a failed put", err, domain.ErrObjectNotFound)
	fault = Fault{Lost: lost}
	wantErr(t, "put with a lost answer", put(), lost)
	fault = Fault{}
	wantErr(t, "repeated put", put(), domain.ErrObjectPrecondition)

	for _, key := range []string{"pending/a", "fort/combine/pending/b", "fort/pending-not/c"} {
		if _, err := m.PutObject(ctx, key, strings.NewReader("x"), 1, domain.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	m.ExpirePending()
	var keys []string
	_ = m.ListPrefix(ctx, "", func(o domain.ObjectInfo) error { keys = append(keys, o.Key); return nil })
	if !reflect.DeepEqual(keys, []string{"fort/pending-not/c", "k"}) {
		t.Errorf("left = %v", keys)
	}
}

func TestQuota(t *testing.T) {
	ctx := t.Context()
	q := NewQuota(100)
	usage := func(wantUsed, wantReserved int64) {
		t.Helper()
		if used, reserved := q.Usage(); used != wantUsed || reserved != wantReserved {
			t.Errorf("used %d and reserved %d; want %d and %d", used, reserved, wantUsed, wantReserved)
		}
	}
	for _, total := range []int64{40, 60, 60, 10} { // only raises it
		wantErr(t, "reserve", q.Reserve(ctx, "a", total), nil)
	}
	usage(0, 60)
	wantErr(t, "too much", q.Reserve(ctx, "b", 41), domain.ErrQuotaExceeded)
	wantErr(t, "too much more", q.Reserve(ctx, "a", 101), domain.ErrQuotaExceeded)
	usage(0, 60)
	for range 2 {
		wantErr(t, "commit", q.Commit(ctx, "a", 50), nil)
	}
	wantErr(t, "release after commit", q.Release(ctx, "a"), nil)
	usage(50, 0)
	wantErr(t, "reserve the rest", q.Reserve(ctx, "b", 50), nil)
	for range 2 {
		wantErr(t, "release", q.Release(ctx, "b"), nil)
	}
	usage(50, 0)

	// Of many at once, only as many as fit get something.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { _ = q.Reserve(ctx, fmt.Sprint("c", i), 10) })
	}
	wg.Wait()
	usage(50, 50)
}
