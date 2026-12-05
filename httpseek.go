// SPDX-License-Identifier: BSD-2-Clause
package httpseek

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// HTTPFile implements io.ReaderAt and io.ReadSeekCloser using HTTP Range requests.
type HTTPFile struct {
	*Metadata
	client *http.Client
	off    int64
	url    string
}

// HTTPFile satisfies these interfaces:
var (
	_ io.ReaderAt       = (*HTTPFile)(nil)
	_ io.ReadSeeker     = (*HTTPFile)(nil)
	_ io.ReadSeekCloser = (*HTTPFile)(nil)
)

// ErrModified is returned when the remote file changed after it was opened.
var ErrModified = errors.New("httpseek: remote file was modified")

// New returns a HTTPFile. If client is nil, http.DefaultClient is used.
func New(url string, client *http.Client) (*HTTPFile, error) {
	return NewWithContext(context.Background(), url, client)
}

// NewWithContext is like New but uses ctx for the initial HEAD request.
func NewWithContext(ctx context.Context, url string, client *http.Client) (*HTTPFile, error) {
	if client == nil {
		client = http.DefaultClient
	}

	// HEAD request to determine file size and range support
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return nil, err
	}

	logRequest(req, true)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	logResponse(resp, true)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("httpseek: HEAD %s returned %s", url, resp.Status)
	}

	meta := extractMetadata(resp.Header)
	if meta.Length <= 0 {
		return nil, fmt.Errorf("httpseek: missing Content-Length")
	}

	if !strings.Contains(resp.Header.Get("Accept-Ranges"), "bytes") {
		return nil, errors.New("httpseek: server does not accept bytes ranges")
	}

	return &HTTPFile{
		Metadata: meta,
		client:   client,
		url:      url,
	}, nil
}

// Open returns a HTTPFile.
func Open(url string) (*HTTPFile, error) {
	return New(url, nil)
}

// Close closes the file.
func (r *HTTPFile) Close() error {
	return nil
}

// Read issues a GET with Range corresponding to the current offset.
func (r *HTTPFile) Read(p []byte) (int, error) {
	n, err := r.ReadAt(p, r.off)
	r.off += int64(n)
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

// ReadAt reads len(p) bytes starting at offset.
// As required by io.ReaderAt, it returns a non-nil error when n < len(p),
// returning io.EOF when the end of the file is reached.
// It does not affect the current seek position and is safe for concurrent use.
func (r *HTTPFile) ReadAt(p []byte, offset int64) (int, error) {
	return r.ReadAtContext(context.Background(), p, offset)
}

// ReadAtContext is like ReadAt but uses ctx for the HTTP request.
func (r *HTTPFile) ReadAtContext(ctx context.Context, p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errors.New("httpseek: invalid offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if offset >= r.Length {
		return 0, io.EOF
	}

	end := offset + int64(len(p)) - 1
	if end >= r.Length {
		end = r.Length - 1
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, end))
	r.ApplyValidators(req.Header)

	logRequest(req, true)

	resp, err := r.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	logResponse(resp, false)

	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, ok := contentRangeStart(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			return 0, fmt.Errorf("httpseek: unexpected Content-Range %q for offset %d",
				resp.Header.Get("Content-Range"), offset)
		}
	case http.StatusOK:
		// The server ignored the Range header and is sending the whole file.
		if offset != 0 {
			return 0, errors.New("httpseek: server ignored Range request")
		}
	case http.StatusPreconditionFailed:
		return 0, ErrModified
	default:
		return 0, fmt.Errorf("httpseek: unexpected HTTP status %s", resp.Status)
	}

	meta := extractMetadata(resp.Header)
	if !r.Equal(meta) {
		return 0, ErrModified
	}

	n, err := io.ReadFull(resp.Body, p[:end-offset+1])
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && n < len(p) {
		err = io.EOF
	}
	return n, err
}

// contentRangeStart returns the first byte position of a
// "bytes start-end/total" Content-Range header value.
func contentRangeStart(cr string) (int64, bool) {
	rest, ok := strings.CutPrefix(cr, "bytes ")
	if !ok {
		return 0, false
	}
	first, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	if err != nil || start < 0 {
		return 0, false
	}
	return start, true
}

// Seek sets the offset for the next Read.
func (r *HTTPFile) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += r.off
	case io.SeekEnd:
		offset += r.Length
	default:
		return 0, errors.New("httpseek: invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("httpseek: invalid offset")
	}
	r.off = offset
	return r.off, nil
}

// Size returns the remote file size in bytes.
func (r *HTTPFile) Size() int64 {
	return r.Length
}
