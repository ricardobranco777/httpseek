/* SPDX-License-Identifier: BSD-2-Clause */

package httpseek

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serveBytes creates an httptest.Server that supports Range requests for given data.
func serveBytes(data []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			rangeHdr := r.Header.Get("Range")
			if rangeHdr == "" {
				http.Error(w, "Range required", http.StatusBadRequest)
				return
			}
			var start, end int
			n, _ := fmt.Sscanf(rangeHdr, "bytes=%d-%d", &start, &end)
			if n != 2 {
				http.Error(w, "Bad Range", http.StatusBadRequest)
				return
			}
			if start < 0 || end >= len(data) || start > end {
				http.Error(w, "Invalid Range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[start : end+1])
		default:
			http.Error(w, "unsupported method", http.StatusMethodNotAllowed)
		}
	}))
}

func TestReaderAtBasic(t *testing.T) {
	data := []byte("abcdefghijklmnopqrstuvwxyz")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	buf := make([]byte, 5)
	n, err := r.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		t.Fatalf("ReadAt: %v", err)
	}
	if !bytes.Equal(buf[:n], data[:5]) {
		t.Fatalf("unexpected data: got %q want %q", buf[:n], data[:5])
	}
}

func TestReaderAtOffset(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	buf := make([]byte, 4)
	n, err := r.ReadAt(buf, 4)
	if err != nil && err != io.EOF {
		t.Fatalf("ReadAt: %v", err)
	}
	want := data[4:8]
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("offset mismatch: got %q want %q", buf[:n], want)
	}
}

func TestReaderAtBeyondEOF(t *testing.T) {
	data := []byte("xyz")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	buf := make([]byte, 8)
	n, err := r.ReadAt(buf, int64(len(data))) // start exactly at EOF
	if n != 0 || err != io.EOF {
		t.Fatalf("expected EOF at EOF, got n=%d err=%v", n, err)
	}
}

func TestReaderAtServerWithoutRangeSupport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		// no Accept-Ranges
	}))
	defer srv.Close()

	_, err := New(srv.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "server does not accept bytes range") {
		t.Fatalf("expected server does not accept bytes range, got %v", err)
	}
}

func TestReaderAtMissingContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	_, err := New(srv.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "missing Content-Length") {
		t.Fatalf("expected missing Content-Length error, got %v", err)
	}
}

func TestReaderAtHeadFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	_, err := New(srv.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "returned 403") {
		t.Fatalf("expected non-2xx HEAD failure, got %v", err)
	}
}

func TestReadSeekerSequentialReads(t *testing.T) {
	data := []byte("abcdefghijklmnopqrstuvwxyz")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	buf := make([]byte, 5)
	var total []byte

	for {
		n, err := r.Read(buf)
		total = append(total, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
	}

	if !bytes.Equal(total, data[:len(total)]) {
		t.Fatalf("unexpected data: got %q want %q", total, data)
	}
}

func TestReadSeekerSeekFromStart(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	r.Seek(8, io.SeekStart)
	buf := make([]byte, 4)
	n, err := r.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("Read: %v", err)
	}

	want := data[8:12]
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("seek mismatch: got %q want %q", buf[:n], want)
	}
}

func TestReadSeekerSeekCurrentAndBackwards(t *testing.T) {
	data := []byte("abcdefghijk")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	buf := make([]byte, 4)

	// Read first 4 bytes -> offset = 4
	r.Read(buf)

	// Seek backwards by 2 bytes -> offset = 2
	newOff, err := r.Seek(-2, io.SeekCurrent)
	if err != nil {
		t.Fatalf("Seek: %v", err)
	}
	if newOff != 2 {
		t.Fatalf("expected offset 2, got %d", newOff)
	}

	// Read next 4 bytes starting from offset 2 -> expect "cdef"
	n, err := r.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("Read: %v", err)
	}

	if got, want := string(buf[:n]), "cdef"; got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestReadSeekerSeekFromEnd(t *testing.T) {
	data := []byte("abcdef")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	// Seek to 2 bytes before end
	off, err := r.Seek(-2, io.SeekEnd)
	if err != nil {
		t.Fatalf("Seek: %v", err)
	}
	if off != int64(len(data)-2) {
		t.Fatalf("expected offset %d, got %d", len(data)-2, off)
	}

	buf := make([]byte, 4)
	n, err := r.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("Read: %v", err)
	}

	if got, want := string(buf[:n]), "ef"; got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestReadSeekerSeekInvalid(t *testing.T) {
	data := []byte("abc")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	if _, err := r.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("expected error for negative offset")
	}
	if _, err := r.Seek(0, 99); err == nil {
		t.Fatal("expected error for invalid whence")
	}
}

func TestReadSeekerReadEOF(t *testing.T) {
	data := []byte("xyz")
	srv := serveBytes(data)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()

	r.Seek(int64(len(data)), io.SeekStart)
	buf := make([]byte, 4)
	n, err := r.Read(buf)
	if n != 0 || err != io.EOF {
		t.Fatalf("expected EOF, got n=%d err=%v", n, err)
	}
}

// serveContent serves data via http.ServeContent, which implements Range
// and conditional requests. setup may add response headers (e.g. ETag).
func serveContent(data string, setup func(w http.ResponseWriter)) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setup != nil {
			setup(w)
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(data))
	}))
}

func TestReadAtShortReadReturnsEOF(t *testing.T) {
	srv := serveContent("0123456789", nil)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	buf := make([]byte, 5)
	n, err := r.ReadAt(buf, 8)
	if n != 2 || err != io.EOF {
		t.Fatalf("expected n=2 err=EOF, got n=%d err=%v", n, err)
	}
	if got := string(buf[:n]); got != "89" {
		t.Fatalf("got %q want %q", got, "89")
	}

	// Works with io.SectionReader, which relies on the ReaderAt contract.
	got, err := io.ReadAll(io.NewSectionReader(r, 3, 100))
	if err != nil || string(got) != "3456789" {
		t.Fatalf("SectionReader: got %q err=%v", got, err)
	}
}

func TestReadAtZeroLength(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	before := requests.Load()
	if n, err := r.ReadAt(nil, 3); n != 0 || err != nil {
		t.Fatalf("expected 0, nil; got n=%d err=%v", n, err)
	}
	if requests.Load() != before {
		t.Fatal("zero-length ReadAt issued a request")
	}
}

func TestReadAtServerIgnoresRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", "10")
		w.Write([]byte("0123456789"))
	}))
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// At offset 0 a full 200 response is still usable.
	buf := make([]byte, 3)
	if n, err := r.ReadAt(buf, 0); n != 3 || err != nil || string(buf) != "012" {
		t.Fatalf("offset 0: got n=%d err=%v data=%q", n, err, buf[:n])
	}

	// At other offsets it must not return bytes from the start of the file.
	n, err := r.ReadAt(buf, 5)
	if err == nil {
		t.Fatalf("expected error, got n=%d data=%q", n, buf[:n])
	}
}

func TestReadAtWrongContentRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "10")
			return
		}
		w.Header().Set("Content-Range", "bytes 0-2/10")
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("012"))
	}))
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	buf := make([]byte, 3)
	if _, err := r.ReadAt(buf, 5); err == nil {
		t.Fatal("expected error for mismatched Content-Range")
	}
}

func TestReadAtTruncatedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "10")
			return
		}
		w.Header().Set("Content-Range", "bytes 0-4/10")
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("01")) // connection closes before all 5 bytes are sent
	}))
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	buf := make([]byte, 5)
	if n, err := r.ReadAt(buf, 0); err == nil {
		t.Fatalf("expected error for truncated body, got n=%d", n)
	}
}

func TestReadAtWeakETag(t *testing.T) {
	srv := serveContent("0123456789", func(w http.ResponseWriter) {
		w.Header().Set("ETag", `W/"abc"`)
	})
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	buf := make([]byte, 3)
	if n, err := r.ReadAt(buf, 2); n != 3 || err != nil || string(buf) != "234" {
		t.Fatalf("got n=%d err=%v data=%q", n, err, buf[:n])
	}
}

func TestReadAtModified(t *testing.T) {
	var etag atomic.Value
	etag.Store(`"v1"`)
	srv := serveContent("0123456789", func(w http.ResponseWriter) {
		w.Header().Set("ETag", etag.Load().(string))
	})
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	etag.Store(`"v2"`)
	buf := make([]byte, 3)
	if _, err := r.ReadAt(buf, 0); !errors.Is(err, ErrModified) {
		t.Fatalf("expected ErrModified, got %v", err)
	}
}

func TestReadAtContextCanceled(t *testing.T) {
	srv := serveContent("0123456789", nil)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.ReadAtContext(ctx, make([]byte, 3), 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, err := NewWithContext(ctx, srv.URL, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestReadDoesNotReturnEOFWithData(t *testing.T) {
	srv := serveContent("abcdef", nil)
	defer srv.Close()

	r, err := New(srv.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.Seek(-2, io.SeekEnd)
	buf := make([]byte, 4)
	if n, err := r.Read(buf); n != 2 || err != nil {
		t.Fatalf("expected n=2 err=nil, got n=%d err=%v", n, err)
	}
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("expected n=0 err=EOF, got n=%d err=%v", n, err)
	}
}
