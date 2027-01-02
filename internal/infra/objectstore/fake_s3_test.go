package objectstore

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fakeS3 is a small S3 service for one bucket, on top of Memory.
type fakeS3 struct {
	url    string
	store  *Memory
	status int // of every answer, if it isn't 0

	mu      sync.Mutex
	uploads map[string]map[int][]byte
	started int
	parts   int
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()
	f := &fakeS3{store: NewMemory(), uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeS3) open(t *testing.T) *S3 {
	t.Helper()
	s, err := NewS3(S3Config{Endpoint: f.url, Bucket: "bucket", AccessKeyID: "id", SecretAccessKey: "secret", PathStyle: true, PartSize: testPart})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

func failWith(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrObjectNotFound):
		fail(w, http.StatusNotFound, "NoSuchKey")
	case errors.Is(err, domain.ErrObjectPrecondition):
		fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
	case errors.Is(err, domain.ErrObjectRange):
		fail(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
	default:
		fail(w, http.StatusInternalServerError, "InternalError")
	}
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, q := r.Context(), r.URL.Query()
	key, ok := strings.CutPrefix(r.URL.Path, "/bucket")
	key = strings.TrimPrefix(key, "/")
	switch {
	case f.status != 0:
		fail(w, f.status, "Failure")
		return
	case !ok || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 "):
		fail(w, http.StatusForbidden, "AccessDenied")
		return
	case strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked"):
		fail(w, http.StatusNotImplemented, "NotImplemented") // like some compatible services
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	opts := domain.PutObjectOptions{CreateOnly: r.Header.Get("If-None-Match") == "*"}
	upload := q.Get("uploadId")
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.mu.Lock()
		f.started++
		id := fmt.Sprint("upload-", f.started)
		f.uploads[id] = map[int][]byte{}
		f.mu.Unlock()
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == http.MethodPut && upload != "":
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.mu.Lock()
		f.uploads[upload][n] = body
		f.parts++
		f.mu.Unlock()
		w.Header().Set("ETag", fmt.Sprintf(`"part-%d"`, n))
	case r.Method == http.MethodDelete && upload != "":
		f.mu.Lock()
		delete(f.uploads, upload)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && upload != "":
		f.complete(w, r, key, upload, body, opts)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		source, err := url.PathUnescape(r.Header.Get("X-Amz-Copy-Source"))
		if err != nil || strings.Contains(r.Header.Get("X-Amz-Copy-Source"), "+") {
			fail(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		info, err := f.store.CopyObject(ctx, strings.TrimPrefix(source, "bucket/"), key, domain.CopyObjectOptions{SourceIfMatch: r.Header.Get("X-Amz-Copy-Source-If-Match")})
		if err != nil {
			failWith(w, err)
			return
		}
		fmt.Fprintf(w, "<CopyObjectResult><ETag>%s</ETag><LastModified>%s</LastModified></CopyObjectResult>", escape(info.ETag), info.ModifiedAt.Format(time.RFC3339))
	case r.Method == http.MethodPut:
		info, err := f.store.PutObject(ctx, key, bytes.NewReader(body), r.ContentLength, opts)
		if err != nil {
			failWith(w, err)
			return
		}
		w.Header().Set("ETag", info.ETag)
	case r.Method == http.MethodDelete:
		_ = f.store.DeleteObject(ctx, key)
		w.WriteHeader(http.StatusNoContent)
	case q.Get("list-type") == "2":
		f.list(w, r, q)
	default:
		f.get(w, r, key)
	}
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (f *fakeS3) complete(w http.ResponseWriter, r *http.Request, key, upload string, body []byte, opts domain.PutObjectOptions) {
	var order struct {
		Part []struct{ PartNumber int }
	}
	if err := xml.Unmarshal(body, &order); err != nil {
		fail(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var data []byte
	for i, p := range order.Part {
		part := f.uploads[upload][p.PartNumber]
		if len(part) != testPart && i != len(order.Part)-1 {
			fail(w, http.StatusBadRequest, "EntityTooSmall")
			return
		}
		data = append(data, part...)
	}
	info, err := f.store.PutObject(r.Context(), key, bytes.NewReader(data), -1, opts)
	if err != nil {
		failWith(w, err)
		return
	}
	delete(f.uploads, upload)
	fmt.Fprintf(w, "<CompleteMultipartUploadResult><ETag>%s</ETag></CompleteMultipartUploadResult>", escape(info.ETag))
}

// list returns two objects at a time.
func (f *fakeS3) list(w http.ResponseWriter, r *http.Request, q url.Values) {
	after := q.Get("continuation-token")
	var b strings.Builder
	n, next := 0, ""
	_ = f.store.ListPrefix(r.Context(), q.Get("prefix"), func(o domain.ObjectInfo) error {
		if o.Key <= after {
			return nil
		}
		if n++; n > 2 {
			return io.EOF
		}
		next = o.Key
		fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>%d</Size><ETag>%s</ETag></Contents>", escape(o.Key), o.Size, escape(o.ETag))
		return nil
	})
	fmt.Fprintf(w, "<ListBucketResult>%s<IsTruncated>%v</IsTruncated><NextContinuationToken>%s</NextContinuationToken></ListBucketResult>", b.String(), n > 2, escape(next))
}

func (f *fakeS3) get(w http.ResponseWriter, r *http.Request, key string) {
	o, err := f.store.GetObject(r.Context(), key)
	var first, last int64
	_, ranged := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &last)
	if err == nil && ranged == nil {
		total := o.Size
		if o, err = f.store.GetObjectRange(r.Context(), key, first, last-first+1); err == nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, min(last, total-1), total))
		}
	}
	if err != nil {
		failWith(w, err)
		return
	}
	data, _ := io.ReadAll(o.Body)
	w.Header().Set("ETag", o.ETag)
	w.Header().Set("Last-Modified", o.ModifiedAt.Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if ranged == nil {
		w.WriteHeader(http.StatusPartialContent)
	}
	_, _ = w.Write(data)
}
